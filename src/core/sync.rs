//! Makes a synced library hold what the one it is a copy of does.

mod arrange;
mod doubt;
mod moves;
mod pair;
mod replace;
mod revision;
mod source;
mod space;
mod status;

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs;
use std::io::ErrorKind;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

use super::apply::{Guard, create, written_fields};
use super::config::{
    DIR, FindKind, NameOverrides, Walked, library_path, toml_value,
};
use super::diff::Change;
use super::files::{
    self, Stat, crash_point, entries, exists, flush_path, has_only_junk,
    make_dir, publish, remove_all, remove_empty, rename_new,
};
use super::folders;
use super::import::copy;
use super::manifest::{self, Added, COPY, Made, Manifest};
use super::{
    Cache, ContentHash, Error, Item, Library, NewFile, Origin, Result, Role,
    Schema, Target, Value, in_parallel, in_steps,
};
use arrange::{Here, Place};
use doubt::{Failed, Noted, Read, doubt, still_lost};
pub use doubt::{Lost, Reason};
use moves::Move;
use pair::{Known, Trace, pair, trace};
use replace::{MANIFEST, NEW};
use revision::{Revision, Use, differs};
use source::{Listed, Upstream, is_there};
use space::Room;
pub use status::{Compared, look};

/// The hold on a synced library that keeps others away, and what became of an
/// interrupted run.
pub struct Claim<'a> {
    library: &'a Library,
    /// The library that it is synced from.
    from: &'a Path,
    /// Items whose changes an interrupted run began, and this one finished.
    pub finished: Vec<PathBuf>,
    /// The same, but not finished, since this is a dry run.
    pub interrupted: Vec<PathBuf>,
    /// What is wrong with items that can't be finished.
    pub errors: Vec<Error>,
    /// Whether nothing is changed.
    dry_run: bool,
    /// What is here, if that was read already.
    present: Option<Present>,
    /// `None` for `status`, which doesn't keep `sync` waiting.
    guard: Option<Guard>,
}

/// What a synced library needs.
pub struct Sync<'a> {
    library: &'a Library,
    /// How files are converted, unless all of them are only copied.
    target: Option<&'static dyn Target>,
    /// The program that converts files. Only known if any need it.
    encoder: Option<String>,
    source: Upstream,
    cache: Cache,
    wanted: Vec<Wanted>,
    /// The number of the next manifest.
    next: u64,
    /// The items that are here already.
    known: Known,
    /// Those that are removed, since they are gone from the source.
    removals: Vec<Removal>,
    /// The new folder in the source of items that moved there.
    relinks: BTreeMap<u64, String>,
    /// Items for which that is all that changes.
    same: Vec<Wanted>,
    /// What is in the source, and what each item there holds, or `None` if that
    /// isn't known. Then whether it had no error.
    walked: Walked,
    contents: Vec<(Option<Vec<String>>, bool)>,
    /// What was left of the folders in the source that items here are from, if
    /// those are gone.
    absent: Vec<(PathBuf, Trace)>,
    /// Items in the source that can't be synced.
    failed: Vec<Failed>,
    /// Items that should be here, but aren't.
    lost: Lost,
    /// Items here that are kept, and why.
    pub kept: Vec<(PathBuf, Reason)>,
    /// Why no items at all are removed, although some seem to be gone.
    pub held: Option<Reason>,
    /// Other libraries inside the source.
    pub skipped: Vec<PathBuf>,
    /// Folders in the source that can't be read.
    pub unreadable: Vec<PathBuf>,
    /// What is wrong with single items.
    pub errors: Vec<Problem>,
    /// Settings here that have no effect with this source.
    pub useless: Vec<String>,
    /// Why nothing more can be done, such as a full disk.
    stopped: Mutex<Option<Stop>>,
    _guard: Option<Guard>,
}

/// What is wrong with an item, and its folder, if it is here already.
pub struct Problem {
    pub path: Option<PathBuf>,
    pub error: Error,
}

/// An item as it should be in the synced library.
struct Wanted {
    /// Its folder in the source.
    from: PathBuf,
    /// Its final values, with the path and names for the synced library.
    item: Item,
    names: NameOverrides,
    /// The source's files, in the same order.
    files: Vec<Original>,
    /// Files to put beside them, in order of name.
    added: Vec<NewFile>,
    /// How many bytes each of those has.
    added_sizes: Vec<u64>,
    /// What is here already, unless the item is new.
    old: Option<Revision>,
    /// The folder that it gets here, once that is known.
    to: Option<PathBuf>,
}

/// An item that is removed.
struct Removal {
    old: Revision,
    /// What isn't from Jeeves in its folder, and stays there.
    others: Vec<String>,
}

const GONE: &str = "isn't there any more, or can't be read, as when its disk is \
                    unplugged";

/// Why a run can't go on.
#[derive(Clone, Copy)]
enum Stop {
    /// The disk of the synced library is full.
    Full,
    /// Nothing can be written there, as when it was unplugged.
    Gone,
    /// The source isn't there any more, or can't be read.
    NoSource,
}

/// What a run did.
pub struct Outcome {
    pub synced: usize,
    pub removed: usize,
    pub errors: Vec<Error>,
}

struct Original {
    path: PathBuf,
    stat: Stat,
    /// About how many bytes the file here gets.
    expected: u64,
    hash: ContentHash,
    /// The content that it was made from itself, if the source is a synced
    /// library. Otherwise this is its own.
    source: ContentHash,
    /// How the file here is made from that: `COPY`, or what it was converted to,
    /// here or before.
    made: String,
    /// The program that converted it before.
    encoder: Option<String>,
    /// Whether it is converted here, and not only copied.
    converts: bool,
}

/// What has to be done for an item, for the review.
#[derive(Default)]
pub struct Steps<'a> {
    /// Its folder in the synced library, and the one it moves to.
    pub path: PathBuf,
    pub to: Option<&'a Path>,
    /// Whether the whole item is removed.
    pub is_removed: bool,
    /// Whether nothing of what it holds stays, since the source has another item
    /// in its folder. Then how many files that is.
    pub gives_up: Option<usize>,
    /// What stays in its folder then.
    pub others: Vec<&'a str>,
    /// Whether it was synced before.
    pub is_update: bool,
    /// How many files each step is for. One can need several.
    pub converted: usize,
    pub copied: usize,
    pub retagged: usize,
    pub renamed: usize,
    /// The names of files that are removed.
    pub removed: Vec<&'a str>,
    /// Those of files that are put beside the item's own.
    pub added: Vec<&'a str>,
    /// The ones of these that take the place of an older one.
    pub replaced: Vec<&'a str>,
    /// Files that were edited here, which is undone.
    pub edited: Vec<&'a str>,
    /// Files that were deleted here, and are made again.
    pub deleted: Vec<&'a str>,
    /// How many bytes the files to copy, convert, or add have in the source.
    pub size: u64,
    /// Its place in `Sync::wanted`, unless it is removed.
    i: Option<usize>,
}

impl Steps<'_> {
    /// Whether files are removed, or changes made here are undone.
    pub fn loses(&self) -> bool {
        self.is_removed
            || self.gives_up.is_some()
            || [&self.removed, &self.edited, &self.deleted]
                .iter()
                .any(|names| !names.is_empty())
    }
}

/// What identifies a folder, whatever path leads to it.
type Id = (u64, u64);

impl<'a> Claim<'a> {
    /// Also finishes what an interrupted run began, and cleans up after it,
    /// unless `dry_run` is set. That doesn't need the other library.
    pub fn take(library: &'a Library, dry_run: bool) -> Result<Self> {
        let from = synced_from(library)?;
        let guard = Guard::take(&library.root)?;
        let root = &library.root;
        let (finished, interrupted, errors) = if dry_run {
            let (interrupted, errors) = find_interrupted(library)?;
            (Vec::new(), interrupted, errors)
        } else {
            recover(root)?;
            let (mut finished, mut errors) = replace::recover(library)?;
            let (moved, stuck) = moves::recover(library)?;
            finished.extend(moved);
            errors.extend(stuck);
            (finished, Vec::new(), errors)
        };
        Ok(Claim {
            library,
            from,
            finished,
            interrupted,
            errors,
            dry_run,
            present: None,
            guard: Some(guard),
        })
    }

    /// The items that were here after the last run, and aren't any more.
    pub fn lost(&mut self) -> Result<&Lost> {
        let present = match self.present.take() {
            Some(present) => present,
            None => Present::load(self.library)?,
        };
        Ok(&self.present.insert(present).lost)
    }
}

fn synced_from(library: &Library) -> Result<&Path> {
    library.sync_from.as_deref().ok_or_else(|| {
        Error::invalid(
            &library.root,
            "not a synced library, since its library.toml has no sync_from",
        )
    })
}

/// The items whose changes were interrupted, and what is wrong with those that
/// can't be finished.
fn find_interrupted(library: &Library) -> Result<(Vec<PathBuf>, Vec<Error>)> {
    let root = &library.root;
    let (mut interrupted, mut errors) = (Vec::new(), Vec::new());
    for id in replace::list(root)? {
        match replace::item(library, id) {
            Ok(path) => interrupted.push(path),
            Err(e) => errors.push(e),
        }
    }
    let moves = moves::load(root)?.map(|journal| journal.moves);
    let moves = moves.into_iter().flatten();
    let moves = moves.filter(|item| item.from != item.to);
    interrupted.extend(moves.map(|item| item.to));
    Ok((interrupted, errors))
}

