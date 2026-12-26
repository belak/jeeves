//! Fills a synced library from the one it is a copy of.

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
use super::files::{self, Stat, crash_point, exists, publish, rename_new};
use super::folders;
use super::import::copy;
use super::manifest::{self, Added, COPY, Made, Manifest};
use super::names::fold;
use super::plan::plan_now;
use super::{
    Cache, ContentHash, Data, Error, File, Item, Library, NewFile, Origin,
    Result, Role, Schema, Target, Value, in_parallel, in_steps,
};

/// What a synced library needs, and the hold on it that keeps others away.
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
    /// Items whose copies would have to change, and why.
    pub outdated: Vec<(PathBuf, &'static str)>,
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
    /// How many bytes those have.
    added_size: u64,
}

struct Original {
    path: PathBuf,
    stat: Stat,
    hash: ContentHash,
    /// Whether it is converted, and not only copied.
    converts: bool,
}

/// An item to make, for the review.
pub struct NewCopy<'a> {
    /// Its folder in the synced library.
    pub path: &'a Path,
    /// How many files are copied.
    pub copied: usize,
    /// How many files are converted.
    pub converted: usize,
    /// The names of files that are put beside them.
    pub added: Vec<&'a str>,
    /// How many bytes all of these have in the source.
    pub size: u64,
}

