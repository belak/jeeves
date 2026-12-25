//! Moves item folders within a library.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use unicode_normalization::UnicodeNormalization;

use super::files::{crash_point, rename_new, same, sync_dir};
use super::{Error, Result};

/// The path an item will really get. On a filesystem that ignores letter
/// case, a parent folder shared with other items keeps the spelling it has,
/// so that items which disagree don't rename it back and forth.
pub fn settle(root: &Path, item: &Path, target: &Path) -> Result<PathBuf> {
    let mut out = PathBuf::new();
    for name in parents(target) {
        let dir = root.join(&out);
        match other_spelling(&dir, name)? {
            Some(old)
                if !item.starts_with(out.join(&old))
                    || entries(&dir.join(&old))?.len() > 1 =>
            {
                out.push(old);
            }
            _ => out.push(name),
        }
    }
    out.extend(target.file_name());
    Ok(out)
}

/// Moves an item from one settled path to another, both relative to the root.
pub fn move_item(root: &Path, from: &Path, to: &Path) -> Result<()> {
    let mut from = from.to_owned();
    let mut parent = PathBuf::new();
    for name in parents(to) {
        let dir = root.join(&parent);
        if let Some(old) = other_spelling(&dir, name)? {
            let (old, new) = (parent.join(old), parent.join(name));
            let path = root.join(&old);
            fs::rename(&path, root.join(&new))
                .map_err(|e| Error::io(&path, e))?;
            crash_point();
            if let Ok(rest) = from.strip_prefix(&old) {
                from = new.join(rest);
            }
        }
        parent.push(name);
    }
    if from == to {
        return Ok(());
    }

    let dir = root.join(&parent);
    fs::create_dir_all(&dir).map_err(|e| Error::io(&dir, e))?;
    let (old, new) = (root.join(&from), root.join(to));
    if same(&old, &new) {
        fs::rename(&old, &new).map_err(|e| Error::io(&old, e))?;
        crash_point();
    } else {
        rename_new(&old, &new)?;
    }
    sync_dir(&dir);

    Ok(())
}

/// Removes the folders that held an item before it moved, if they are empty.
pub fn remove_empty_parents(root: &Path, from: &Path) {
    let above = from.ancestors().skip(1);
    for dir in above.take_while(|dir| !dir.as_os_str().is_empty()) {
        if fs::remove_dir(root.join(dir)).is_err() {
            break;
        }
    }
}

fn parents(path: &Path) -> impl Iterator<Item = &str> {
    let parent = path.parent().unwrap_or(Path::new(""));
    parent.iter().filter_map(|name| name.to_str())
}

/// The name an existing folder has when it isn't spelled `name`, but the
/// filesystem finds it under that name too.
fn other_spelling(dir: &Path, name: &str) -> Result<Option<String>> {
    let path = dir.join(name);
    if !path.is_dir() {
        return Ok(None);
    }
    let names = entries(dir)?;
    if names.iter().any(|n| n.nfc().eq(name.nfc())) {
        return Ok(None);
    }
    Ok(names.into_iter().find(|n| same(&dir.join(n), &path)))
}

fn entries(dir: &Path) -> Result<Vec<String>> {
    let read = || -> io::Result<_> {
        fs::read_dir(dir)?
            .map(|e| Ok(e?.file_name().to_string_lossy().into_owned()))
            .collect()
    };
    read().map_err(|e| Error::io(dir, e))
}
