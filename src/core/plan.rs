//! Works out what an item is now, what it should be, and the difference.

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

use unicode_normalization::UnicodeNormalization;

use super::cache::Cache;
use super::config::{
    DIR, Lock, NO_METADATA, NameOverrides, Overrides, Texts, lock_path,
};
use super::diff::{Change, diff};
use super::files::{Stat, exists, same};
use super::names::fold;
use super::pending::Pending;
use super::spool::Spooled;
use super::{
    Additions, ContentHash, Error, Fields, File, FileHash, Folder, Item,
    Library, NewFile, Offer, OnDisk, Preview, Previews, Result, Settings,
    Source, Unused, Value, folders,
};

/// The changes that would make an item match its lockfile and overrides.
pub struct Plan {
    /// The item's folder, relative to the library root.
    pub item: PathBuf,
    pub changes: Vec<Change>,
    /// Media in the folder that isn't in the lockfile.
    pub unmanaged: Vec<String>,
    pub warnings: Vec<String>,
    /// What could have been used instead of what the changes add.
    pub unused: Vec<Unused>,
    /// The new images, if they are to be drawn.
    pub previews: Vec<Preview>,
    /// What the item's lockfile and overrides are, and what they become.
    pub(super) before: Texts,
    pub(super) after: Texts,
    pub(super) desired: Item,
    /// What the item's overrides have for name templates.
    pub(super) names: NameOverrides,
    pub(super) new: Vec<NewFile>,
    /// What the metadata source offered, so that it isn't downloaded again
    /// after approval. `None` if getting it failed.
    pub(super) offers: Option<Vec<Spooled>>,
    /// The files on disk, in the order of the item's.
    pub(super) files: Vec<Found>,
    /// The names of everything else in the folder.
    pub(super) others: Vec<String>,
    /// The `[normalize]` settings in effect.
    pub(super) settings: Settings,
}

/// A managed file as it was when read.
pub(super) struct Found {
    pub path: PathBuf,
    pub stat: Stat,
    pub hash: ContentHash,
    /// Whether calculating the hash is worth avoiding.
    pub slow: bool,
    /// Whether the hash only depends on the content.
    pub stable: bool,
    pub length: Option<Duration>,
}

pub fn plan(library: &Library, cache: &Cache, item: &Path) -> Result<Plan> {
    let mut plan = plan_now(library, cache, item)?;
    plan.forget_content();
    Ok(plan)
}

/// Like `plan`, for a review that draws the new images.
pub fn plan_shown(
    library: &Library,
    cache: &Cache,
    item: &Path,
    previews: &mut Previews,
) -> Result<Plan> {
    let mut plan = plan_now(library, cache, item)?;
    plan.preview(library, previews);
    plan.forget_content();
    Ok(plan)
}

/// Like `plan`, but with the content that would be written.
pub(super) fn plan_now(
    library: &Library,
    cache: &Cache,
    item: &Path,
) -> Result<Plan> {
    let before = load(library, item)?;
    let after = before.clone();
    plan_with(library, cache, item, before, after, Some(&[]))
}

impl Plan {
    /// Makes small copies of the new images, which needs their content.
    pub(super) fn preview(
        &mut self,
        library: &Library,
        previews: &mut Previews,
    ) {
        self.previews = previews.of(library.kind, &self.changes, &self.new);
    }

    /// Lets go of what would be written, since `apply` works it out again. A
    /// run on a whole library holds all of its plans at once.
    pub(super) fn forget_content(&mut self) {
        let forget = |value: &mut Value| {
            if let Value::Data(data) = value {
                data.bytes = None;
            }
        };
        for change in &mut self.changes {
            match change {
                Change::Set { after, .. } => after.iter_mut().for_each(forget),
                Change::File { after, .. } => {
                    after.iter_mut().for_each(|data| data.bytes = None);
                }
                Change::Drop { .. } | Change::Rename { .. } => {}
            }
        }
        self.desired.fields.values_mut().for_each(forget);
        for file in &mut self.desired.files {
            file.fields.values_mut().for_each(forget);
        }
        self.new.clear();
    }
}

/// Reads an item's lockfile and overrides, unless its files are half renamed.
pub(super) fn load(library: &Library, item: &Path) -> Result<Texts> {
    let dir = library.root.join(item);
    if Pending::exists(&dir)? {
        return Err(Error::Interrupted(item.to_owned()));
    }
    Texts::load(&dir)
}