/// What a synced library holds already.
#[derive(Clone)]
struct Present {
    known: Known,
    /// The items whose changes an interrupted run began, and that can't be
    /// finished, or aren't in a dry run.
    interrupted: HashSet<u64>,
    /// The number of the next manifest.
    next: u64,
    lost: Lost,
}

impl Present {
    fn load(library: &Library) -> Result<Self> {
        let root = &library.root;
        let mut interrupted: HashSet<_> =
            replace::list(root)?.into_iter().collect();
        let ids = manifest::list(root)?;
        let journal = moves::load(root)?;
        let mut moving: HashMap<_, _> = journal
            .into_iter()
            .flat_map(|journal| journal.moves)
            .map(|item| (item.id, item))
            .collect();
        interrupted.extend(moving.keys());
        let (mut known, mut sources) = (Known::new(), HashSet::new());
        for id in &ids {
            // The item never got to its place.
            if unfinished(root, *id)? {
                continue;
            }
            let path = manifest::path(root, *id);
            let manifest = Manifest::load(&path, library.kind.schema());
            // Finishing what was interrupted says so if it is damaged.
            if manifest.is_err() && interrupted.contains(id) {
                continue;
            }
            let mut manifest = manifest?;
            if let Some(item) = moving.remove(id) {
                (manifest.source, manifest.item.path) = (item.source, item.to);
            }
            if !sources.insert(manifest.source.clone()) {
                return Err(Error::invalid(
                    &path,
                    "another manifest has the same source",
                ));
            }
            known.insert(*id, manifest);
        }
        let lost = Lost::find(root, &known, ids.is_empty());
        // With the number of a lost one, a new one would look like it.
        let mut taken = ids;
        taken.extend(lost.items.iter().map(|one| one.id));
        Ok(Present {
            known,
            interrupted,
            next: next(root, &taken)?,
            lost,
        })
    }
}

impl<'a> Sync<'a> {
    /// Works out what to copy from the library that this one is synced from, or
    /// from the one at `from`.
    pub fn plan(
        claim: Claim<'a>,
        from: Option<&Path>,
        find_kind: FindKind,
    ) -> Result<Self> {
        let (library, dry_run) = (claim.library, claim.dry_run);
        if !library.kind.can_write() {
            return Err(Error::Other(
                "this kind of library can't be synced yet".into(),
            ));
        }
        let target = match &library.convert {
            Some(name) => Some(library.kind.target(name).ok_or_else(|| {
                Error::Other(format!("{name} can't be made yet"))
            })?),
            None => None,
        };
        let from = from.unwrap_or(claim.from);
        let mut source = Upstream::open(library, from, find_kind)?;
        let reading = source.hold()?;
        source.load()?;
        let (walked, skipped) = source.walk(library)?;
        check_any(&source.library, &walked)?;
        let mut cache = Cache::open();
        cache.keep_out_of_libraries();
        let Present {
            known,
            interrupted,
            next,
            lost,
        } = match claim.present {
            Some(present) => present,
            None => Present::load(library)?,
        };

        let mut sync = Sync {
            library,
            target,
            encoder: None,
            useless: source.useless(library),
            cache,
            wanted: Vec::new(),
            next,
            known,
            removals: Vec::new(),
            relinks: BTreeMap::new(),
            same: Vec::new(),
            contents: Vec::new(),
            absent: Vec::new(),
            failed: source.failed.clone(),
            lost,
            kept: Vec::new(),
            held: None,
            skipped,
            unreadable: walked.unreadable.clone(),
            walked,
            source,
            errors: Vec::new(),
            stopped: Mutex::new(None),
            _guard: claim.guard,
        };
        let read = sync.read_source()?;
        let items = read.iter().filter_map(|read| read.wanted.as_ref().ok());
        let files = items.flat_map(|wanted| &wanted.files);
        sync.source.sample(files.map(|file| &file.path).collect());
        sync.check_there()?;
        let pairs =
            pair(&sync.source.library, &sync.walked, &read, &sync.known)?;
        // The rest takes longer, and is about the files here.
        drop(reading);
        if pairs.is_other {
            return Err(Error::invalid(
                &sync.source.library.root,
                "has none of the items that were synced before, or anything \
                 that they hold, so it may be the wrong library. To sync from \
                 it anyway, use a new synced library",
            ));
        }
        let olds = sync.read_copies(&read, &pairs.known, &interrupted)?;
        sync.note_source(&read, &pairs.known, &interrupted);
        for (id, reason) in pairs.kept {
            let path = sync.known[&id].item.path.clone();
            sync.kept.push((path, reason));
        }
        let mut gone = pairs.gone;
        gone.retain(|id| !interrupted.contains(id));
        let gone = sync.keep_unsure(gone, |id| *id);
        let removals = sync.read_removals(&gone)?;
        sync.find_relinks(&pairs.known, &interrupted);
        sync.find_absent(&gone)?;

        let mut errors = Vec::new();
        sync.collect(read, olds, &pairs.known, &mut errors);
        for (id, removal) in gone.iter().zip(removals) {
            match removal {
                Ok(removal) => sync.removals.push(removal),
                Err(error) => errors.push(sync.problem(*id, error)),
            }
        }
        sync.check_there()?;
        sync.removals
            .sort_by(|a, b| a.old.folder().cmp(b.old.folder()));
        sync.arrange(&mut errors);
        sync.save_unasked(dry_run, &mut errors)?;
        let is_done = sync.wanted.is_empty() && sync.removals.is_empty();
        if !dry_run && is_done {
            sync.save_notes()?;
            // What an interrupted run left out was done by now.
            if interrupted.is_empty() {
                set_complete(&library.root)?;
            }
        }
        sync.errors = errors;
        // Without a guard, nothing is going to be converted.
        if sync._guard.is_some() {
            sync.find_encoder()?;
        }
        Ok(sync)
    }

    /// Checks that both libraries are still there, since one that was unplugged
    /// looks like one that lost everything.
    fn check_there(&self) -> Result<()> {
        let own = &self.library.root;
        let gone = match (self.source.is_readable(), is_there(own)) {
            (false, _) => return Err(self.source.gone(GONE)),
            (_, false) => own,
            _ => return Ok(()),
        };
        Err(Error::invalid(gone, GONE))
    }

    /// Reads every item in the source.
    fn read_source(&self) -> Result<Vec<Read>> {
        let items = &self.walked.items;
        let what = format!("reading {}", self.source.library.root.display());
        in_parallel(&what, items.len(), |i| Ok(self.read_item(&items[i])))
    }

    fn read_item(&self, item: &Path) -> Read {
        let (source, cache) = (&self.source, &self.cache);
        Read::new(self.library, self.target, source, cache, &self.walked, item)
    }

    /// Compares the items that are here with what they should be. `ids` says
    /// which one each in the source is.
    fn read_copies(
        &self,
        read: &[Read],
        ids: &[Option<u64>],
        interrupted: &HashSet<u64>,
    ) -> Result<Vec<Result<Option<Revision>>>> {
        let root = &self.library.root;
        let what = format!("reading {}", root.display());
        in_parallel(&what, read.len(), |i| {
            let (Ok(wanted), Some(id)) = (&read[i].wanted, ids[i]) else {
                return Ok(Ok(None));
            };
            if interrupted.contains(&id) {
                return Ok(Ok(None));
            }
            let old = Revision::new(self, wanted, id, &self.known[&id]);
            Ok(old.and_then(|old| {
                if !old.is_done(wanted) {
                    old.check_free(root, wanted)?;
                }
                Ok(Some(old))
            }))
        })
    }

    /// Remembers what each item in the source holds, and which have an error.
    fn note_source(
        &mut self,
        read: &[Read],
        ids: &[Option<u64>],
        interrupted: &HashSet<u64>,
    ) {
        for ((item, read), id) in self.walked.items.iter().zip(read).zip(ids) {
            self.contents
                .push((read.content.clone(), read.wanted.is_ok()));
            // What was interrupted, and can't be finished, is an error too.
            let is_stuck = id.is_some_and(|id| interrupted.contains(&id));
            if read.wanted.is_err() || is_stuck {
                self.failed.push(Failed {
                    item: item.clone(),
                    content: read.content.clone(),
                    is_folder: false,
                });
            }
        }
    }

    /// Reads the copies of items that are gone from the source.
    fn read_removals(&self, gone: &[u64]) -> Result<Vec<Result<Removal>>> {
        let library = self.library;
        let root = &library.root;
        let what = format!("reading {}", root.display());
        in_parallel(&what, gone.len(), |i| {
            let old = &self.known[&gone[i]];
            let removal = || {
                // Nothing behind a link is read, or removed later.
                check_above(root, &old.item.path.join("x"))?;
                let old = Revision::gone(library, gone[i], old)?;
                let others = old.others()?;
                Ok(Removal { old, others })
            };
            Ok(removal())
        })
    }

