//! Works out what an item is now, what it should be, and the difference.

use std::collections::BTreeMap;
use std::fs;
use std::path::Path;

use unicode_normalization::UnicodeNormalization;

use super::config::{DIR, Lock, Overrides};
use super::diff::{Change, diff};
use super::{Error, Fields, File, Item, Library, Result};

/// The changes that would make an item match its lockfile and overrides.
/// `item` is relative to the library root.
pub fn compare(library: &Library, item: &Path) -> Result<Vec<Change>> {
    let schema = library.kind.schema();
    let lock = Lock::load(&library.root, item, schema)?;
    let overrides = Overrides::load(&library.root, &lock, schema)?;
    let current = read(library, &lock)?;
    let desired = desired(library, lock.item, &overrides)
        .map_err(|e| Error::invalid(item, e))?;
    Ok(diff(schema, &current, &desired))
}

/// Reads the files the lockfile names.
fn read(library: &Library, lock: &Lock) -> Result<Item> {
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
    if !missing.is_empty() {
        return Err(Error::Mismatch {
            item: item.path.clone(),
            missing,
            unmanaged: found.into_keys().collect(),
        });
    }

    let mut files = Vec::new();
    for (file, path) in managed {
        let data = library.kind.read(&path)?;
        let expected = &lock.hashes[&file.key];
        if let Some(hash) = data.hash.filter(|hash| hash != expected) {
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
    }
    Ok(Item {
        path: item.path.clone(),
        fields: Fields::new(),
        files,
    })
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