/// Plans for the lockfile and overrides in `before` to become `after`.
pub(super) fn plan_with(
    library: &Library,
    cache: &Cache,
    item: &Path,
    before: Texts,
    after: Texts,
    offers: Option<&[Offer]>,
) -> Result<Plan> {
    let schema = library.kind.schema();
    let root = &library.root;
    let lock = Lock::parse(root, item, &after.lock, schema)?;
    let overrides =
        Overrides::parse(root, &lock, after.overrides.as_deref(), schema)?;
    let (current, files, unmanaged) = read(library, cache, &lock)?;

    let mut desired =
        desired(library, lock.item, &overrides).map_err(|e| e.within(item))?;
    desired.path = folders::settle(&library.root, item, &desired.path)?;
    check_free(library, item, &desired, &unmanaged)
        .map_err(|e| e.within(item))?;
    let on_disk = files.iter().map(|file| OnDisk {
        path: &file.path,
        hash: file.stable.then_some(&file.hash),
        stat: file.stat,
    });
    let on_disk: Vec<_> = on_disk.collect();
    let folder = Folder {
        dir: &root.join(item),
        item: &current,
        files: &on_disk,
        others: &unmanaged,
        offers,
        cover: None,
        importing: false,
        cache,
    };
    let (changes, additions) =
        compare(library, &overrides, &folder, &mut desired)
            .map_err(|e| e.within(item))?;

    Ok(Plan {
        item: item.to_owned(),
        changes,
        warnings: additions.warnings,
        unused: additions.unused,
        previews: Vec::new(),
        new: additions.files,
        offers: Some(Vec::new()),
        unmanaged: unmanaged
            .iter()
            .filter(|name| library.kind.is_media(name))
            .cloned()
            .collect(),
        others: unmanaged,
        settings: settings(library, &overrides),
        before,
        after,
        desired,
        names: overrides.names,
        files,
    })
}

/// Reads the files the lockfile names. Also returns the names of the others.
pub(super) fn read(
    library: &Library,
    cache: &Cache,
    lock: &Lock,
) -> Result<(Item, Vec<Found>, Vec<String>)> {
    let item = &lock.item;
    let dir = library.root.join(&item.path);

    let mut found = list(&dir)?;
    let mut managed = Vec::new();
    let mut missing = Vec::new();
    for file in &item.files {
        let name: String = file.name.nfc().collect();
        match found.remove(&name) {
            Some(path) => managed.push((file, path)),
            None => missing.push((file.key.clone(), file.name.clone())),
        }
    }
    let unmanaged: Vec<_> = found.into_keys().collect();
    if !missing.is_empty() {
        return Err(Error::Mismatch {
            item: item.path.clone(),
            missing,
            unmanaged,
        });
    }

    let mut files = Vec::new();
    let mut on_disk = Vec::new();
    let mut hashed = Vec::new();
    for (file, path) in managed {
        // Taken first, so that a change while reading isn't missed.
        let stat = Stat::of(&path)?;
        let data = library.kind.read(&path)?;
        let expected = &lock.hashes[&file.key];
        let slow = matches!(data.hash, FileHash::Slow);
        let stable = !matches!(data.hash, FileHash::Unstable);
        let hash = match data.hash {
            FileHash::Quick(hash) => Some(hash),
            FileHash::Slow => {
                let hash = match cache.get(&dir, &file.name, &stat) {
                    Some(hash) => hash,
                    None => library.kind.hash(&path)?.hash,
                };
                hashed.push((file.name.clone(), stat, hash.clone()));
                Some(hash)
            }
            FileHash::Unstable => None,
        };
        if let Some(hash) = hash.filter(|hash| hash != expected) {
            return Err(Error::WrongContent {
                path: item.path.join(&file.name),
                key: file.key.clone(),
                expected: expected.to_string(),
                found: hash.to_string(),
            });
        }
        files.push(File {
            key: file.key.clone(),
            name: file.name.clone(),
            fields: data.fields,
            extra: data.extra,
        });
        on_disk.push(Found {
            path,
            stat,
            hash: expected.clone(),
            slow,
            stable,
            length: data.length,
        });
    }
    if !hashed.is_empty() {
        cache.put(&dir, &hashed);
    }

    let path = item.path.to_string_lossy().nfc().collect::<String>();
    let item = Item {
        path: path.into(),
        fields: Fields::new(),
        files,
    };
    Ok((item, on_disk, unmanaged))
}