    /// Finds the items whose folder in the source is another one by now.
    fn find_relinks(
        &mut self,
        ids: &[Option<u64>],
        interrupted: &HashSet<u64>,
    ) {
        for (item, id) in self.walked.items.iter().zip(ids) {
            if let (Some(id), Some(item)) = (id, item.to_str())
                && self.known[id].source != item
                && !interrupted.contains(id)
            {
                self.relinks.insert(*id, item.to_owned());
            }
        }
    }

    /// Remembers what is left of the folders in the source that items were in.
    fn find_absent(&mut self, gone: &[u64]) -> Result<()> {
        for id in gone.iter().chain(self.relinks.keys()) {
            let from = Path::new(&self.known[id].source);
            let trace = trace(&self.source.library, &self.walked, from)?;
            if matches!(trace, Trace::Nothing | Trace::EmptyAbove(_)) {
                self.absent.push((from.to_owned(), trace));
            }
        }
        Ok(())
    }

    /// Puts together what was read of each item on both sides.
    fn collect(
        &mut self,
        read: Vec<Read>,
        olds: Vec<Result<Option<Revision>>>,
        ids: &[Option<u64>],
        errors: &mut Vec<Problem>,
    ) {
        let items = self.walked.items.clone();
        for (((read, old), id), item) in
            read.into_iter().zip(olds).zip(ids).zip(items)
        {
            match (read.wanted, old) {
                (Err(error), _) => {
                    // It can be known here although it has no pair now.
                    let mut here = self.known.values();
                    let here = here.find(|m| Path::new(&m.source) == item);
                    let path = here.map(|manifest| manifest.item.path.clone());
                    errors.push(Problem { path, error });
                }
                (Ok(wanted), Err(e)) => {
                    self.fail(&wanted, e, errors);
                    // It is here, although it couldn't be compared.
                    if let (Some(id), Some(last)) = (id, errors.last_mut()) {
                        let path = &self.known[id].item.path;
                        last.path = Some(path.clone());
                    }
                }
                // It was interrupted.
                (Ok(_), Ok(None)) if id.is_some() => {}
                (Ok(mut wanted), Ok(old)) => {
                    wanted.old = old;
                    self.wanted.push(wanted);
                }
            }
        }
    }

    /// Saves what only changes manifests, unless `dry_run` is set. New folders
    /// in the source can wait if there is something to ask about.
    fn save_unasked(
        &mut self,
        dry_run: bool,
        errors: &mut Vec<Problem>,
    ) -> Result<()> {
        let root = &self.library.root;
        let records = self.set_aside()?;
        if dry_run {
            return Ok(());
        }
        if !records.is_empty() {
            for (id, manifest) in records {
                self.save(id, &manifest)?;
            }
            files::clear_staging(root)?;
        }
        let is_done = self.wanted.is_empty() && self.removals.is_empty();
        if is_done && !self.relinks.is_empty() {
            self.relocate(errors)?;
            files::clear_staging(root)?;
        }
        Ok(())
    }

    /// Asks for the encoder once, and not for every file.
    fn find_encoder(&mut self) -> Result<()> {
        let built = |wanted: &Wanted| wanted.built().any(|file| file.converts);
        if let Some(target) = self.target
            && self.wanted.iter().any(built)
        {
            self.encoder = Some(target.encoder()?);
        }
        Ok(())
    }

    /// Leaves out the items here that could still be in the source, and says so.
    fn keep_unsure<T>(
        &mut self,
        gone: Vec<T>,
        id: impl Fn(&T) -> u64,
    ) -> Vec<T> {
        let mut sure = Vec::new();
        for item in gone {
            let old = &self.known[&id(&item)];
            let unreadable = &self.walked.unreadable;
            match doubt(&self.failed, unreadable, &content(old), true) {
                Some(why @ (Reason::Shared(_) | Reason::Stray(_))) => {
                    self.kept.push((old.item.path.clone(), why));
                }
                // It goes for all of them. Only the source can be why, so this
                // is known before the review.
                Some(why) => self.held = Some(why),
                None => sure.push(item),
            }
        }
        sure
    }

    /// Reports what is wrong with an item, which can keep others from being
    /// removed.
    fn fail(
        &mut self,
        wanted: &Wanted,
        error: Error,
        errors: &mut Vec<Problem>,
    ) {
        let path = wanted.old.as_ref().map(|old| old.folder().to_owned());
        errors.push(Problem { path, error });
        self.failed.push(Failed {
            item: wanted.from.clone(),
            content: Some(wanted.content()),
            is_folder: false,
        });
    }

    fn unknown_folders(&self) -> Result<Vec<Failed>> {
        doubt::folders(&self.source.library, &self.cache, &self.walked)
    }

    /// The items that should be here, going by what is here now.
    fn noted(&self) -> Result<BTreeMap<u64, Noted>> {
        // Their removal can only be finished.
        let leaving = replace::removals(&self.library.root)?;
        let known = self.known.iter();
        let known = known.filter(|(id, _)| !leaving.contains(id));
        Ok(known.map(|(id, m)| (*id, Noted::new(*id, m))).collect())
    }

    /// Notes that these items should be here, and those that are lost.
    fn note(
        &self,
        failed: Vec<Failed>,
        items: BTreeMap<u64, Noted>,
    ) -> Result<()> {
        // Only the user can say that nothing is missing then.
        if self.lost.is_unsure {
            return Ok(());
        }
        let items = items.into_values().chain(self.lost.items.iter().cloned());
        doubt::save(&self.library.root, failed, items.collect())
    }

    /// Does that when nothing is under way.
    fn save_notes(&self) -> Result<()> {
        let mut failed = self.failed.clone();
        failed.extend(self.unknown_folders()?);
        self.note(failed, self.noted()?)
    }

    /// What is lost, apart from the items that this run is about to make again.
    pub fn lost(&self) -> Lost {
        let new = self.wanted.iter().filter(|wanted| wanted.old.is_none());
        let new = new.map(|wanted| wanted.noted(0)).collect();
        Lost {
            items: still_lost(self.lost.items.clone(), new),
            is_unsure: self.lost.is_unsure,
        }
    }

    /// Accepts that those are gone, so that they are also removed from libraries
    /// that are synced from this one.
    pub fn forget_lost(&mut self) -> Result<()> {
        let gone = self.lost().items;
        self.lost.items.retain(|one| !gone.contains(one));
        self.lost.is_unsure = false;
        self.save_notes()
    }

    /// What is wrong with an item that is here.
    fn problem(&self, id: u64, error: Error) -> Problem {
        let path = self.known.get(&id).map(|item| item.item.path.clone());
        Problem { path, error }
    }

    /// Works out which folder each item gets. Drops the items that can't have
    /// theirs, and keeps what those could be.
    fn arrange(&mut self, errors: &mut Vec<Problem>) {
        loop {
            self.check_sources(errors);
            // What is held back keeps its folder in the source too.
            if self.hold_back(errors) {
                continue;
            }
            let olds = self.wanted.iter().filter_map(|item| item.old.as_ref());
            let olds = olds.chain(self.removals.iter().map(|item| &item.old));
            let leaving: HashSet<_> = olds.map(|old| old.id).collect();
            let stays = self.known.iter();
            let stays = stays.filter(|(id, _)| !leaving.contains(id));
            let stays = stays.map(|(_, item)| Here {
                path: &item.item.path,
                source: &item.source,
                others: false,
            });
            let removed = self.removals.iter().map(|item| Here {
                path: item.old.folder(),
                source: &item.old.manifest().source,
                others: !item.others.is_empty(),
            });
            let places = self.wanted.iter().map(|item| Place {
                from: &item.from,
                path: &item.item.path,
                old: item.old.as_ref().map(Revision::folder),
            });
            let found = arrange::arrange(
                &self.library.root,
                &places.collect::<Vec<_>>(),
                &stays.collect::<Vec<_>>(),
                &removed.collect::<Vec<_>>(),
            );
            let (mut places, mut is_done) = (Vec::new(), true);
            for (wanted, place) in
                std::mem::take(&mut self.wanted).into_iter().zip(found)
            {
                let e = match place {
                    // Something changed that this depends on.
                    Ok(to) if wanted.to.as_ref().is_some_and(|w| *w != to) => {
                        Error::Changed(wanted.from.clone())
                    }
                    Ok(to) => {
                        self.wanted.push(wanted);
                        places.push(to);
                        continue;
                    }
                    Err(e) => e,
                };
                self.fail(&wanted, e, errors);
                is_done = false;
            }
            // With an error, more can have to stay, and be in the way of others.
            if is_done {
                for (wanted, to) in self.wanted.iter_mut().zip(places) {
                    wanted.to = Some(to);
                }
                break;
            }
        }
    }

