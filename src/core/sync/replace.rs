//! Puts the new files of an item in the place of its old ones.
//!
//! Everything new is finished in staging, while the item stays as it was. Then
//! that folder moves to `.jeeves/pending`, and only renames are left, which the
//! next run can finish without the source. The new manifest is saved last. An
//! item is removed in the same way, without any new files.

use std::collections::BTreeMap;
use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use toml_edit::{Array, DocumentMut, InlineTable, Value, value};

use super::super::config::{DIR, is_file_name, parse};
use super::super::files::{
    crash_point, exists, publish, rename_new, sync_dir, write_synced,
};
use super::super::pending::{Step, collect, place};
use super::super::{Error, Library, Result, folders};
use super::manifest::{self, Manifest};
use super::revision::{Mark, mark};
use super::{check_above, forget, in_the_way, lock};

/// The parts of an item's folder in staging, and then in `.jeeves/pending`.
pub const NEW: &str = "new";
pub const MANIFEST: &str = "manifest.toml";
const FILES: &str = "files.toml";
const OLD: &str = "old";

/// What happens to the files that an item has.
pub struct Replacement {
    /// Files that give up their name.
    pub moved: Vec<Moved>,
    /// Files that a new one of exactly the same name replaces.
    pub replaced: BTreeMap<String, Mark>,
    /// Whether the item goes away, with its manifest. All of its files are in
    /// `moved` then.
    removes: bool,
    step: Step,
}

pub struct Moved {
    pub from: String,
    /// Its new name, if it stays.
    pub to: Option<String>,
    pub mark: Mark,
}

/// The items whose replacement was interrupted, by the number of the manifest.
pub fn list(root: &Path) -> Result<Vec<u64>> {
    let ids = manifest::numbers(&folder(root), "")?;
    let mut left = Vec::new();
    for id in ids {
        // Without this, only cleaning up is left.
        if exists(&folder(root).join(id.to_string()).join(MANIFEST))? {
            left.push(id);
        }
    }
    Ok(left)
}

/// Finishes the replacements that were interrupted. Returns the folders of
/// those items, and what is wrong with the ones that still can't be finished.
pub fn recover(library: &Library) -> Result<(Vec<PathBuf>, Vec<Error>)> {
    let (mut finished, mut errors) = (Vec::new(), Vec::new());
    let placing = Mutex::new(());
    for id in manifest::numbers(&folder(&library.root), "")? {
        match finish(library, id, &placing) {
            Ok(path) => finished.extend(path),
            Err(e) => errors.push(e),
        }
    }
    Ok((finished, errors))
}

impl Replacement {
    pub fn new(moved: Vec<Moved>, replaced: BTreeMap<String, Mark>) -> Self {
        Replacement {
            moved,
            replaced,
            removes: false,
            step: Step::Collect,
        }
    }

    /// Removes an item with these files.
    pub fn removal(files: Vec<Moved>) -> Self {
        Replacement {
            removes: true,
            ..Self::new(files, BTreeMap::new())
        }
    }

    /// Makes sure that everything in `work` is on the disk, where the finished
    /// files and manifest already are.
    pub fn prepare(&self, work: &Path) -> Result<()> {
        write_synced(&work.join(FILES), self.to_text().as_bytes())?;
        sync_dir(&work.join(NEW));
        sync_dir(work);
        crash_point();
        Ok(())
    }

    fn load(work: &Path) -> Result<Self> {
        let path = work.join(FILES);
        let doc = parse(&path)?;
        let read = || {
            let name = |v: &Value| {
                let name = v.as_str()?;
                is_file_name(name).then(|| name.to_owned())
            };
            let moved = doc.get("moved")?.as_array()?.iter().map(|entry| {
                let entry = entry.as_inline_table()?;
                Some(Moved {
                    from: name(entry.get("from")?)?,
                    to: match entry.get("to") {
                        Some(to) => Some(name(to)?),
                        None => None,
                    },
                    mark: read_mark(entry)?,
                })
            });
            let replaced = doc.get("replaced")?.as_array()?;
            let replaced = replaced.iter().map(|entry| {
                let entry = entry.as_inline_table()?;
                Some((name(entry.get("name")?)?, read_mark(entry)?))
            });
            Some(Replacement {
                moved: moved.collect::<Option<_>>()?,
                replaced: replaced.collect::<Option<_>>()?,
                removes: match doc.get("removes") {
                    Some(removes) => removes.as_bool()?,
                    None => false,
                },
                step: Step::parse(doc.get("step")?.as_str()?)?,
            })
        };
        read().ok_or_else(|| Error::invalid(&path, "not valid"))
    }