/// The content of all media in an item's folder, whether the lockfile names it or
/// not. `None` if a file that it names isn't there, or if a hash can't tell.
pub(super) fn hashes(
    library: &Library,
    cache: &Cache,
    lock: &Lock,
) -> Result<Option<Vec<ContentHash>>> {
    let dir = library.root.join(&lock.item.path);
    let mut found = list(&dir)?;
    let managed = lock.item.files.iter();
    let managed = managed.map(|file| file.name.nfc().collect());
    let managed: Vec<String> = managed.collect();
    if !managed.iter().all(|name| found.contains_key(name)) {
        return Ok(None);
    }
    found.retain(|name, _| {
        library.kind.is_media(name) || managed.contains(name)
    });
    let mut hashes = Vec::new();
    for (name, path) in found {
        let stat = Stat::of(&path)?;
        match hash(library, cache, &dir, (&name, &path), &stat)? {
            Some(hash) => hashes.push(hash),
            None => return Ok(None),
        }
    }
    Ok(Some(hashes))
}

/// The hash of a file in `dir`, or `None` if it can't tell.
fn hash(
    library: &Library,
    cache: &Cache,
    dir: &Path,
    (name, path): (&str, &Path),
    stat: &Stat,
) -> Result<Option<ContentHash>> {
    Ok(match library.kind.read(path)?.hash {
        FileHash::Quick(hash) => Some(hash),
        FileHash::Slow => match cache.get(dir, name, stat) {
            Some(hash) => Some(hash),
            None => Some(library.kind.hash(path)?.hash),
        },
        FileHash::Unstable => None,
    })
}

/// The content of the media in a folder that isn't an item. Files that aren't
/// what their names say are left out, but not being able to read one is an error.
pub(super) fn stray_hashes(
    library: &Library,
    cache: &Cache,
    folder: &Path,
) -> Result<Vec<ContentHash>> {
    let dir = library.root.join(folder);
    let mut hashes = Vec::new();
    for (name, path) in list(&dir)? {
        let is_file = fs::symlink_metadata(&path)
            .map_err(|e| Error::io(&path, e))?
            .is_file();
        let hidden = name.starts_with('.');
        if hidden || !is_file || !library.kind.is_media(&name) {
            continue;
        }
        // Reading a damaged one can fail in many ways, and this only if the
        // user can't read it.
        fs::File::open(&path).map_err(|e| Error::io(&path, e))?;
        let stat = Stat::of(&path)?;
        match hash(library, cache, &dir, (&name, &path), &stat) {
            Ok(Some(hash)) => hashes.push((name, stat, hash)),
            Ok(None) => {}
            // The system says so, as with a failing disk.
            Err(Error::Io { path, source })
                if source.raw_os_error().is_some() =>
            {
                return Err(Error::Io { path, source });
            }
            Err(_) => {}
        }
    }
    cache.put(&dir, &hashes);
    Ok(hashes.into_iter().map(|(_, _, hash)| hash).collect())
}

/// What is in an item's folder, by name. The names are in NFC, since some
/// filesystems return them in NFD.
fn list(dir: &Path) -> Result<BTreeMap<String, PathBuf>> {
    let mut found = BTreeMap::new();
    for entry in fs::read_dir(dir).map_err(|e| Error::io(dir, e))? {
        let path = entry.map_err(|e| Error::io(dir, e))?.path();
        let name = path.file_name().unwrap_or_default().to_string_lossy();
        if name != DIR {
            found.insert(name.nfc().collect::<String>(), path);
        }
    }
    Ok(found)
}

/// The names of everything in an item's folder that isn't in its lockfile.
pub(super) fn others(library: &Library, lock: &Lock) -> Result<Vec<String>> {
    let mut found = list(&library.root.join(&lock.item.path))?;
    for file in &lock.item.files {
        found.remove(&file.name.nfc().collect::<String>());
    }
    Ok(found.into_keys().collect())
}

/// Whether the kind can use files that the metadata source has for an entry.
pub(super) fn wants_offers(
    library: &Library,
    id: &str,
    others: &[String],
    importing: bool,
    settings: &Settings,
) -> bool {
    id != NO_METADATA && library.kind.wants_offers(others, importing, settings)
}

/// Asks the metadata source for the files it has for an entry, if the kind can
/// use them. Returns `None` with a warning if that fails.
pub(super) fn ask(
    library: &Library,
    source: &dyn Source,
    id: &str,
    others: &[String],
    importing: bool,
    overrides: &Overrides,
    warnings: &mut Vec<String>,
) -> Option<Vec<Offer>> {
    let settings = settings(library, overrides);
    if !wants_offers(library, id, others, importing, &settings) {
        return Some(Vec::new());
    }
    let offers = source.offers(id);
    offers.map_err(|e| warnings.push(e.to_string())).ok()
}

