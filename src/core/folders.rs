//! Moves item folders within a library.

use std::fs;
use std::path::{Path, PathBuf};

use unicode_normalization::UnicodeNormalization;

use super::files::{
    self, crash_point, is_junk, remove_empty, rename_new, same, sync_dir,
};
use super::{Error, Result};

/// The path an item will really get. On a filesystem that ignores letter
/// case, a parent folder shared with other items keeps the spelling it has,
/// so that items which disagree don't rename it back and forth.
pub fn settle(root: &Path, item: &Path, target: &Path) -> Result<PathBuf> {
    settle_unless(root, target, |old, _| {
        let mut others = entries(&root.join(old))?;
        others.retain(|name| !is_junk(name));
        Ok(item.starts_with(old) && others.len() <= 1)
    })
}

/// The same, but `changes` says whether a parent folder that is there gets
/// the new spelling. It is called with both, relative to the root.
pub fn settle_unless(
    root: &Path,
    target: &Path,
    changes: impl Fn(&Path, &Path) -> Result<bool>,
) -> Result<PathBuf> {
    let mut out = PathBuf::new();
    for name in parents(target) {
        let new = out.join(name);
        out = match other_spelling(&root.join(&out), name)? {
            Some(old) if !changes(&out.join(&old), &new)? => out.join(old),
            _ => new,
        };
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

/// Removes the folders that held an item before it moved, if they are empty
/// apart from junk.
pub fn remove_empty_parents(root: &Path, from: &Path) {
    let above = from.ancestors().skip(1);
    for dir in above.take_while(|dir| !dir.as_os_str().is_empty()) {
        if remove_empty(&root.join(dir)).is_err() {
            break;
        }
    }
}

/// Makes the folders above `item` that aren't there. Returns the ones it made,
/// so that `remove_made` can undo it.
pub fn create_parents(root: &Path, item: &Path) -> Result<Vec<PathBuf>> {
    let mut made = Vec::new();
    let mut dir = root.to_owned();
    for name in item.parent().unwrap_or(Path::new("")) {
        dir.push(name);
        match fs::create_dir(&dir) {
            Ok(()) => made.push(dir.clone()),
            Err(_) if dir.is_dir() => {}
            Err(e) => {
                remove_made(&made);
                return Err(Error::io(&dir, e));
            }
        }
    }
    Ok(made)
}

/// Removes folders from `create_parents`, unless something is in them by now.
pub fn remove_made(made: &[PathBuf]) {
    for dir in made.iter().rev() {
        let _ = remove_empty(dir);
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
    let entries = files::entries(dir).map_err(|e| Error::io(dir, e))?;
    let names = entries
        .iter()
        .map(|e| e.name.to_string_lossy().into_owned());
    Ok(names.collect())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_folders_that_were_made_are_removed() {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path();
        fs::create_dir_all(root.join("mine/empty")).unwrap();
        let item = Path::new("mine/empty/a/b/item");
        let made = create_parents(root, item).unwrap();
        let empty = root.join("mine/empty");
        assert_eq!(made, [empty.join("a"), empty.join("a/b")]);
        remove_made(&made);
        assert!(empty.is_dir());
        assert!(!empty.join("a").exists());

        // Nothing is left of what was made before an error.
        let long = "x".repeat(300);
        let item = format!("mine/empty/a/{long}/item");
        assert!(create_parents(root, Path::new(&item)).is_err());
        assert_eq!(entries(&empty).unwrap(), [""; 0]);

        // Someone else can use them in the meantime.
        let made = create_parents(root, Path::new("a/b/item")).unwrap();
        fs::write(root.join("a/theirs"), "").unwrap();
        remove_made(&made);
        assert_eq!(entries(&root.join("a")).unwrap(), ["theirs"]);
    }
}
