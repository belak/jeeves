//! Works out what an item is now, what it should be, and the difference.

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

use unicode_normalization::UnicodeNormalization;

use super::cache::Cache;
use super::config::{DIR, Lock, Overrides, lock_path};
use super::diff::{Change, diff};
use super::files::{Stat, exists, same};
use super::names::fold;
use super::pending::Pending;
use super::{
    ContentHash, Error, Fields, File, FileHash, Item, Library, Result, folders,
};

/// The changes that would make an item match its lockfile and overrides.
pub struct Plan {
    /// The item's folder, relative to the library root.
    pub item: PathBuf,
    pub changes: Vec<Change>,
    /// Media in the folder that isn't in the lockfile.
    pub unmanaged: Vec<String>,
    pub(super) desired: Item,
    /// The files on disk, in the order of the item's.
    pub(super) files: Vec<Found>,
}

/// A managed file as it was when read.
pub(super) struct Found {
    pub path: PathBuf,
    pub stat: Stat,
    pub hash: ContentHash,
    /// Whether calculating the hash is worth avoiding.
    pub slow: bool,
}

pub fn plan(library: &Library, cache: &Cache, item: &Path) -> Result<Plan> {
    let dir = library.root.join(item);
    if Pending::exists(&dir)? {
        return Err(Error::Interrupted(item.to_owned()));
    }
    let schema = library.kind.schema();
    let lock = Lock::load(&library.root, item, schema)?;
    let overrides = Overrides::load(&library.root, &lock, schema)?;
    let (current, files, unmanaged) = read(library, cache, &lock)?;

    let mut desired = desired(library, lock.item, &overrides)
        .map_err(|e| Error::invalid(item, e))?;
    desired.path = folders::settle(&library.root, item, &desired.path)?;
    check_free(library, item, &desired, &unmanaged)?;

    Ok(Plan {
        item: item.to_owned(),
        changes: diff(schema, &current, &desired),
        unmanaged: unmanaged
            .into_iter()
            .filter(|name| library.kind.is_media(name))
            .collect(),
        desired,
        files,
    })
}

/// Reads the files the lockfile names. Also returns the names of the others.
fn read(
    library: &Library,
    cache: &Cache,
    lock: &Lock,
) -> Result<(Item, Vec<Found>, Vec<String>)> {
    let item = &lock.item;
    let dir = library.root.join(&item.path);

    // Names are compared in NFC, since some filesystems return them in NFD.
    let mut found = BTreeMap::new();
    for entry in fs::read_dir(&dir).map_err(|e| Error::io(&dir, e))? {
        let path = entry.map_err(|e| Error::io(&dir, e))?.path();
        let name = path.file_name().unwrap_or_default().to_string_lossy();
        if name != DIR {
            found.insert(name.nfc().collect::<String>(), path);
        }
    }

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
        let hash = match data.hash {
            FileHash::Quick(hash) => Some(hash),
            FileHash::Slow => {
                let hash = match cache.get(&dir, &file.name, &stat) {
                    Some(hash) => hash,
                    None => library.kind.hash(&path)?,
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

/// What an item should be, from the metadata source's values.
fn desired(
    library: &Library,
    source: Item,
    overrides: &Overrides,
) -> Result<Item, String> {
    let kind = library.kind;
    let schema = kind.schema();
    let settings = schema.settings(&[&library.normalize, &overrides.normalize]);

    let mut item = kind
        .normalize(source, &settings)
        .map_err(|e| e.to_string())?;
    override_fields(&mut item, overrides);
    let mut item = kind.derive(item);

    for def in schema.fields.iter().filter(|def| def.required) {
        for file in &item.files {
            if item.value(file, def.name).is_none() {
                return Err(format!("{}: {} is missing", file.key, def.name));
            }
        }
    }
    library.names.apply(&mut item, &overrides.names)?;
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
fn check_free(
    library: &Library,
    item: &Path,
    desired: &Item,
    unmanaged: &[String],
) -> Result<()> {
    for file in &desired.files {
        let name = fold(&file.name);
        if let Some(other) = unmanaged.iter().find(|n| fold(n) == name) {
            return Err(Error::invalid(
                item,
                format!("{} needs a name that is taken: {other}", file.key),
            ));
        }
    }

    let root = &library.root;
    let target = &desired.path;
    let taken = |problem: &str| {
        let target = target.display();
        Err(Error::invalid(item, format!("{problem}: {target}")))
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
