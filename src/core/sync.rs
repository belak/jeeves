//! Fills a synced library from the one it is a copy of.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs;
use std::io::ErrorKind;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};

use super::apply::{Guard, difference, written_fields};
use super::config::{DIR, FindKind, NameOverrides, Walked, library_path};
use super::files::{self, Stat, crash_point, exists, publish, rename_new};
use super::folders;
use super::import::copy;
use super::manifest::{self, COPY, Made, Manifest};
use super::names::fold;
use super::plan::plan_now;
use super::{
    Cache, ContentHash, Error, File, Item, Library, Result, Role, Schema,
    Value, in_parallel,
};

/// What a synced library needs, and the hold on it that keeps others away.
pub struct Sync<'a> {
    library: &'a Library,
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
}

struct Original {
    path: PathBuf,
    stat: Stat,
    hash: ContentHash,
}

/// An item to copy, for the review.
pub struct NewCopy<'a> {
    /// Its folder in the synced library.
    pub path: &'a Path,
    pub files: usize,
    /// How many bytes the source's files have.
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
        if library.convert.is_some() {
            return Err(Error::Other(
                "`convert` isn't built yet, so nothing was synced".into(),
            ));
        }
        if !library.kind.can_write() {
            return Err(Error::Other(
                "this kind of library can't be synced yet".into(),
            ));
        }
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
                let mut wanted =
                    Wanted::read(library, &source, &cache, &items[i])?;
                wanted.forget_content();
                let state = match known.get(&items[i]) {
                    Some(manifest) => wanted.compare(library, manifest)?,
                    None if moved.contains(&wanted.content()) => {
                        State::Outdated("moved in the library it is from")
                    }
                    None => State::New,
                };
                Ok((wanted, state))
            };
            Ok(state())
        })?;

        let mut sync = Sync {
            library,
            source,
            cache,
            wanted: Vec::new(),
            next: ids.last().map_or(1, |last| last + 1),
            outdated: Vec::new(),
            gone: gone.iter().map(|m| m.item.path.clone()).collect(),
            skipped,
            unreadable: walked.unreadable,
            errors: Vec::new(),
            _guard: guard,
        };
        sync.place(states, &known);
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

    pub fn copies(&self) -> impl Iterator<Item = NewCopy<'_>> {
        self.wanted.iter().map(|wanted| NewCopy {
            path: &wanted.item.path,
            files: wanted.files.len(),
            size: wanted.files.iter().map(|file| file.stat.size).sum(),
        })
    }

    /// Copies the items. Returns how many worked, and what went wrong with the
    /// others.
    pub fn run(&self) -> Result<(usize, Vec<Error>)> {
        let root = &self.library.root;
        let staging = files::create_staging(root)?;
        let manifests = manifest::folder(root);
        fs::create_dir_all(&manifests).map_err(|e| Error::io(&manifests, e))?;
        let placing = Mutex::new(());
        let what = format!("copying to {}", root.display());
        let results = in_parallel(&what, self.wanted.len(), |i| {
            let id = self.next + i as u64;
            let work = staging.join(id.to_string());
            let result = self.copy(&self.wanted[i], id, &work, &placing);
            let _ = fs::remove_dir_all(&work);
            Ok(result)
        })?;
        files::clear_staging(root)?;
        let total = results.len();
        let errors: Vec<_> =
            results.into_iter().filter_map(Result::err).collect();
        Ok((total - errors.len(), errors))
    }

    /// Makes all of an item in `work`, and then moves it to its place.
    fn copy(
        &self,
        approved: &Wanted,
        id: u64,
        work: &Path,
        placing: &Mutex<()>,
    ) -> Result<()> {
        let (library, from) = (self.library, &approved.from);
        let built = built(work);
        fs::create_dir_all(&built).map_err(|e| Error::io(&built, e))?;
        let wanted = Wanted::read(library, &self.source, &self.cache, from)?;
        if !wanted.same(approved) {
            return Err(Error::Changed(from.clone()));
        }
        let files = || wanted.item.files.iter().zip(&wanted.files);
        {
            let _reading = Guard::share(&self.source.root.join(from))?;
            for (file, original) in files() {
                copy_file(original, &built.join(&file.name))?;
            }
        }
        // The source isn't needed any more, so `fix` can go on there.
        let made = files()
            .map(|(file, original)| {
                finish_file(library, &wanted.item, file, original, &built)
            })
            .collect::<Result<_>>()?;
        files::sync_dir(&built);

        // One at a time, since items can share the folders above them.
        let _placing = placing.lock().unwrap_or_else(PoisonError::into_inner);
        let root = &library.root;
        let mut item = wanted.item;
        item.path = folders::settle(root, Path::new(""), &item.path)?;
        check_place(root, &item.path)?;
        let target = root.join(&item.path);
        let manifest = Manifest {
            source: utf8(from)?.to_owned(),
            item,
            names: wanted.names,
            files: made,
        };
        let staged = work.join("manifest.toml");
        let text = manifest.to_text(library.kind.schema());
        files::write_synced(&staged, text.as_bytes())?;
        crash_point();
        // It goes first, so that a folder in its place always has one. While
        // the copies are still in staging, it doesn't count.
        let record = manifest::path(root, id);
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
}