    fn to_text(&self) -> String {
        let mut doc = DocumentMut::new();
        doc["step"] = value(self.step.name());
        if self.removes {
            doc["removes"] = value(true);
        }
        let replaced = self.replaced.iter().map(|(name, mark)| {
            let mut entry = InlineTable::new();
            entry.insert("name", name.into());
            put_mark(&mut entry, mark);
            entry
        });
        doc["replaced"] = value(replaced.collect::<Array>());
        let moved = self.moved.iter().map(|file| {
            let mut entry = InlineTable::new();
            entry.insert("from", (&file.from).into());
            if let Some(to) = &file.to {
                entry.insert("to", to.into());
            }
            put_mark(&mut entry, &file.mark);
            entry
        });
        doc["moved"] = value(moved.collect::<Array>());
        doc.to_string()
    }

    /// The old files that aren't what they were when the replacement began.
    /// Those that are already out of the way, or replaced, don't count.
    fn changed(&self, work: &Path, dir: &Path) -> Result<Vec<&str>> {
        let mut left = Vec::new();
        if self.step == Step::Collect {
            for (i, file) in self.moved.iter().enumerate() {
                if !exists(&work.join(OLD).join(i.to_string()))? {
                    left.push((&file.from[..], &file.mark));
                }
            }
        }
        for (name, mark) in &self.replaced {
            if exists(&work.join(NEW).join(name))? {
                left.push((name, mark));
            }
        }
        let mut changed = Vec::new();
        for (name, was) in left {
            let is_same = match mark(&dir.join(name)) {
                Ok(now) => now.is_none_or(|now| is_same(&now, was)),
                // Something else than a file.
                Err(Error::Invalid { .. }) => false,
                Err(e) => return Err(e),
            };
            if !is_same {
                changed.push(name);
            }
        }
        Ok(changed)
    }

    /// Moves the old files out of the way, and all files to their names. `new`
    /// has the names that the item's files get.
    fn swap<'a>(
        mut self,
        work: &Path,
        dir: &Path,
        new: impl Iterator<Item = &'a str>,
    ) -> Result<()> {
        if !self.moved.is_empty() {
            let old = work.join(OLD);
            if self.step == Step::Collect {
                let mut names = Vec::new();
                for Moved { from, .. } in &self.moved {
                    // One that someone deleted since can't stop the others.
                    names.push(exists(&dir.join(from))?.then_some(&from[..]));
                }
                collect(dir, &old, names)?;
                self.step = Step::Place;
                let staged = work.join("text");
                write_synced(&staged, self.to_text().as_bytes())?;
                crash_point();
                publish(&staged, &work.join(FILES))?;
            }
            let names = self.moved.iter().map(|file| file.to.as_deref());
            place(dir, &old, names)?;
        }
        for name in new {
            let (from, to) = (work.join(NEW).join(name), dir.join(name));
            if !exists(&from)? {
                continue;
            }
            if self.replaced.contains_key(name) {
                fs::rename(&from, &to).map_err(|e| Error::io(&to, e))?;
                crash_point();
            } else {
                rename_new(&from, &to)?;
            }
        }
        sync_dir(dir);
        Ok(())
    }
}

/// Moves what `prepare` finished out of staging, and carries it out. Only one
/// item at a time makes folders, which `placing` is for.
pub fn start(
    library: &Library,
    work: &Path,
    id: u64,
    placing: &Mutex<()>,
) -> Result<()> {
    let pending = folder(&library.root);
    fs::create_dir_all(&pending).map_err(|e| Error::io(&pending, e))?;
    rename_new(work, &pending.join(id.to_string()))?;
    sync_dir(&pending);
    finish(library, id, placing)?;
    Ok(())
}