    /// Keeps what could be of an item with an error, or in a folder that can't be
    /// read: items that would be removed, and those that would give up content.
    /// Returns whether there were any.
    fn hold_back(&mut self, errors: &mut Vec<Problem>) -> bool {
        let before = (self.wanted.len(), self.removals.len());
        loop {
            let count = self.wanted.len();
            for wanted in std::mem::take(&mut self.wanted) {
                let unreadable = &self.walked.unreadable;
                let whole = wanted.gives_up();
                let lost = wanted.lost();
                let reason = doubt(&self.failed, unreadable, &lost, whole);
                let Some(reason) = reason else {
                    self.wanted.push(wanted);
                    continue;
                };
                let path = wanted.old.as_ref().map(Revision::folder);
                let path = path.unwrap_or(&wanted.from).display();
                let what = match whole {
                    true => "replace what is in",
                    false => "remove some of what is in",
                };
                let e = Error::invalid(
                    &wanted.from,
                    format!(
                        "would {what} {path}, which could still be in the \
                         source, since {}",
                        reason.problem()
                    ),
                );
                self.fail(&wanted, e, errors);
            }
            if self.wanted.len() == count {
                break;
            }
        }
        let removals = std::mem::take(&mut self.removals);
        self.removals = self.keep_unsure(removals, |item| item.old.id);
        before != (self.wanted.len(), self.removals.len())
    }

    /// Drops items whose folder in the source is still that of another one here,
    /// since no two manifests can have the same.
    fn check_sources(&mut self, errors: &mut Vec<Problem>) {
        let removed: HashSet<_> =
            self.removals.iter().map(|item| item.old.id).collect();
        let stays = self.known.iter().filter(|(id, _)| {
            !removed.contains(id) && !self.relinks.contains_key(id)
        });
        let mut fixed: HashMap<_, _> =
            stays.map(|(id, item)| (item.source.clone(), *id)).collect();
        while let Some(id) = self
            .relinks
            .iter()
            .find_map(|(id, new)| fixed.contains_key(new).then_some(*id))
        {
            self.relinks.remove(&id);
            fixed.insert(self.known[&id].source.clone(), id);
        }
        for wanted in std::mem::take(&mut self.wanted) {
            let own = wanted.old.as_ref().map(|old| old.id);
            let from = wanted.from.to_str().unwrap_or_default();
            let id = fixed.get(from).filter(|id| Some(**id) != own);
            let Some(id) = id else {
                self.wanted.push(wanted);
                continue;
            };
            let other = self.known[id].item.path.display();
            let e = Error::invalid(
                &wanted.from,
                format!(
                    "can't be synced while {other} is here, which was in that \
                     folder before"
                ),
            );
            self.fail(&wanted, e, errors);
        }
    }

    /// Leaves only the items that have something to do. Returns the manifests
    /// that have to change although their items don't.
    fn set_aside(&mut self) -> Result<Vec<(u64, Manifest)>> {
        let mut records = Vec::new();
        for wanted in std::mem::take(&mut self.wanted) {
            match &wanted.old {
                Some(old) if !wanted.moves() && old.is_done(&wanted) => {
                    if self.relinks.contains_key(&old.id) {
                        self.same.push(wanted);
                    } else if let Some(new) = old.record(self, &wanted)? {
                        records.push((old.id, new));
                    }
                }
                _ => self.wanted.push(wanted),
            }
        }
        Ok(records)
    }

    fn save(&self, id: u64, manifest: &Manifest) -> Result<()> {
        let text = manifest.to_text(self.library.kind.schema());
        let root = &self.library.root;
        files::write_small(root, &manifest::path(root, id), &text)
    }

    /// Whether setting `convert` could make a difference.
    pub fn could_convert(&self) -> bool {
        self.library.convert.is_none() && self.source.library.convert.is_none()
    }

    /// The `[sync]` settings that are set, as they are written.
    pub fn settings(&self) -> Vec<String> {
        let settings = self.library.sync.iter();
        settings
            .map(|(name, v)| format!("{name} = {}", toml_value(v)))
            .collect()
    }