impl Wanted {
    /// Works out what an item should be here, from what `fix` would make of
    /// it in the source.
    fn read(
        library: &Library,
        source: &Library,
        cache: &Cache,
        from: &Path,
    ) -> Result<Self> {
        utf8(from)?;
        let _reading = Guard::share(&source.root.join(from))?;
        let plan = plan_now(source, cache, from)?;
        let mut item = plan.desired;
        tidy(&mut item, library.kind.schema());
        library.names.apply(&mut item, &plan.names).map_err(|e| {
            Error::invalid(
                from,
                format!(
                    "can't be named here, unless [names] in its overrides \
                     changes that: {e}"
                ),
            )
        })?;
        let mut names = plan.names;
        names.files.retain(|_, fields| !fields.is_empty());
        let files = plan.files.into_iter().map(|found| Original {
            path: found.path,
            stat: found.stat,
            hash: found.hash,
        });
        Ok(Wanted {
            from: from.to_owned(),
            item,
            names,
            files: files.collect(),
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
    }

    fn same(&self, other: &Self) -> bool {
        self.item == other.item
            && self.names == other.names
            && self.content() == other.content()
    }

    fn content(&self) -> Vec<String> {
        sorted(self.files.iter().map(|file| &file.hash))
    }

    /// Compares the item with what was copied before.
    fn compare(&self, library: &Library, old: &Manifest) -> Result<State> {
        let root = &library.root;
        let mut item = self.item.clone();
        item.path = folders::settle(root, Path::new(""), &item.path)?;
        let hashes = self.files.iter().map(|file| &file.hash);
        if item != old.item
            || self.names != old.names
            || !hashes.eq(old.files.iter().map(|file| &file.source))
            || old.files.iter().any(|file| file.made != COPY)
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
                && difference(library.kind, &old.item, file, &made.hash, &path)?
                    .is_some()
            {
                return Ok(State::Outdated("a copy was edited"));
            }
        }
        Ok(State::Same)
    }
}

/// Copies a file that must not have changed since it was read.
fn copy_file(original: &Original, to: &Path) -> Result<()> {
    let check = || match Stat::of(&original.path)? == original.stat {
        true => Ok(()),
        false => Err(Error::Changed(original.path.clone())),
    };
    check()?;
    copy(&original.path, to)?;
    check()
}

/// Makes a copy in `built` hold the values it should.
fn finish_file(
    library: &Library,
    item: &Item,
    file: &File,
    original: &Original,
    built: &Path,
) -> Result<Made> {
    let (kind, hash) = (library.kind, &original.hash);
    let to = built.join(&file.name);
    if difference(kind, item, file, hash, &to)?.is_some() {
        kind.write(&to, &written_fields(kind, item, file), &file.extra)?;
        crash_point();
        if let Some(name) = difference(kind, item, file, hash, &to)? {
            return Err(Error::invalid(
                &original.path,
                format!(
                    "not copied, because {name} didn't read back as written"
                ),
            ));
        }
        fs::File::open(&to)
            .and_then(|file| file.sync_all())
            .map_err(|e| Error::io(&to, e))?;
    }
    let stat = Stat::of(&to)?;
    Ok(Made {
        source: hash.clone(),
        hash: hash.clone(),
        made: COPY.to_owned(),
        size: stat.size,
        modified: stat.modified,
    })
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