/// The folder of an item whose replacement was interrupted.
pub fn item(library: &Library, id: u64) -> Result<PathBuf> {
    let schema = library.kind.schema();
    let new = folder(&library.root).join(id.to_string()).join(MANIFEST);
    // Removing an item removes the first one before the rest is cleaned up.
    let old = Manifest::load(&manifest::path(&library.root, id), schema)
        .or_else(|_| Manifest::load(&new, schema));
    old.map(|old| old.item.path)
        .map_err(|_| damaged(library, id))
}

/// Carries out a replacement from wherever it stopped. Returns the item's
/// folder, unless only cleaning up was left.
fn finish(
    library: &Library,
    id: u64,
    placing: &Mutex<()>,
) -> Result<Option<PathBuf>> {
    let root = &library.root;
    let work = folder(root).join(id.to_string());
    let record = work.join(MANIFEST);
    let mut item = None;
    if exists(&record)? && !finish_removed(library, id)? {
        let (manifest, files) = load(library, &work).map_err(|e| match e {
            Error::Io { ref source, .. }
                if !matches!(
                    source.kind(),
                    ErrorKind::NotFound
                        | ErrorKind::NotADirectory
                        | ErrorKind::InvalidData
                ) =>
            {
                e
            }
            _ => damaged(library, id),
        })?;
        let removes = files.removes;
        let path = manifest.item.path;
        let dir = root.join(&path);
        let inside = path.join("x");
        let made = {
            let _placing = lock(placing);
            // Someone may have put something in the folder's place.
            check_above(root, &inside)?;
            let changed = files.changed(&work, &dir)?;
            if !changed.is_empty() {
                let (began, what) = match removes {
                    true => ("its removal", "removal"),
                    false => ("an update of it", "update"),
                };
                return Err(Error::invalid(
                    &path,
                    format!(
                        "changed since {began} was interrupted, so move or \
                         delete these files, and sync again to finish the \
                         {what}: {}",
                        changed.join(", ")
                    ),
                ));
            }
            match removes {
                true => Vec::new(),
                // Or deleted it.
                false => folders::create_parents(root, &inside)?,
            }
        };
        let names = manifest.item.files.iter().map(|file| &file.name[..]);
        let added = manifest.added.iter().map(|added| &added.name[..]);
        files
            .swap(&work, &dir, names.chain(added))
            .map_err(|e| match e {
                Error::Io { path, source }
                    if source.kind() == ErrorKind::AlreadyExists =>
                {
                    in_the_way(path.strip_prefix(root).unwrap_or(&path))
                }
                e => e,
            })?;
        // One that was made before an interruption isn't in `made`.
        for made in made.iter().chain([&dir]) {
            sync_dir(made.parent().unwrap_or(root));
        }
        let own = manifest::path(root, id);
        if removes {
            if exists(&own)? {
                forget(root, &own)?;
                crash_point();
            }
            // Its own folder too, unless files from others are in it.
            folders::remove_empty_parents(root, &inside);
            sync_dir(dir.parent().unwrap_or(root));
            // First, since what is left without it doesn't matter.
            fs::remove_file(&record).map_err(|e| Error::io(&record, e))?;
            crash_point();
        } else {
            publish(&record, &own)?;
        }
        item = Some(path);
    }
    fs::remove_dir_all(&work).map_err(|e| Error::io(&work, e))?;
    crash_point();
    Ok(item)
}

/// Reads what a replacement needs.
fn load(library: &Library, work: &Path) -> Result<(Manifest, Replacement)> {
    let schema = library.kind.schema();
    let manifest = Manifest::load(&work.join(MANIFEST), schema)?;
    let files = Replacement::load(work)?;
    let new = work.join(NEW);
    fs::read_dir(&new).map_err(|e| Error::io(&new, e))?;
    Ok((manifest, files))
}