    pub fn steps(&self) -> impl Iterator<Item = Steps<'_>> {
        let removed = self.removals.iter().map(|item| {
            let mut steps = Steps {
                path: item.old.folder().to_owned(),
                others: item.others.iter().map(|name| &name[..]).collect(),
                ..Steps::default()
            };
            item.old.describe_removal(&mut steps);
            steps
        });
        removed.chain(self.wanted.iter().enumerate().map(|(i, wanted)| {
            let mut steps = Steps {
                path: self.folder(wanted).to_owned(),
                to: wanted.to.as_deref().filter(|_| wanted.moves()),
                is_update: wanted.old.is_some(),
                i: Some(i),
                ..Steps::default()
            };
            for file in wanted.built() {
                steps.converted += usize::from(file.converts);
                steps.copied += usize::from(!file.converts);
                steps.size += file.stat.size;
            }
            for (k, new) in wanted.added.iter().enumerate() {
                if wanted.is_fresh(k) {
                    steps.added.push(&new.name);
                    steps.size += wanted.added_sizes[k];
                }
            }
            if let Some(old) = &wanted.old {
                old.describe(wanted, &mut steps);
            }
            steps
        }))
    }

    /// Whether more than half of the items here are removed, or have none of
    /// what they hold afterwards.
    pub fn removes_most(&self) -> bool {
        let replaced = self.wanted.iter().filter(|wanted| wanted.gives_up());
        (self.removals.len() + replaced.count()) * 2 > self.known.len()
    }

    /// The changes to an item that was synced before, field by field. Edits
    /// that are undone aren't among them.
    pub fn changes(&self, steps: &Steps) -> Vec<Change> {
        let Some(i) = steps.i else {
            return Vec::new();
        };
        let wanted = &self.wanted[i];
        let old = wanted.old.as_ref();
        old.map(|old| old.changes(self, wanted)).unwrap_or_default()
    }

    /// The folder that the item has in the synced library, or gets if it is new.
    fn folder<'b>(&self, wanted: &'b Wanted) -> &'b Path {
        match &wanted.old {
            Some(old) => old.folder(),
            None => &wanted.item.path,
        }
    }

    /// Removes items, moves the folders of others, and then makes and updates
    /// what has to be written.
    pub fn run(mut self) -> Result<Outcome> {
        let root = &self.library.root;
        let mut errors = Vec::new();
        // It can have been synced itself since the review.
        let _reading = self.source.hold()?;
        let failed = std::mem::take(&mut self.source.failed);
        self.source.load()?;
        if self.source.failed != failed {
            return Err(Error::Changed(self.source.library.root.clone()));
        }
        if let Err(e) = self.check_again(&mut errors) {
            // If the source is gone, that is why.
            self.check_there()?;
            return Err(e);
        }
        let kept = self.kept.len();
        self.arrange(&mut errors);
        for (path, reason) in self.kept.drain(kept..) {
            let problem = format!("wasn't removed, since {}", reason.problem());
            let error = Error::invalid(&path, problem);
            errors.push(Problem {
                path: Some(path),
                error,
            });
        }
        let begin = || {
            files::write_small(root, &incomplete(root), "")?;
            make_dir(&manifest::folder(root))?;
            // What is removed on purpose isn't lost, whenever this stops.
            let mut noted = self.noted()?;
            for item in &self.removals {
                noted.remove(&item.old.id);
            }
            self.note(self.failed.clone(), noted)?;
            files::create_staging(root)
        };
        let staging = begin().map_err(|e| self.explain(e))?;
        let mut done = (0, 0, 0);
        let result = self.change(&staging, &mut errors, &mut done);
        if let Err(e) = &result {
            self.note_trouble(e);
        }
        let (removed, moved, made) = done;
        if let Some(stop) = *lock(&self.stopped) {
            // Without the rest, this library isn't complete, and still says so.
            let _ = files::clear_staging(root);
            let errors = errors.into_iter().map(|problem| problem.error);
            let mut errors: Vec<_> = errors.collect();
            let failed = result.unwrap_or_default().into_iter();
            errors.extend(failed.map(|(_, e)| e));
            errors.push(self.stop_error(stop));
            return Ok(Outcome {
                synced: moved + made,
                removed,
                errors,
            });
        }
        let failed = result?;
        let mut left = std::mem::take(&mut self.failed);
        left.extend(self.unknown_folders()?);
        let not_made: HashSet<_> = failed.iter().map(|(i, _)| *i).collect();
        let (mut noted, mut made_new) = (self.noted()?, Vec::new());
        for (i, wanted) in self.wanted.iter().enumerate() {
            if not_made.contains(&i) {
                continue;
            }
            let one = wanted.noted(self.id(i));
            if wanted.old.is_none() {
                made_new.push(one.clone());
            }
            noted.insert(one.id, one);
        }
        let lost = std::mem::take(&mut self.lost.items);
        self.lost.items = still_lost(lost, made_new);
        let mut problems = Vec::new();
        for (i, e) in failed {
            let wanted = &self.wanted[i];
            left.push(Failed {
                item: wanted.from.clone(),
                content: Some(wanted.content()),
                is_folder: false,
            });
            problems.push(e);
        }
        let finish = || {
            files::clear_staging(root)?;
            // It says so until the notes are right.
            self.note(left, noted)?;
            set_complete(root)
        };
        finish().map_err(|e| self.explain(e))?;
        let errors = errors.into_iter().map(|problem| problem.error);
        Ok(Outcome {
            synced: moved + made,
            removed,
            errors: errors.chain(problems).collect(),
        })
    }

    /// Does all that was approved. Returns what went wrong with the items that
    /// were made, by their places, and puts in `done` how many were removed,
    /// only moved, and made.
    fn change(
        &mut self,
        staging: &Path,
        errors: &mut Vec<Problem>,
        done: &mut (usize, usize, usize),
    ) -> Result<Vec<(usize, Error)>> {
        done.0 = self.remove(staging, errors);
        if self.is_stopped() {
            return Ok(Vec::new());
        }
        let count = errors.len();
        done.1 = self.relocate(errors)?;
        if errors.len() > count {
            self.note_trouble(&errors[count].error);
            if self.is_stopped() {
                errors.truncate(count);
                return Ok(Vec::new());
            }
        }
        let (made, failed) = self.make_all(staging)?;
        done.2 = made;
        Ok(failed)
    }

    /// The error to show for one that ends the run.
    fn explain(&self, e: Error) -> Error {
        self.note_trouble(&e);
        let stop = *lock(&self.stopped);
        stop.map_or(e, |stop| self.stop_error(stop))
    }

    fn is_stopped(&self) -> bool {
        lock(&self.stopped).is_some()
    }

    /// Finds out whether an error means that nothing else can work either. Must
    /// be called before what is left of the failed item is deleted.
    fn note_trouble(&self, e: &Error) {
        let mut stopped = lock(&self.stopped);
        if stopped.is_some() {
            return;
        }
        *stopped = if e.is_full() {
            Some(Stop::Full)
        } else if let Err(e) = files::check_disk(&self.library.root) {
            Some(match e.is_full() {
                true => Stop::Full,
                false => Stop::Gone,
            })
        } else if !self.source.is_readable() {
            Some(Stop::NoSource)
        } else {
            None
        };
    }

    fn stop_error(&self, stop: Stop) -> Error {
        let problem = match stop {
            Stop::Full => "the disk is full",
            Stop::Gone => {
                "can't be written to any more, as when its disk is unplugged"
            }
            Stop::NoSource => GONE,
        };
        let problem = format!(
            "{problem}, so `sync` stopped. Items that are finished stay, and \
             the next `sync` does the rest"
        );
        match stop {
            Stop::NoSource => self.source.gone(&problem),
            _ => Error::invalid(&self.library.root, problem),
        }
    }

    /// Checks what the removals and moves are based on again.
    fn check_again(&mut self, errors: &mut Vec<Problem>) -> Result<()> {
        let (library, source) = (self.library, &self.source.library);
        // Which item is which one here depends on what all of them hold, so
        // without one of them nothing is certain.
        let depends = !self.removals.is_empty()
            || !self.relinks.is_empty()
            || self.wanted.iter().any(|wanted| !wanted.lost().is_empty());
        if depends {
            let changed = || Err(Error::Changed(source.root.clone()));
            if !exists(&library_path(&source.root))? {
                return changed();
            }
            let (now, _) = self.source.walk(library)?;
            if now != self.walked {
                return changed();
            }
            for (from, was) in &self.absent {
                if trace(source, &now, from)? != *was {
                    return changed();
                }
            }
        }
        let places = self.wanted.iter().enumerate();
        let places = places.filter(|(_, wanted)| depends || wanted.moves());
        let places: HashMap<_, _> =
            places.map(|(i, wanted)| (&wanted.from, i)).collect();
        let reads = self.walked.items.iter().enumerate();
        let reads: Vec<_> = reads
            .map(|(n, item)| (n, places.get(item).copied()))
            .filter(|(_, place)| depends || place.is_some())
            .collect();
        let what = format!("reading {}", source.root.display());
        let results = in_parallel(&what, reads.len(), |k| {
            let (n, place) = reads[k];
            let item = &self.walked.items[n];
            let now = self.read_item(item);
            let (content, was_ok) = &self.contents[n];
            if depends
                && (now.wanted.is_ok(), &now.content) != (*was_ok, content)
            {
                return Err(Error::Changed(item.clone()));
            }
            let Some(approved) = place.map(|i| &self.wanted[i]) else {
                return Ok(Ok(()));
            };
            let now = now.wanted.and_then(|now| match now.same(approved) {
                true => Ok(()),
                false => Err(Error::Changed(item.clone())),
            });
            Ok(now.and_then(|()| match &approved.old {
                Some(old) => {
                    old.check_unchanged()?;
                    old.check_free(&library.root, approved)
                }
                None => Ok(()),
            }))
        })?;
        let mut failed: Vec<_> = reads
            .iter()
            .zip(results)
            .filter_map(|((_, place), result)| Some(((*place)?, result.err()?)))
            .collect();
        failed.sort_by_key(|(place, _)| *place);
        // Nothing is removed because of what the system only remembers, and it
        // isn't an error of each item if the source is gone.
        if depends || !failed.is_empty() {
            self.check_there()?;
        }
        for (i, e) in failed.into_iter().rev() {
            let wanted = self.wanted.remove(i);
            self.fail(&wanted, e, errors);
        }
        Ok(())
    }

    /// Removes the items that are gone from the source. Returns how many.
    fn remove(&mut self, staging: &Path, errors: &mut Vec<Problem>) -> usize {
        let mut count = 0;
        let mut failed = false;
        for Removal { old, .. } in std::mem::take(&mut self.removals) {
            let remove = || {
                let work = staging.join(old.id.to_string());
                make_dir(&work)?;
                make_dir(&work.join(NEW))?;
                let schema = self.library.kind.schema();
                let text = old.manifest().to_text(schema);
                files::write_synced(&work.join(MANIFEST), text.as_bytes())?;
                old.removal().prepare(&work)?;
                old.check_unchanged()?;
                check_above(&self.library.root, &old.folder().join("x"))?;
                replace::start(self.library, &work, old.id, &Mutex::new(()))
            };
            match remove() {
                Ok(()) => {
                    self.known.remove(&old.id);
                    count += 1;
                }
                Err(error) => {
                    self.note_trouble(&error);
                    if self.is_stopped() {
                        return count;
                    }
                    errors.push(self.problem(old.id, error));
                    failed = true;
                }
            }
        }
        // It is still in its place, which others may need.
        if failed {
            self.arrange(errors);
        }
        count
    }

    /// Moves folders, and saves which one in the source each item has by now.
    /// Returns how many items had nothing else to do.
    fn relocate(&mut self, errors: &mut Vec<Problem>) -> Result<usize> {
        let to = self.wanted.iter().filter(|wanted| wanted.moves());
        let mut to: HashMap<_, _> = to
            .filter_map(|wanted| Some((wanted.old.as_ref()?.id, &wanted.to)))
            .collect();
        let mut moves = Vec::new();
        for (id, manifest) in &self.known {
            let from = &manifest.item.path;
            let (to, source) = (to.remove(id), self.relinks.get(id));
            if to.is_some() || source.is_some() {
                moves.push(Move {
                    id: *id,
                    from: from.clone(),
                    to: to.cloned().flatten().unwrap_or_else(|| from.clone()),
                    goes_back: false,
                    source: source.unwrap_or(&manifest.source).clone(),
                });
            }
        }
        if moves.is_empty() {
            return Ok(0);
        }
        let moved = moves::run(self.library, moves)?;
        let mut failed = HashSet::new();
        for (id, e) in moved.errors {
            failed.insert(id);
            errors.push(self.problem(id, e));
        }

        let mut done = 0;
        let count = self.wanted.len();
        let all = std::mem::take(&mut self.wanted).into_iter();
        let all = all.chain(std::mem::take(&mut self.same));
        for (i, mut wanted) in all.enumerate() {
            let place = wanted.old.as_mut().and_then(|old| {
                let path = moved.paths.get(&old.id)?;
                let from = wanted.from.to_str()?;
                old.relocate(&self.library.root, path, from);
                Some(old.id)
            });
            let Some(id) = place else {
                // It is new, or stays where it is.
                if i < count {
                    self.wanted.push(wanted);
                }
                continue;
            };
            if failed.contains(&id) {
                continue;
            }
            let old = wanted.old.as_ref().unwrap();
            if !old.is_done(&wanted) {
                self.wanted.push(wanted);
                continue;
            }
            if let Some(new) = old.record(self, &wanted)? {
                self.save(id, &new)?;
            }
            done += usize::from(i < count);
        }
        for (id, path) in moved.paths {
            if let Some(manifest) = self.known.get_mut(&id) {
                manifest.item.path = path;
                if let Some(source) = self.relinks.remove(&id) {
                    manifest.source = source;
                }
            }
        }
        Ok(done)
    }

    /// Makes or updates the items. Returns how many worked, and what went wrong
    /// with others, by their places. Those that weren't tried, or only failed
    /// because the run had to stop, are left out.
    fn make_all(&self, staging: &Path) -> Result<(usize, Vec<(usize, Error)>)> {
        let root = &self.library.root;
        // A new one each time, since a program that an interrupted run started
        // may still be writing.
        let converted =
            tempfile::tempdir_in(staging).map_err(|e| Error::io(staging, e))?;
        // It goes along with the rest of staging. Deleting itself could panic.
        let converted = converted.keep();
        let placing = Mutex::new(());
        let results = self.wanted.iter().map(|_| Mutex::new(None));
        let results: Vec<_> = results.collect();
        let block = files::free(root).map_or(1, |(_, block)| block);
        let (needs, room) = (self.needs(block), Room::default());
        let finish = |i: usize, result: Result<()>| {
            if let Err(e) = &result {
                self.note_trouble(e);
            }
            let _ = remove_all(&self.work(staging, i));
            if result.is_ok() || !self.is_stopped() {
                *lock(&results[i]) = Some(result);
            }
            room.give_back(&needs[i]);
        };
        let may_start = |job: &Job| match job {
            Job::Item(i) => room.take(root, &needs[*i]),
            Job::File(..) => true,
        };
        let stopped = || Error::Other("stopped".into());

        // The files of all items are spread over the cores, since one item can
        // have fewer files than that.
        let what = format!("syncing to {}", root.display());
        // An item without files to write is still something to do.
        let size = |i: usize| self.wanted[i].jobs().count().max(1);
        let files = (0..self.wanted.len()).map(size).sum();
        let put =
            |begun: &Begun, made: Vec<Made>| match &self.wanted[begun.i].old {
                Some(old) => self.replace(begun, old, made, &placing),
                None => self.put(begun, made, &placing),
            };
        let jobs = self.order(&needs).into_iter().map(Job::Item).collect();
        in_steps(&what, files, jobs, may_start, |job, done| match job {
            Job::Item(i) if self.is_stopped() => {
                finish(i, Err(stopped()));
                vec![]
            }
            Job::Item(i) => match self.begin(i, staging) {
                Ok(begun) => {
                    let begun = Arc::new(begun);
                    let files = self.wanted[i].jobs();
                    let jobs: Vec<_> =
                        files.map(|n| Job::File(begun.clone(), n)).collect();
                    if jobs.is_empty() {
                        let mut parts = lock(&begun.parts);
                        let made = parts.made.drain(..).flatten().collect();
                        finish(i, put(&begun, made));
                        done(1);
                    }
                    jobs
                }
                Err(e) => {
                    finish(i, Err(e));
                    done(size(i));
                    vec![]
                }
            },
            Job::File(begun, n) => {
                let failed =
                    self.is_stopped() || lock(&begun.parts).error.is_some();
                let made = (!failed).then(|| self.make(&begun, n, &converted));
                let mut parts = lock(&begun.parts);
                match made {
                    Some(Ok(made)) => parts.made[n] = Some(made),
                    Some(Err(e)) => {
                        parts.error = parts.error.take().or(Some(e))
                    }
                    None => {}
                }
                parts.left -= 1;
                if parts.left == 0 {
                    let result = match parts.error.take() {
                        Some(e) => Err(e),
                        None if self.is_stopped() => Err(stopped()),
                        None => {
                            let made = parts.made.drain(..).flatten();
                            put(&begun, made.collect())
                        }
                    };
                    finish(begun.i, result);
                }
                done(1);
                vec![]
            }
        });
        let (mut made, mut errors) = (0, Vec::new());
        for (i, result) in results.iter().enumerate() {
            match lock(result).take() {
                Some(Ok(())) => made += 1,
                Some(Err(e)) => errors.push((i, e)),
                None => {}
            }
        }
        Ok((made, errors))
    }

    /// The number of an item's manifest.
    fn id(&self, i: usize) -> u64 {
        match &self.wanted[i].old {
            Some(old) => old.id,
            None => self.next + i as u64,
        }
    }

    /// The part of staging for an item.
    fn work(&self, staging: &Path, i: usize) -> PathBuf {
        staging.join(self.id(i).to_string())
    }

    /// Reads an item again, with the content that has to be written.
    fn begin(&self, i: usize, staging: &Path) -> Result<Begun> {
        let approved = &self.wanted[i];
        let (library, from) = (self.library, &approved.from);
        let work = self.work(staging, i);
        let built = match approved.old {
            Some(_) => work.join(NEW),
            None => built(&work),
        };
        make_dir(&work)?;
        make_dir(&built)?;
        let mut wanted = Wanted::read(
            library,
            self.target,
            &self.source,
            &self.cache,
            from,
            true,
        )?;
        if !wanted.same(approved) {
            return Err(Error::Changed(from.clone()));
        }
        if let Some(old) = &approved.old {
            old.check_unchanged()?;
        }
        let mut added = Vec::new();
        for (k, new) in wanted.added.iter_mut().enumerate() {
            let old = approved.old.as_ref();
            if let Some(kept) = old.and_then(|old| old.left(approved, k)) {
                added.push(kept);
                continue;
            }
            create(&built, new, &work)?;
            new.data.bytes = None;
            let stat = Stat::of(&built.join(&new.name))?;
            added.push(Added {
                name: new.name.clone(),
                hash: new.data.hash.clone(),
                size: stat.size,
                modified: stat.modified,
            });
        }
        let parts = Parts {
            made: (0..wanted.files.len())
                .map(|n| approved.old.as_ref()?.kept(n))
                .collect(),
            left: approved.jobs().count(),
            error: None,
        };
        Ok(Begun {
            i,
            work,
            built,
            wanted,
            added,
            parts: Mutex::new(parts),
        })
    }

    /// Makes one file that holds what it should, from the source or from the
    /// copy that is here.
    fn make(&self, begun: &Begun, n: usize, converted: &Path) -> Result<Made> {
        let (library, wanted) = (self.library, &begun.wanted);
        let (item, from) = (&wanted.item, &wanted.from);
        let (file, original) = (&item.files[n], &wanted.files[n]);
        let to = begun.built.join(&file.name);
        if let Some(old) = &self.wanted[begun.i].old
            && let Use::Tag(i) = old.uses[n]
        {
            return self.retag(begun, n, old.copy(i), &to);
        }
        let reading = self.source.share(from)?;
        original.check_unchanged()?;
        let converts = self.target.filter(|_| original.converts);
        let write = |from: &Path| {
            let fields = written_fields(library.kind, item, file);
            library.kind.write_synced(from, &to, &fields, &file.extra)
        };
        let hash = match converts {
            Some(target) => {
                // Under another name, so that no program gets an odd one.
                let ext = to.extension().unwrap_or_default();
                let temp = converted.join(format!("{}-{n}", self.id(begun.i)));
                let temp = temp.with_extension(ext);
                let convert = || {
                    target.convert(&original.path, &original.hash, &temp)?;
                    rename_new(&temp, &to)?;
                    library.kind.hash(&to)
                };
                let made = convert().map_err(|e| {
                    self.note_trouble(&e);
                    let _ = fs::remove_file(&temp);
                    match e {
                        Error::Changed(_) => e,
                        e => e.within(&original.name(from)),
                    }
                })?;
                write(&original.path)?;
                made.hash
            }
            None => {
                copy(&original.path, &to)?;
                original.hash.clone()
            }
        };
        original.check_unchanged()?;
        // The source isn't needed any more, so `fix` can go on there.
        drop(reading);

        let differs = || differs(library.kind, item, file, &hash, &to);
        let mut written = converts.is_some();
        let mut finish = || {
            if !written && differs()?.is_some() {
                write(&to)?;
                written = true;
            }
            if written {
                crash_point();
                if let Some(name) = differs()? {
                    return Err(not_written(&original.path, &name));
                }
                flush_path(&to)?;
            }
            Ok(())
        };
        if let Err(e) = finish() {
            if converts.is_none() {
                self.source.check_content(from, &original.path, &hash)?;
            }
            return Err(e);
        }
        let stat = Stat::of(&to)?;
        Ok(Made {
            source: original.source.clone(),
            hash,
            made: original.made.clone(),
            encoder: match converts {
                Some(_) => self.encoder.clone(),
                None => original.encoder.clone(),
            },
            size: stat.size,
            modified: stat.modified,
        })
    }

    /// Makes a file from the copy that is here, by writing its tags again.
    fn retag(
        &self,
        begun: &Begun,
        n: usize,
        (here, made): (PathBuf, &Made),
        to: &Path,
    ) -> Result<Made> {
        let (kind, wanted) = (self.library.kind, &begun.wanted);
        let (item, from) = (&wanted.item, &wanted.from);
        let (file, original) = (&item.files[n], &wanted.files[n]);
        copy(&here, to)?;
        let reading = self.source.share(from)?;
        original.check_unchanged()?;
        let fields = written_fields(kind, item, file);
        kind.write_synced(&original.path, to, &fields, &file.extra)?;
        original.check_unchanged()?;
        drop(reading);
        crash_point();
        if let Some(name) = differs(kind, item, file, &made.hash, to)? {
            if kind.hash(&here)?.hash != made.hash {
                return Err(Error::invalid(
                    &here,
                    "is damaged, so delete it to have it made again",
                ));
            }
            return Err(not_written(&here, &name));
        }
        flush_path(to)?;
        let stat = Stat::of(to)?;
        Ok(Made {
            size: stat.size,
            modified: stat.modified,
            ..made.clone()
        })
    }

    /// Puts the finished files of an item that is here in their places.
    fn replace(
        &self,
        begun: &Begun,
        old: &Revision,
        made: Vec<Made>,
        placing: &Mutex<()>,
    ) -> Result<()> {
        let (library, wanted) = (self.library, &begun.wanted);
        let added = begun.added.clone();
        let manifest = self.manifest(wanted, old.folder(), made, added)?;
        let text = manifest.to_text(library.kind.schema());
        files::write_synced(&begun.work.join(MANIFEST), text.as_bytes())?;
        crash_point();
        old.replacement(wanted).prepare(&begun.work)?;
        old.check_unchanged()?;
        old.check_free(&library.root, wanted)?;
        replace::start(library, &begun.work, old.id, placing)
    }

    fn manifest(
        &self,
        wanted: &Wanted,
        path: &Path,
        files: Vec<Made>,
        added: Vec<Added>,
    ) -> Result<Manifest> {
        let mut item = wanted.item.clone();
        item.path = path.to_owned();
        Ok(Manifest {
            source: utf8(&wanted.from)?.to_owned(),
            item,
            names: wanted.names.clone(),
            files,
            added,
        })
    }

    /// Moves a finished item to its place.
    fn put(
        &self,
        begun: &Begun,
        made: Vec<Made>,
        placing: &Mutex<()>,
    ) -> Result<()> {
        let (library, wanted) = (self.library, &begun.wanted);
        let built = &begun.built;
        files::sync_dir(built);

        // One at a time, since items can share the folders above them.
        let _placing = lock(placing);
        let root = &library.root;
        let path = folders::settle(root, Path::new(""), &wanted.item.path)?;
        check_place(root, &path)?;
        let manifest =
            self.manifest(wanted, &path, made, begun.added.clone())?;
        let staged = begun.work.join(MANIFEST);
        let text = manifest.to_text(library.kind.schema());
        files::write_synced(&staged, text.as_bytes())?;
        crash_point();
        // It goes first, so that a folder in its place always has one. While
        // the copies are still in staging, it doesn't count.
        let record = manifest::path(root, self.id(begun.i));
        publish(&staged, &record)?;
        if let Err(e) = put_folder(root, built, &path) {
            forget(root, &record)?;
            return Err(e);
        }
        Ok(())
    }
}