/// What an item of the source is to the synced library.
enum State {
    New,
    Same,
    Outdated(&'static str),
}

/// What identifies a folder, whatever path leads to it.
type Id = (u64, u64);

impl<'a> Sync<'a> {
    /// Works out what to copy from the library that this one is synced from, or
    /// from the one at `from`. Also cleans up after an interrupted run, unless
    /// `dry_run` is set.
    pub fn plan(
        library: &'a Library,
        from: Option<&Path>,
        find_kind: FindKind,
        dry_run: bool,
    ) -> Result<Self> {
        let Some(sync_from) = &library.sync_from else {
            return Err(Error::invalid(
                &library.root,
                "not a synced library, since its library.toml has no \
                 sync_from",
            ));
        };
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
        let guard = Guard::take(&library.root)?;
        let from = from.unwrap_or(sync_from);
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

        if !dry_run {
            recover(&library.root)?;
        }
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
            if known.insert(from, manifest).is_some() {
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
            .map(|(_, manifest)| manifest)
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
            outdated: Vec::new(),
            gone: gone.iter().map(|m| m.item.path.clone()).collect(),
            skipped,
            unreadable: Vec::new(),
            errors: Vec::new(),
            _guard: guard,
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
                    Some(manifest) => sync.compare(&wanted, manifest)?,
                    None if moved.contains(&wanted.content()) => {
                        State::Outdated("moved in the library it is from")
                    }
                    None => State::New,
                };
                Ok((wanted, state))
            };
            Ok(state())
        })?;

        sync.place(states, &known);
        sync.unreadable = walked.unreadable;
        // Asked once, and not for every file.
        let mut files = sync.wanted.iter().flat_map(|wanted| &wanted.files);
        if let Some(target) = target
            && files.any(|file| file.converts)
        {
            sync.encoder = Some(target.encoder()?);
        }
        Ok(sync)
    }

    /// Sorts out which items can have the places they need.
    fn place(
        &mut self,
        states: Vec<Result<(Wanted, State)>>,
        known: &BTreeMap<PathBuf, Manifest>,
    ) {
        let place = |path: &Path| fold(&path.to_string_lossy());
        let mut claims: HashMap<String, Vec<PathBuf>> = HashMap::new();
        for (wanted, _) in states.iter().flatten() {
            let claim = claims.entry(place(&wanted.item.path)).or_default();
            claim.push(wanted.from.clone());
        }
        let taken: HashMap<_, _> = known
            .values()
            .map(|manifest| (place(&manifest.item.path), manifest))
            .collect();
        for state in states {
            let (wanted, state) = match state {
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
                State::Same => {}
                State::Outdated(why) => {
                    self.outdated.push((wanted.from, why));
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
    }

    /// The `[sync]` settings that are set, as they are written.
    pub fn settings(&self) -> Vec<String> {
        let settings = self.library.sync.iter();
        settings
            .map(|(name, v)| format!("{name} = {}", toml_value(v)))
            .collect()
    }

    pub fn copies(&self) -> impl Iterator<Item = NewCopy<'_>> {
        self.wanted.iter().map(|wanted| {
            let converted = wanted.files.iter().filter(|file| file.converts);
            let converted = converted.count();
            NewCopy {
                path: &wanted.item.path,
                copied: wanted.files.len() - converted,
                converted,
                added: wanted.added.iter().map(|f| &f.name[..]).collect(),
                size: wanted
                    .files
                    .iter()
                    .map(|file| file.stat.size)
                    .sum::<u64>()
                    + wanted.added_size,
            }
        })
    }

    /// Makes the items. Returns how many worked, and what went wrong with the
    /// others.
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
        let files = self.wanted.iter().map(|wanted| wanted.files.len()).sum();
        let jobs = (0..self.wanted.len()).map(Job::Item).collect();
        in_steps(&what, files, jobs, |job, done| match job {
            Job::Item(i) => match self.begin(i, &staging) {
                Ok(begun) => {
                    let begun = Arc::new(begun);
                    let files = 0..begun.wanted.files.len();
                    files.map(|n| Job::File(begun.clone(), n)).collect()
                }
                Err(e) => {
                    finish(i, Err(e));
                    done(self.wanted[i].files.len());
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
                            self.put(&begun, made.collect(), &placing)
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

    fn id(&self, i: usize) -> u64 {
        self.next + i as u64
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
        let built = built(&work);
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
        let mut added = Vec::new();
        for new in &mut wanted.added {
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
            made: wanted.files.iter().map(|_| None).collect(),
            left: wanted.files.len(),
            error: None,
        };
        Ok(Begun {
            i,
            work,
            wanted,
            added,
            parts: Mutex::new(parts),
        })
    }

    /// Copies or converts one file, and makes the result hold what it should.
    fn make(&self, begun: &Begun, n: usize, converted: &Path) -> Result<Made> {
        let (library, wanted) = (self.library, &begun.wanted);
        let (item, from) = (&wanted.item, &wanted.from);
        let (file, original) = (&item.files[n], &wanted.files[n]);
        let to = built(&begun.work).join(&file.name);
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
                return Err(Error::invalid(
                    &original.path,
                    format!(
                        "not synced, because {name} didn't read back as written"
                    ),
                ));
            }
            fs::File::open(&to)
                .and_then(|file| file.sync_all())
                .map_err(|e| Error::io(&to, e))?;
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

    /// Moves a finished item to its place.
    fn put(
        &self,
        begun: &Begun,
        made: Vec<Made>,
        placing: &Mutex<()>,
    ) -> Result<()> {
        let (library, wanted) = (self.library, &begun.wanted);
        let built = built(&begun.work);
        files::sync_dir(&built);

        // One at a time, since items can share the folders above them.
        let _placing = lock(placing);
        let root = &library.root;
        let mut item = wanted.item.clone();
        item.path = folders::settle(root, Path::new(""), &item.path)?;
        check_place(root, &item.path)?;
        let target = root.join(&item.path);
        let manifest = Manifest {
            source: utf8(&wanted.from)?.to_owned(),
            item,
            names: wanted.names.clone(),
            files: made,
            added: begun.added.clone(),
        };
        let staged = begun.work.join("manifest.toml");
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
            rename_new(&built, &target)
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
    fn compare(&self, wanted: &Wanted, old: &Manifest) -> Result<State> {
        let root = &self.library.root;
        let mut item = wanted.item.clone();
        item.path = folders::settle(root, Path::new(""), &item.path)?;
        let same = |(file, made): (&Original, &Made)| {
            file.hash == made.source && self.made(file) == made.made
        };
        if item != old.item
            || wanted.names != old.names
            || !wanted.files.iter().zip(&old.files).all(same)
            || !wanted
                .added
                .iter()
                .map(|new| (&new.name, &new.data.hash))
                .eq(old.added.iter().map(|added| (&added.name, &added.hash)))
        {
            return Ok(State::Outdated("changed in the source or settings"));
        }
        for (file, made) in old.item.files.iter().zip(&old.files) {
            let path = root.join(&old.item.path).join(&file.name);
            if !exists(&path)? {
                return Ok(State::Outdated("a copy is missing"));
            }
            // Only reading it can tell whether a touched file was edited.
            if !made.matches(&Stat::of(&path)?)
                && self.differs(&old.item, file, &made.hash, &path)?.is_some()
            {
                return Ok(State::Outdated("a copy was edited"));
            }
        }
        for added in &old.added {
            let path = root.join(&old.item.path).join(&added.name);
            if !exists(&path)? {
                return Ok(State::Outdated("a copy is missing"));
            }
            if !added.matches(&Stat::of(&path)?) {
                let bytes = fs::read(&path).map_err(|e| Error::io(&path, e))?;
                if Data::hash(&bytes) != added.hash {
                    return Ok(State::Outdated("a copy was edited"));
                }
            }
        }
        Ok(State::Same)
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
        let sizes = added.iter().flat_map(|new| &new.data.bytes);
        let sizes = sizes.map(|bytes| bytes.len());
        let added_size = sizes.sum::<usize>() as u64;
        let mut names = plan.names;
        names.files.retain(|_, fields| !fields.is_empty());
        Ok(Wanted {
            from: from.to_owned(),
            item,
            names,
            files,
            added,
            added_size,
        })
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
            && self.content() == other.content()
    }

    fn content(&self) -> Vec<String> {
        sorted(self.files.iter().map(|file| &file.hash))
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
    if exists(&root.join(path))? {
        return Err(Error::invalid(
            path,
            "is in the way, since it isn't from Jeeves, so move or delete it",
        ));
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