/// Fills in what depends on the files, and compares them with the result.
pub(super) fn compare(
    library: &Library,
    overrides: &Overrides,
    folder: &Folder,
    desired: &mut Item,
) -> Result<(Vec<Change>, Additions)> {
    let settings = settings(library, overrides);
    let additions = library.kind.complete(folder, &settings, desired)?;
    let mut changes = diff(library.kind.schema(), folder.item, desired);
    let (new, left_out) = (&additions.files, &additions.left_out);
    if !folder.importing && !left_out.is_empty() {
        return Err(Error::Other("only an import can leave files out".into()));
    }
    for file in left_out {
        if !new.iter().any(|f| f.name == file.name) {
            changes.push(Change::File {
                name: file.name.clone(),
                before: Some(file.data.clone()),
                after: None,
            });
        }
    }
    for file in new {
        let name = fold(&file.name);
        let mut names = desired.files.iter().map(|f| &f.name);
        let mut others = folder.others.iter();
        if names.any(|n| fold(n) == name)
            || others.any(|n| {
                fold(n) == name && !left_out.iter().any(|f| f.name == *n)
            })
        {
            let name = &file.name;
            return Err(Error::overridable(format!(
                "the name {name} is taken"
            )));
        }
        let before = left_out.iter().find(|f| f.name == file.name);
        let before = before.map(|f| f.data.clone());
        // An import can keep one as it is.
        if before.as_ref() != Some(&file.data) {
            changes.push(Change::File {
                name: file.name.clone(),
                before,
                after: Some(file.data.clone()),
            });
        }
    }
    Ok((changes, additions))
}

/// The settings in effect for an item.
pub(super) fn settings(library: &Library, overrides: &Overrides) -> Settings {
    let layers = [&library.normalize, &overrides.normalize];
    library.kind.schema().settings(&layers)
}

/// Applies the tidy-up rules in effect for an item.
pub(super) fn normalize(
    library: &Library,
    source: Item,
    overrides: &Overrides,
) -> Result<Item> {
    library
        .kind
        .normalize(source, &settings(library, overrides))
}

/// An item's final field values, from the metadata source's.
pub(super) fn resolve(
    library: &Library,
    source: Item,
    overrides: &Overrides,
) -> Result<Item> {
    let mut item = normalize(library, source, overrides)?;
    override_fields(&mut item, overrides);
    let mut item = library.kind.derive(item);
    // `derive` can raise the source's values, but not the user's.
    override_fields(&mut item, overrides);
    Ok(item)
}

/// What an item should be, from the metadata source's values.
pub(super) fn desired(
    library: &Library,
    source: Item,
    overrides: &Overrides,
) -> Result<Item> {
    let schema = library.kind.schema();
    let mut item = resolve(library, source, overrides)?;

    for def in schema.fields.iter().filter(|def| def.required) {
        for file in &item.files {
            if item.value(file, def.name).is_none() {
                return Err(Error::overridable(format!(
                    "{}: {} is missing",
                    file.key, def.name
                )));
            }
        }
    }
    let named = library.names.apply(&mut item, &overrides.names);
    named.map_err(Error::overridable)?;
    Ok(item)
}

/// Overrides for the item win over the lockfile's values for single files,
/// and overrides for a file win over both.
fn override_fields(item: &mut Item, overrides: &Overrides) {
    for (name, value) in &overrides.item {
        item.fields.insert(name.clone(), value.clone());
        for file in &mut item.files {
            file.fields.remove(name);
        }
    }
    for file in &mut item.files {
        if let Some(fields) = overrides.files.get(&file.key) {
            file.fields.extend(fields.clone());
        }
    }
}

/// Checks that nothing else has the names an item is about to get.
pub(super) fn check_free(
    library: &Library,
    item: &Path,
    desired: &Item,
    unmanaged: &[String],
) -> Result<()> {
    for file in &desired.files {
        let name = fold(&file.name);
        if let Some(other) = unmanaged.iter().find(|n| fold(n) == name) {
            let key = &file.key;
            return Err(Error::overridable(format!(
                "{key} needs a name that is taken: {other}"
            )));
        }
    }

    let root = &library.root;
    let target = &desired.path;
    let taken = |problem: &str| {
        let target = target.display();
        Err(Error::overridable(format!("{problem}: {target}")))
    };
    if exists(&root.join(target))?
        && !same(&root.join(target), &root.join(item))
    {
        return taken("the folder it needs already exists");
    }
    for above in target.ancestors().skip(1) {
        if above == item {
            return taken("its folder can't move inside itself");
        }
        if !above.as_os_str().is_empty()
            && exists(&lock_path(&root.join(above)))?
        {
            return taken("the folder it needs is inside another item");
        }
    }
    Ok(())
}