/// A step towards making the items.
enum Job {
    Item(usize),
    /// One of an item's files.
    File(Arc<Begun>, usize),
}

/// An item that is put together in staging.
struct Begun {
    /// Its place in `Sync::wanted`.
    i: usize,
    work: PathBuf,
    /// The folder in that for the files.
    built: PathBuf,
    wanted: Wanted,
    /// The finished files beside the item's own.
    added: Vec<Added>,
    parts: Mutex<Parts>,
}

struct Parts {
    /// The finished files, in the same order as the item's.
    made: Vec<Option<Made>>,
    left: usize,
    /// The first problem. The other files are skipped then.
    error: Option<Error>,
}

fn not_written(path: &Path, name: &str) -> Error {
    Error::invalid(
        path,
        format!("not synced, because {name} didn't read back as written"),
    )
}

fn lock<T>(mutex: &Mutex<T>) -> MutexGuard<'_, T> {
    mutex.lock().unwrap_or_else(PoisonError::into_inner)
}

impl Original {
    /// Its path in the library it is from, for errors.
    fn name(&self, item: &Path) -> PathBuf {
        item.join(self.path.file_name().unwrap_or_default())
    }

    fn check_unchanged(&self) -> Result<()> {
        match Stat::of(&self.path)? == self.stat {
            true => Ok(()),
            false => Err(Error::Changed(self.path.clone())),
        }
    }
}

