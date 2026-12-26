//! Makes a synced library hold what the one it is a copy of does.

mod replace;
mod revision;

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs;
use std::io::ErrorKind;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};

use super::apply::{Guard, create, difference, written_fields};
use super::config::{
    DIR, FindKind, NameOverrides, Walked, library_path, toml_value,
};
use super::diff::Change;
use super::files::{self, Stat, crash_point, exists, publish, rename_new};
use super::folders;
use super::import::copy;
use super::manifest::{self, Added, COPY, Made, Manifest};
use super::names::fold;
use super::plan::plan_now;
use super::{
    Cache, ContentHash, Error, File, Item, Library, NewFile, Origin, Result,
    Role, Schema, Target, Value, in_parallel, in_steps,
};
use replace::{MANIFEST, NEW};
use revision::{Revision, Use};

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
    guard: Guard,
}

/// What a synced library needs.
pub struct Sync<'a> {
    library: &'a Library,
    /// How files are converted, unless all of them are only copied.
    target: Option<&'static dyn Target>,
    /// The program that converts files. Only known if any need it.
    encoder: Option<String>,
    source: Library,
    cache: Cache,
    wanted: Vec<Wanted>,
    /// The number of the next manifest.
    next: u64,
    /// Items that are here, but not in the source any more.
    pub gone: Vec<PathBuf>,
    /// Other libraries inside the source.
    pub skipped: Vec<PathBuf>,
    /// Folders in the source that can't be read. What was synced from them
    /// before isn't in `gone`.
    pub unreadable: Vec<PathBuf>,
    /// What is wrong with single items.
    pub errors: Vec<Error>,
    _guard: Guard,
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
}

struct Original {
    path: PathBuf,
    stat: Stat,
    hash: ContentHash,
    /// Whether it is converted, and not only copied.
    converts: bool,
}

/// What has to be done for an item, for the review.
#[derive(Default)]
pub struct Steps<'a> {
    /// Its folder in the synced library.
    pub path: PathBuf,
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
    /// Its place in `Sync::wanted`.
    i: usize,
}

impl Steps<'_> {
    /// Whether files are removed, or changes made here are undone.
    pub fn loses(&self) -> bool {
        [&self.removed, &self.edited, &self.deleted]
            .iter()
            .any(|names| !names.is_empty())
    }
}

/// What an item of the source is to the synced library.
enum State {
    New,
    /// Nothing has to change, or only the manifest with this number.
    Same(Option<(u64, Manifest)>),
    Changed(Revision),
    Interrupted,
    Refused(String),
}

/// What identifies a folder, whatever path leads to it.
type Id = (u64, u64);