/// Finishes a removal whose list is damaged, if only the folders are left. Then
/// the item's own manifest is gone, which nothing else deletes, its files are out
/// of the way, and there are no new ones. Returns whether that is so.
fn finish_removed(library: &Library, id: u64) -> Result<bool> {
    let root = &library.root;
    let work = folder(root).join(id.to_string());
    if load(library, &work).is_ok() || exists(&manifest::path(root, id))? {
        return Ok(false);
    }
    let new = work.join(NEW);
    if exists(&new)?
        && let Some(entry) =
            fs::read_dir(&new).map_err(|e| Error::io(&new, e))?.next()
    {
        entry.map_err(|e| Error::io(&new, e))?;
        return Ok(false);
    }
    let removes = Replacement::load(&work).is_ok_and(|files| files.removes);
    let schema = library.kind.schema();
    let Ok(old) = Manifest::load(&work.join(MANIFEST), schema) else {
        return Ok(removes);
    };
    let dir = root.join(&old.item.path);
    let files = old.item.files.iter().map(|file| &file.name);
    for name in files.chain(old.added.iter().map(|added| &added.name)) {
        if !removes && exists(&dir.join(name))? {
            return Ok(false);
        }
    }
    folders::remove_empty_parents(root, &old.item.path.join("x"));
    Ok(true)
}

/// Without the item's folder too, some of the new files could be left there,
/// which the old manifest doesn't know.
fn damaged(library: &Library, id: u64) -> Error {
    let own = Path::new(DIR).join("pending").join(id.to_string());
    let work = library.root.join(&own);
    let schema = library.kind.schema();
    let path = manifest::path(&library.root, id);
    let old = Manifest::load(&path, schema);
    if let Err(e) = &old
        && !e.is_missing()
    {
        let old = path.strip_prefix(&library.root).unwrap_or(&path);
        return Error::invalid(
            &own,
            format!(
                "an update was interrupted and can't be finished, since this \
                 and {} are damaged, so move both out of the library, and sync \
                 again",
                old.display()
            ),
        );
    }
    match old.or_else(|_| Manifest::load(&work.join(MANIFEST), schema)) {
        Ok(old) => Error::invalid(
            &old.item.path,
            format!(
                "an update of it was interrupted and can't be finished, since \
                 {} is damaged, so move both folders out of the library, and \
                 sync again to make the item again",
                own.display()
            ),
        ),
        Err(_) => Error::invalid(
            &own,
            "is damaged, so what was interrupted can't be finished. Move it out \
             of the library, and sync again",
        ),
    }
}

/// Whether a file that had this size and time can still be the same. After
/// mounting them again, some filesystems have rounded times: FAT to 2 seconds,
/// and exFAT to 10 milliseconds.
fn is_same(now: &Mark, was: &Mark) -> bool {
    let nanos = |(s, n): (i64, i64)| i128::from(s) * 1_000_000_000 + n as i128;
    let rounded = now.1.1 % 10_000_000 == 0;
    let apart = (nanos(now.1) - nanos(was.1)).abs();
    now.0 == was.0 && (apart == 0 || rounded && apart <= 2_000_000_000)
}

fn read_mark(entry: &InlineTable) -> Option<Mark> {
    let time = entry.get("modified")?.as_array()?;
    let part = |i| time.get(i).and_then(Value::as_integer);
    let size = entry.get("size")?.as_integer()?.try_into().ok()?;
    Some((size, (part(0)?, part(1)?)))
}

fn put_mark(entry: &mut InlineTable, (size, (seconds, nanos)): &Mark) {
    entry.insert("size", (*size as i64).into());
    let time = Array::from_iter([*seconds, *nanos]);
    entry.insert("modified", time.into());
}

pub fn folder(root: &Path) -> PathBuf {
    root.join(DIR).join("pending")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rounded_times_are_the_same() {
        let was = (5, (1001, 123_456_789));
        for (now, same) in [
            (was, true),
            ((6, was.1), false),
            // FAT, which can round either way, and exFAT.
            ((5, (1000, 0)), true),
            ((5, (1002, 0)), true),
            ((5, (1001, 120_000_000)), true),
            ((5, (1004, 0)), false),
            ((5, (998, 0)), false),
            // An edit right after.
            ((5, (1001, 123_456_790)), false),
            ((5, (1002, 987_654_321)), false),
        ] {
            assert_eq!(is_same(&now, &was), same, "{now:?}");
        }
    }
}