impl Wanted {
    /// Works out what an item should be here, from what `fix` would make of
    /// it in the source. All the content that has to be written is only there if
    /// `writing` is set.
    fn read(
        library: &Library,
        target: Option<&dyn Target>,
        source: &Upstream,
        cache: &Cache,
        from: &Path,
        writing: bool,
    ) -> Result<Self> {
        utf8(from)?;
        let _reading = source.share(from)?;
        let Listed {
            mut item,
            mut names,
            mut files,
            others,
            new,
            settings,
        } = source.read(cache, from)?;
        let mut added = Vec::new();
        if !library.sync.is_empty() {
            let paths = files.iter().map(|file| file.path.clone());
            let origin = Origin {
                dir: &source.library.root.join(from),
                files: &paths.collect::<Vec<_>>(),
                others: &others,
                new: &new,
                settings: &settings,
                writing,
                cache,
            };
            added = library
                .kind
                .adapt(&origin, &library.sync, &mut item)
                .map_err(|e| match e {
                    Error::Changed(_) => e,
                    e => e.within(from),
                })?;
            added.sort_by(|a, b| a.name.cmp(&b.name));
        }
        tidy(&mut item, library.kind.schema());
        for (original, file) in files.iter_mut().zip(&mut item.files) {
            // One that was converted before stays what it is.
            let target = target.filter(|_| original.made == COPY);
            let ext = target.and_then(|t| t.extension(&original.path));
            if let (Some(target), Some(ext)) = (target, ext) {
                original.expected = target
                    .check_source(&original.path)
                    .map_err(|e| e.within(&original.name(from)))?;
                original.converts = true;
                original.made = library.convert.clone().unwrap_or_default();
                // It gets its new name with this extension.
                let name = Path::new(&file.name).with_extension(ext);
                file.name = name.to_string_lossy().into_owned();
            }
        }
        library.names.apply(&mut item, &names).map_err(|e| {
            Error::invalid(
                from,
                format!(
                    "can't be named here, unless [names] in its overrides \
                     changes that: {e}"
                ),
            )
        })?;
        let bytes = added.iter().map(|new| new.data.bytes.as_deref());
        let sizes = bytes.map(|bytes| bytes.map_or(0, <[u8]>::len) as u64);
        let added_sizes = sizes.collect();
        names.files.retain(|_, fields| !fields.is_empty());
        Ok(Wanted {
            from: from.to_owned(),
            item,
            names,
            files,
            added,
            added_sizes,
            old: None,
            to: None,
        })
    }

    /// Whether the item is here, but in another folder than it should be.
    fn moves(&self) -> bool {
        let old = self.old.as_ref().map(Revision::folder);
        old.is_some_and(|old| self.to.as_deref().is_some_and(|to| to != old))
    }

    /// The places of the files that have to be written.
    fn jobs(&self) -> impl Iterator<Item = usize> {
        (0..self.files.len()).filter(|&n| {
            let how = self.old.as_ref().map(|old| old.uses[n]);
            !matches!(how, Some(Use::Keep(_)))
        })
    }

    /// The files that are copied or converted.
    fn built(&self) -> impl Iterator<Item = &Original> {
        let files = self.files.iter().enumerate();
        let old = self.old.as_ref();
        files
            .filter(move |(n, _)| {
                old.is_none_or(|old| old.uses[*n] == Use::Build)
            })
            .map(|(_, file)| file)
    }

    /// Whether nothing of what the item here holds is in the source's any more.
    fn gives_up(&self) -> bool {
        let old = self.old.as_ref();
        old.is_some_and(|old| old.gives_up(self))
    }

    /// The content of the item here that isn't in the source's any more.
    fn lost(&self) -> Vec<String> {
        let old = self.old.as_ref();
        old.map(|old| old.lost(self)).unwrap_or_default()
    }

    /// Whether one of the files beside the item's own has to be written.
    fn is_fresh(&self, k: usize) -> bool {
        self.old.as_ref().is_none_or(|old| old.fresh[k])
    }

    /// Lets go of covers and such, since copying reads the item again.
    fn forget_content(&mut self) {
        let of_files = self.item.files.iter_mut().flat_map(|file| {
            let extra = file.extra.iter_mut().map(|(_, value)| value);
            file.fields.values_mut().chain(extra)
        });
        for value in self.item.fields.values_mut().chain(of_files) {
            if let Value::Data(data) = value {
                data.bytes = None;
            }
        }
        for new in &mut self.added {
            new.data.bytes = None;
        }
    }

    fn same(&self, other: &Self) -> bool {
        self.item == other.item
            && self.names == other.names
            && self.added == other.added
            && self.files.len() == other.files.len()
            && self.files.iter().zip(&other.files).all(|(a, b)| {
                (&a.hash, &a.source, &a.made) == (&b.hash, &b.source, &b.made)
            })
    }

    /// What to note about it once it is made.
    fn noted(&self, id: u64) -> Noted {
        let old = self.old.as_ref().map(Revision::folder);
        Noted {
            id,
            path: old.unwrap_or(&self.item.path).to_owned(),
            source: self.from.clone(),
            content: self.content(),
        }
    }

    fn content(&self) -> Vec<String> {
        sorted(self.files.iter().map(|file| &file.source))
    }
}

/// Drops values that are the same as having none, unless they hide one of the
/// whole item, and those that only `normalize` uses.
fn tidy(item: &mut Item, schema: &Schema) {
    let known = |name: &str| {
        schema
            .field(name)
            .is_some_and(|def| def.role != Role::Source)
    };
    item.fields.retain(|name, v| known(name) && !v.is_empty());
    for file in &mut item.files {
        file.fields.retain(|name, v| {
            if v.is_empty() {
                *v = Value::cleared();
            }
            known(name) && (!v.is_empty() || item.fields.contains_key(name))
        });
    }
}

/// The content that an item's files were made from, in a fixed order.
fn content(manifest: &Manifest) -> Vec<String> {
    sorted(manifest.files.iter().map(|file| &file.source))
}

fn sorted<'a>(hashes: impl Iterator<Item = &'a ContentHash>) -> Vec<String> {
    let mut hashes: Vec<_> = hashes.map(ContentHash::to_string).collect();
    hashes.sort();
    hashes
}