impl<'a> Claim<'a> {
    /// Also finishes what an interrupted run began, and cleans up after it,
    /// unless `dry_run` is set. That doesn't need the other library.
    pub fn take(library: &'a Library, dry_run: bool) -> Result<Self> {
        let Some(from) = &library.sync_from else {
            return Err(Error::invalid(
                &library.root,
                "not a synced library, since its library.toml has no \
                 sync_from",
            ));
        };
        let guard = Guard::take(&library.root)?;
        let root = &library.root;
        let (mut finished, mut errors) = (Vec::new(), Vec::new());
        let mut interrupted = Vec::new();
        if dry_run {
            for id in replace::list(root)? {
                let path = manifest::path(root, id);
                let old = Manifest::load(&path, library.kind.schema())?;
                interrupted.push(old.item.path);
            }
        } else {
            recover(root)?;
            (finished, errors) = replace::recover(library)?;
        }
        Ok(Claim {
            library,
            from,
            finished,
            interrupted,
            errors,
            guard,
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
        dry_run: bool,
    ) -> Result<Self> {
        let library = claim.library;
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
        if !exists(from)? {
            return Err(Error::invalid(
                from,
                "the library to sync from isn't there, so mount it, or use \
                 --from if it is somewhere else",
            ));
        }
        let source = library.open_source(from, find_kind)?;
        if source.sync_from.is_some() {
            return Err(Error::invalid(
                &source.root,
                "is a synced library itself, and syncing from one isn't \
                 built yet",
            ));
        }
        let (walked, skipped) = walk(library, &source)?;
        let items = &walked.items;
        if items.is_empty() {
            let problem = match walked.unreadable.first() {
                Some(dir) => format!(
                    "has no items that can be read, and can't look in {}",
                    dir.display()
                ),
                None => "has no items, so there is nothing to sync".into(),
            };
            return Err(Error::invalid(&source.root, problem));
        }
        let mut cache = Cache::open();
        cache.keep_out_of(&source.root);

        let interrupted: HashSet<_> =
            replace::list(&library.root)?.into_iter().collect();
        let ids = manifest::list(&library.root)?;
        let mut known = BTreeMap::new();
        for id in &ids {
            // The item never got to its place.
            if unfinished(&library.root, *id)? {
                continue;
            }
            let path = manifest::path(&library.root, *id);
            let manifest = Manifest::load(&path, library.kind.schema())?;
            let from = PathBuf::from(&manifest.source);
            if known.insert(from, (*id, manifest)).is_some() {
                return Err(Error::invalid(
                    &path,
                    "another manifest has the same source",
                ));
            }
        }

        let here: HashSet<_> = items.iter().collect();
        let gone: Vec<_> = known
            .iter()
            .filter(|(from, _)| !here.contains(from) && !walked.is_hidden(from))
            .map(|(_, (_, manifest))| manifest)
            .collect();
        // An item keeps its content when it moves.
        let moved: HashSet<_> = gone.iter().map(|m| content(m)).collect();

        let mut sync = Sync {
            library,
            target,
            encoder: None,
            source,
            cache,
            wanted: Vec::new(),
            next: ids.last().map_or(1, |last| last + 1),
            gone: gone.iter().map(|m| m.item.path.clone()).collect(),
            skipped,
            unreadable: Vec::new(),
            errors: Vec::new(),
            _guard: claim.guard,
        };
        let (source, cache) = (&sync.source, &sync.cache);
        let what = format!("reading {}", source.root.display());
        let states = in_parallel(&what, items.len(), |i| {
            let state = || {
                if let Some(inner) = walked.nested.get(&items[i]) {
                    let inner = inner.display();
                    return Err(Error::invalid(
                        &items[i],
                        format!("holds another item, {inner}"),
                    ));
                }
                let (item, writing) = (&items[i], false);
                let mut wanted = Wanted::read(
                    library, target, source, cache, item, writing,
                )?;
                wanted.forget_content();
                let state = match known.get(&items[i]) {
                    Some((id, _)) if interrupted.contains(id) => {
                        State::Interrupted
                    }
                    Some((id, old)) => sync.compare(&wanted, *id, old)?,
                    None if moved.contains(&wanted.content()) => {
                        State::Refused(
                            "moved in the library it is from, and following \
                             that isn't built yet"
                                .into(),
                        )
                    }
                    None => State::New,
                };
                Ok((wanted, state))
            };
            Ok(state())
        })?;

        let records = sync.place(states, &known);
        if !dry_run && !records.is_empty() {
            for (id, manifest) in records {
                let text = manifest.to_text(library.kind.schema());
                let path = manifest::path(&library.root, id);
                files::write_small(&library.root, &path, &text)?;
            }
            files::clear_staging(&library.root)?;
        }
        sync.unreadable = walked.unreadable;
        // Asked once, and not for every file.
        let built = |wanted: &Wanted| wanted.built().any(|file| file.converts);
        if let Some(target) = target
            && sync.wanted.iter().any(built)
        {
            sync.encoder = Some(target.encoder()?);
        }
        Ok(sync)
    }

    /// Sorts out which items can have the places they need. Returns the
    /// manifests that have to change although their items don't.
    fn place(
        &mut self,
        states: Vec<Result<(Wanted, State)>>,
        known: &BTreeMap<PathBuf, (u64, Manifest)>,
    ) -> Vec<(u64, Manifest)> {
        let mut records = Vec::new();
        let place = |path: &Path| fold(&path.to_string_lossy());
        let mut claims: HashMap<String, Vec<PathBuf>> = HashMap::new();
        for (wanted, _) in states.iter().flatten() {
            let claim = claims.entry(place(&wanted.item.path)).or_default();
            claim.push(wanted.from.clone());
        }
        let taken: HashMap<_, _> = known
            .values()
            .map(|(_, manifest)| (place(&manifest.item.path), manifest))
            .collect();
        for state in states {
            let (mut wanted, state) = match state {
                Ok(state) => state,
                Err(e) => {
                    self.errors.push(e);
                    continue;
                }
            };
            let path = &wanted.item.path;
            let refuse =
                |problem: String| Error::invalid(&wanted.from, problem);
            let mut others = claims[&place(path)]
                .iter()
                .filter(|from| **from != wanted.from);
            if let Some(other) = others.next() {
                let more = match others.count() {
                    0 => String::new(),
                    n => format!(" and {n} more"),
                };
                self.errors.push(refuse(format!(
                    "would be at {}, and so would {}{more}",
                    path.display(),
                    other.display()
                )));
                continue;
            }
            match state {
                State::Interrupted => {}
                State::Same(record) => records.extend(record),
                State::Refused(why) => self.errors.push(refuse(why)),
                State::Changed(old) => {
                    match old.check_free(&self.library.root, &wanted) {
                        Ok(()) => {
                            wanted.old = Some(old);
                            self.wanted.push(wanted);
                        }
                        Err(e) => self.errors.push(e),
                    }
                }
                State::New => {
                    let above = path
                        .ancestors()
                        .find_map(|path| taken.get(&place(path)).copied());
                    let free = match above {
                        Some(manifest) => Err(refuse(format!(
                            "would be at {}, which is still taken by {}",
                            path.display(),
                            manifest.source
                        ))),
                        None => check_place(&self.library.root, path),
                    };
                    match free {
                        Ok(()) => self.wanted.push(wanted),
                        Err(e) => self.errors.push(e),
                    }
                }
            }
        }
        records
    }

    /// The `[sync]` settings that are set, as they are written.
    pub fn settings(&self) -> Vec<String> {
        let settings = self.library.sync.iter();
        settings
            .map(|(name, v)| format!("{name} = {}", toml_value(v)))
            .collect()
    }

    pub fn steps(&self) -> impl Iterator<Item = Steps<'_>> {
        self.wanted.iter().enumerate().map(|(i, wanted)| {
            let mut steps = Steps {
                path: self.folder(wanted).to_owned(),
                is_update: wanted.old.is_some(),
                i,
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
        })
    }

    /// The changes to an item that was synced before, field by field. Edits
    /// that are undone aren't among them.
    pub fn changes(&self, steps: &Steps) -> Vec<Change> {
        let wanted = &self.wanted[steps.i];
        let old = wanted.old.as_ref();
        old.map(|old| old.changes(self, wanted)).unwrap_or_default()
    }

    /// The item's folder in the synced library. One that was synced before
    /// stays where it is.
    fn folder<'b>(&self, wanted: &'b Wanted) -> &'b Path {
        match &wanted.old {
            Some(old) => old.folder(),
            None => &wanted.item.path,
        }
    }

    /// Makes or updates the items. Returns how many worked, and what went wrong
    /// with the others.
    pub fn run(&self) -> Result<(usize, Vec<Error>)> {
        let root = &self.library.root;
        let staging = files::create_staging(root)?;
        let manifests = manifest::folder(root);
        fs::create_dir_all(&manifests).map_err(|e| Error::io(&manifests, e))?;
        // A new one each time, since a program that an interrupted run started
        // may still be writing.
        let converted = tempfile::tempdir_in(&staging)
            .map_err(|e| Error::io(&staging, e))?;
        let placing = Mutex::new(());
        let results = self.wanted.iter().map(|_| Mutex::new(None));
        let results: Vec<_> = results.collect();
        let finish = |i: usize, result: Result<()>| {
            let _ = fs::remove_dir_all(self.work(&staging, i));
            *lock(&results[i]) = Some(result);
        };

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
        let jobs = (0..self.wanted.len()).map(Job::Item).collect();
        in_steps(&what, files, jobs, |job, done| match job {
            Job::Item(i) => match self.begin(i, &staging) {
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
                let failed = lock(&begun.parts).error.is_some();
                let made =
                    (!failed).then(|| self.make(&begun, n, converted.path()));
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
        drop(converted);
        files::clear_staging(root)?;
        let total = results.len();
        let errors: Vec<_> = results
            .iter()
            .filter_map(|result| lock(result).take()?.err())
            .collect();
        Ok((total - errors.len(), errors))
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
        fs::create_dir_all(&built).map_err(|e| Error::io(&built, e))?;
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
        let reading = Guard::share(&self.source.root.join(from))?;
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

        let differs = || self.differs(item, file, &hash, &to);
        let mut written = converts.is_some();
        if !written && differs()?.is_some() {
            write(&to)?;
            written = true;
        }
        if written {
            crash_point();
            if let Some(name) = differs()? {
                return Err(not_written(&original.path, &name));
            }
            sync_file(&to)?;
        }
        let stat = Stat::of(&to)?;
        Ok(Made {
            source: original.hash.clone(),
            hash,
            made: self.made(original).to_owned(),
            encoder: converts.and(self.encoder.clone()),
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
        let reading = Guard::share(&self.source.root.join(from))?;
        original.check_unchanged()?;
        let fields = written_fields(kind, item, file);
        kind.write_synced(&original.path, to, &fields, &file.extra)?;
        original.check_unchanged()?;
        drop(reading);
        crash_point();
        if let Some(name) = self.differs(item, file, &made.hash, to)? {
            if kind.hash(&here)?.hash != made.hash {
                return Err(Error::invalid(
                    &here,
                    "is damaged, so delete it to have it made again",
                ));
            }
            return Err(not_written(&here, &name));
        }
        sync_file(to)?;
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
        let target = root.join(&path);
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
        let put = || {
            let made = folders::create_parents(root, &manifest.item.path)?;
            crash_point();
            rename_new(built, &target)
                .inspect_err(|_| folders::remove_made(&made))
        };
        if let Err(e) = put() {
            forget(root, &record)?;
            return Err(e);
        }
        files::sync_dir(target.parent().unwrap_or(root));
        Ok(())
    }

    /// Compares an item with what was made before.
    fn compare(
        &self,
        wanted: &Wanted,
        id: u64,
        old: &Manifest,
    ) -> Result<State> {
        let root = &self.library.root;
        let path = folders::settle(root, Path::new(""), &wanted.item.path)?;
        if path != old.item.path {
            return Ok(State::Refused(format!(
                "would move from {} to {}, and that isn't built yet",
                old.item.path.display(),
                path.display()
            )));
        }
        let revision = Revision::new(self, wanted, id, old)?;
        Ok(match revision.is_done(wanted) {
            true => {
                let record = revision.record(self, wanted)?;
                State::Same(record.map(|manifest| (id, manifest)))
            }
            false => State::Changed(revision),
        })
    }

    /// The first thing in a file here that isn't as in the item.
    fn differs(
        &self,
        item: &Item,
        file: &File,
        hash: &ContentHash,
        path: &Path,
    ) -> Result<Option<String>> {
        let kind = self.library.kind;
        let data = kind.read_synced(path)?;
        difference(kind, item, file, hash, path, data)
    }

    /// What the manifest says about how a file is made.
    fn made(&self, file: &Original) -> &str {
        match &self.library.convert {
            Some(format) if file.converts => format,
            _ => COPY,
        }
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

fn sync_file(path: &Path) -> Result<()> {
    fs::File::open(path)
        .and_then(|file| file.sync_all())
        .map_err(|e| Error::io(path, e))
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
        source: &Library,
        cache: &Cache,
        from: &Path,
        writing: bool,
    ) -> Result<Self> {
        utf8(from)?;
        let _reading = Guard::share(&source.root.join(from))?;
        let plan = plan_now(source, cache, from)?;
        let mut item = plan.desired;
        let mut added = Vec::new();
        if !library.sync.is_empty() {
            let paths = plan.files.iter().map(|found| found.path.clone());
            let origin = Origin {
                dir: &source.root.join(from),
                files: &paths.collect::<Vec<_>>(),
                others: &plan.others,
                new: &plan.new,
                settings: &plan.settings,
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
        let mut files = Vec::new();
        for (found, file) in plan.files.into_iter().zip(&mut item.files) {
            let ext = target.and_then(|target| target.extension(&found.path));
            let original = Original {
                path: found.path,
                stat: found.stat,
                hash: found.hash,
                converts: ext.is_some(),
            };
            if let (Some(target), Some(ext)) = (target, ext) {
                target
                    .check_source(&original.path)
                    .map_err(|e| e.within(&original.name(from)))?;
                // It gets its new name with this extension.
                let name = Path::new(&file.name).with_extension(ext);
                file.name = name.to_string_lossy().into_owned();
            }
            files.push(original);
        }
        library.names.apply(&mut item, &plan.names).map_err(|e| {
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
        let mut names = plan.names;
        names.files.retain(|_, fields| !fields.is_empty());
        Ok(Wanted {
            from: from.to_owned(),
            item,
            names,
            files,
            added,
            added_sizes,
            old: None,
        })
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
            && self.hashes().eq(other.hashes())
    }

    fn hashes(&self) -> impl Iterator<Item = &ContentHash> {
        self.files.iter().map(|file| &file.hash)
    }

    fn content(&self) -> Vec<String> {
        sorted(self.hashes())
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

/// Checks that nothing is at `path` in a synced library, and that the folders
/// above it are its own.
fn check_place(root: &Path, path: &Path) -> Result<()> {
    check_above(root, path)?;
    match exists(&root.join(path))? {
        true => Err(in_the_way(path)),
        false => Ok(()),
    }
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

/// Finds the items in the source, and the other libraries in it, which are left
/// out. Stops if a folder is in both libraries, as one that is mounted twice can
/// be.
fn walk(library: &Library, source: &Library) -> Result<(Walked, Vec<PathBuf>)> {
    let mut folders = HashMap::from([(id(&source.root)?, source.root.clone())]);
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
    check_below(&library.root, &folders)?;
    Ok((walked, skipped))
}

/// Checks that no folder below `dir` is one of the source's. Folders that can't
/// be read are left out, since nothing can be written to them either.
fn check_below(dir: &Path, source: &HashMap<Id, PathBuf>) -> Result<()> {
    let entries = match fs::read_dir(dir) {
        Err(e) if e.kind() == ErrorKind::PermissionDenied => return Ok(()),
        entries => entries.map_err(|e| Error::io(dir, e))?,
    };
    for entry in entries {
        let entry = entry.map_err(|e| Error::io(dir, e))?;
        let path = entry.path();
        let kind = entry.file_type().map_err(|e| Error::io(&path, e))?;
        if !kind.is_dir() || entry.file_name() == DIR {
            continue;
        }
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

/// Whether the item of a manifest is still in staging.
fn unfinished(root: &Path, id: u64) -> Result<bool> {
    exists(&built(&files::staging(root).join(id.to_string())))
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