fn utf8(path: &Path) -> Result<&str> {
    path.to_str()
        .ok_or_else(|| Error::invalid(path, "path must be UTF-8"))
}

/// Checks that nothing is at `path` in a synced library, apart from a folder of
/// junk, and that the folders above it are its own.
fn check_place(root: &Path, path: &Path) -> Result<()> {
    check_above(root, path)?;
    let full = root.join(path);
    match exists(&full)? && !has_only_junk(&full) {
        true => Err(in_the_way(path)),
        false => Ok(()),
    }
}

/// Moves a finished folder to `path`, where nothing can be. If that fails, only
/// the folders made for it are removed.
fn put_folder(root: &Path, from: &Path, path: &Path) -> Result<()> {
    check_place(root, path)?;
    let made = folders::create_parents(root, path)?;
    crash_point();
    let target = root.join(path);
    if exists(&target)? {
        remove_empty(&target).map_err(|e| Error::io(&target, e))?;
    }
    rename_new(from, &target).inspect_err(|_| folders::remove_made(&made))?;
    files::sync_dir(target.parent().unwrap_or(root));
    Ok(())
}

fn in_the_way(path: &Path) -> Error {
    Error::invalid(
        path,
        "is in the way, since it isn't from Jeeves, so move or delete it",
    )
}

/// Checks that the folders above `path` that are there belong to the synced
/// library.
fn check_above(root: &Path, path: &Path) -> Result<()> {
    let mut above: Vec<_> = path.ancestors().skip(1).collect();
    above.pop();
    for above in above.into_iter().rev() {
        let dir = root.join(above);
        let refuse = |problem: &str| {
            let above = above.display();
            Err(Error::invalid(path, format!("{problem}: {above}")))
        };
        match fs::symlink_metadata(&dir) {
            Ok(meta) if !meta.is_dir() => {
                return refuse("needs a folder where something else is");
            }
            Ok(_) if exists(&library_path(&dir))? => {
                return refuse("would be inside another library");
            }
            Ok(_) => {}
            Err(e) if e.kind() == ErrorKind::NotFound => return Ok(()),
            Err(e) => return Err(Error::io(&dir, e)),
        }
    }
    Ok(())
}

/// Checks that the source has any items.
fn check_any(source: &Library, walked: &Walked) -> Result<()> {
    if !walked.items.is_empty() {
        return Ok(());
    }
    let problem = match walked.unreadable.first() {
        Some(dir) => format!(
            "has no items that can be read, and can't look in {}",
            dir.display()
        ),
        None => "has no items, so there is nothing to sync".into(),
    };
    Err(Error::invalid(&source.root, problem))
}

/// Finds the items in the source, and the other libraries in it, which are left
/// out. Stops if a folder is in both libraries, as one that is mounted twice can
/// be.
fn walk(library: &Library, source: &Library) -> Result<(Walked, Vec<PathBuf>)> {
    let mut folders = HashMap::from([(id(&source.root)?, source.root.clone())]);
    // Linux gives a folder on FAT or exFAT another inode when it is read again,
    // which can't happen while it is open.
    let _open = [&source.root, &library.root].map(fs::File::open);
    let own = id(&library.root)?;
    let (mut walked, mut skipped) = (Walked::default(), Vec::new());
    let mut enter = |dir: &Path| {
        let path = source.root.join(dir);
        let id = id(&path)?;
        if id == own {
            return Err(shared(&library.root, &path));
        }
        if exists(&library_path(&path))? {
            skipped.push(dir.to_owned());
            return Ok(false);
        }
        folders.insert(id, path);
        Ok(true)
    };
    source.walk(Path::new(""), None, &mut enter, &mut walked)?;
    // What lost its lockfile has an error here, since it could be any item.
    walked.items.extend(walked.unlocked.iter().cloned());
    walked.items.sort();
    check_below(&library.root, &folders)?;
    Ok((walked, skipped))
}

/// Checks that no folder below `dir` is one of the source's. Folders that can't
/// be read are left out, since nothing can be written to them either.
fn check_below(dir: &Path, source: &HashMap<Id, PathBuf>) -> Result<()> {
    let entries = match entries(dir) {
        Err(e) if e.kind() == ErrorKind::PermissionDenied => return Ok(()),
        entries => entries.map_err(|e| Error::io(dir, e))?,
    };
    for entry in entries {
        if !entry.is_dir() || entry.name == DIR {
            continue;
        }
        let path = dir.join(entry.name);
        if let Some(other) = source.get(&id(&path)?) {
            return Err(shared(&path, other));
        }
        if !matches!(exists(&library_path(&path)), Ok(true)) {
            check_below(&path, source)?;
        }
    }
    Ok(())
}

fn shared(path: &Path, source: &Path) -> Error {
    let source = source.display();
    Error::invalid(
        path,
        format!("is the same folder as {source}, in the library to sync from"),
    )
}

fn id(dir: &Path) -> Result<Id> {
    let meta = fs::symlink_metadata(dir).map_err(|e| Error::io(dir, e))?;
    Ok((meta.dev(), meta.ino()))
}

/// Where an item is put together in its part of staging.
fn built(work: &Path) -> PathBuf {
    work.join("item")
}

/// The first number that no manifest has, also none of an item that an
/// interrupted run left in `.jeeves/pending`.
fn next(root: &Path, ids: &[u64]) -> Result<u64> {
    let pending = manifest::numbers(&replace::folder(root), "")?;
    let moving = manifest::numbers(&moves::folder(root), "")?;
    let all = ids.iter().chain(&pending).chain(&moving);
    Ok(all.max().map_or(1, |last| last + 1))
}

/// Whether the item of a manifest is still in staging.
fn unfinished(root: &Path, id: u64) -> Result<bool> {
    exists(&built(&files::staging(root).join(id.to_string())))
}

/// A file that is there while `sync` changes the library, and after that if it
/// didn't get to the end.
fn incomplete(root: &Path) -> PathBuf {
    root.join(DIR).join("syncing")
}

fn is_incomplete(root: &Path) -> Result<bool> {
    exists(&incomplete(root))
}

fn set_complete(root: &Path) -> Result<()> {
    let path = incomplete(root);
    if is_incomplete(root)? {
        fs::remove_file(&path).map_err(|e| Error::io(&path, e))?;
        files::sync_dir(&root.join(DIR));
    }
    Ok(())
}

/// Cleans up after a run that was interrupted. An item that didn't get to its
/// place is forgotten, so that it is copied again. Empty folders that may have
/// been made for it stay, since nothing says whose they are.
fn recover(root: &Path) -> Result<()> {
    if !exists(&files::staging(root))? {
        return Ok(());
    }
    for id in manifest::list(root)? {
        if unfinished(root, id)? {
            forget(root, &manifest::path(root, id))?;
        }
    }
    files::clear_staging(root)
}

/// Removes the manifest of an item that isn't in its place.
fn forget(root: &Path, manifest: &Path) -> Result<()> {
    fs::remove_file(manifest).map_err(|e| Error::io(manifest, e))?;
    files::sync_dir(&manifest::folder(root));
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::{Fields, FileData, Hashed, Kind, Settings, Source};

    struct Nothing;

    static SCHEMA: Schema = Schema {
        fields: &[],
        settings: &[],
    };

    impl Kind for Nothing {
        fn schema(&self) -> &'static Schema {
            &SCHEMA
        }
        fn default_config(&self) -> &'static str {
            ""
        }
        fn is_media(&self, _: &str) -> bool {
            false
        }
        fn read(&self, _: &Path) -> Result<FileData> {
            unreachable!()
        }
        fn hash(&self, _: &Path) -> Result<Hashed> {
            unreachable!()
        }
        fn can_write(&self) -> bool {
            false
        }
        fn write(
            &self,
            _: &Path,
            _: &Fields,
            _: &[(String, Value)],
        ) -> Result<()> {
            unreachable!()
        }
        fn normalize(&self, item: Item, _: &Settings) -> Result<Item> {
            Ok(item)
        }
        fn derive(&self, item: Item) -> Item {
            item
        }
        fn source(&self) -> Option<&'static dyn Source> {
            None
        }
    }

    fn library(root: &Path) -> Library {
        let path = library_path(root);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        let text = "version = 1\nkind = \"x\"\n\
                    names = { path = [\"a\"], file = \"b\" }\n";
        fs::write(path, text).unwrap();
        Library::find(root, |_| Some(&Nothing)).unwrap()
    }

    /// A folder inside the other library has the same device and inode as a bind
    /// mount of it would, and `walk` doesn't look at paths.
    #[test]
    fn folders_in_both_libraries_are_found() {
        let dir = tempfile::tempdir().unwrap();
        let outer = library(dir.path());
        let below = dir.path().join("a/b");
        fs::create_dir_all(&below).unwrap();
        fs::create_dir_all(dir.path().join("other/c")).unwrap();
        library(&dir.path().join("other"));
        let (_, skipped) =
            walk(&library(&dir.path().join("other/c")), &outer).unwrap();
        assert_eq!(skipped, [Path::new("other")]);

        let inner = library(&below);
        for (synced, source) in [(&inner, &outer), (&outer, &inner)] {
            let err = walk(synced, source).unwrap_err().to_string();
            assert!(err.contains("is the same folder as"), "{err}");
        }
    }
}
