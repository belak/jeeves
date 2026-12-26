//! Carries out a plan.

use std::fs::{self, TryLockError};
use std::path::{Path, PathBuf};
use std::thread;
use std::time::{Duration, Instant};

use super::cache::Cache;
use super::config::DIR;
use super::diff::Change;
use super::files::{self, Stat, crash_point, publish};
use super::pending::{Pending, Rename};
use super::plan::{Found, Plan, load, plan_with};
use super::spool::Spooled;
use super::{
    ContentHash, Data, Error, Fields, File, FileData, FileHash, Item, Kind,
    Library, NewFile, Result,
};

/// Makes the changes in an approved plan, if they are still the ones needed.
/// Returns the item's path afterwards.
pub fn apply(
    library: &Library,
    cache: &Cache,
    approved: &Plan,
) -> Result<PathBuf> {
    let _guard = Guard::take(&library.root.join(&approved.item))?;
    apply_held(library, cache, approved)
}

/// Does the work of `apply` for a caller that has the item's guard.
pub(super) fn apply_held(
    library: &Library,
    cache: &Cache,
    approved: &Plan,
) -> Result<PathBuf> {
    let root = &library.root;
    let dir = root.join(&approved.item);
    let changed = || Err(Error::Changed(approved.item.clone()));
    let before = load(library, &approved.item)?;
    if before != approved.before {
        return changed();
    }
    let after = approved.after.clone();
    let load = |kept: &Vec<_>| kept.iter().map(Spooled::load).collect();
    let offers: Option<Result<Vec<_>>> = approved.offers.as_ref().map(load);
    let offers = offers.transpose()?;
    let offers = offers.as_deref();
    let now = plan_with(library, cache, &approved.item, before, after, offers)?;
    if now.changes != approved.changes {
        return changed();
    }

    let staging = files::create_staging(&dir)?;
    // These can hold what writing the files removes from them, or what `fix`
    // couldn't download after a crash.
    for new in &now.new {
        create(&dir, new, &staging)?;
    }
    now.after.save(&dir, &now.before)?;
    for (file, found) in now.desired.files.iter().zip(&now.files) {
        let written = now.changes.iter().any(|change| match change {
            Change::Set { file: key, .. } => {
                key.as_ref().is_none_or(|key| *key == file.key)
            }
            Change::Drop { file: key, .. } => *key == file.key,
            Change::File { .. } | Change::Rename { .. } => false,
        });
        if written {
            write(library, &now.desired, file, found, &staging)?;
        }
    }

    let mut renames = Vec::new();
    let mut folder = None;
    for change in &now.changes {
        match change {
            Change::Rename {
                file: Some(key),
                to,
                ..
            } => renames.push((key, to)),
            Change::Rename { file: None, to, .. } => {
                folder = Some((approved.item.clone(), to.clone()))
            }
            _ => {}
        }
    }
    let mut item = approved.item.clone();
    let renames: Vec<_> = now
        .desired
        .files
        .iter()
        .zip(&now.files)
        .filter_map(|(file, found)| {
            let (key, to) = renames.iter().find(|(k, _)| **k == file.key)?;
            // The name on disk can differ from the lockfile's in Unicode form.
            let from = found.path.file_name()?.to_string_lossy();
            Some(Rename {
                key: (*key).clone(),
                from: from.into_owned(),
                to: to.to_string_lossy().into_owned(),
            })
        })
        .collect();
    if !renames.is_empty() || folder.is_some() {
        item = Pending::new(renames, folder).start(root, &item)?;
    }
    let dir = root.join(&item);
    files::clear_staging(&dir)?;
    remember(cache, &dir, &now);
    Ok(item)
}

/// Finishes what an interrupted run left behind. Returns the item's path
/// afterwards, and whether there were renames to finish.
pub fn recover(library: &Library, item: &Path) -> Result<(PathBuf, bool)> {
    let dir = library.root.join(item);
    let pending = Pending::exists(&dir)?;
    if !pending && !files::exists(&files::staging(&dir))? {
        return Ok((item.to_owned(), false));
    }
    let _guard = Guard::take(&dir)?;
    // Another run may have finished them before letting go of the item.
    let pending = pending && Pending::exists(&dir)?;
    let item = match pending {
        true => Pending::load(&dir)?.finish(&library.root, item)?,
        false => item.to_owned(),
    };
    files::clear_staging(&library.root.join(&item))?;
    Ok((item, pending))
}

/// Adds a file to an item's folder, unless something has its name by now.
pub(super) fn create(dir: &Path, new: &NewFile, staging: &Path) -> Result<()> {
    let staged = staging.join(&new.name);
    let bytes = new.data.bytes.as_deref().unwrap_or_default();
    files::write_synced(&staged, bytes)?;
    let written = fs::read(&staged).map_err(|e| Error::io(&staged, e))?;
    if Data::hash(&written) != new.data.hash {
        return Err(Error::invalid(&staged, "didn't read back as written"));
    }
    crash_point();
    files::rename_new(&staged, &dir.join(&new.name))?;
    files::sync_dir(dir);
    Ok(())
}

/// Writes one file's fields to a copy, checks it, and swaps it in.
fn write(
    library: &Library,
    item: &Item,
    file: &File,
    found: &Found,
    staging: &Path,
) -> Result<()> {
    let kind = library.kind;
    let path = &found.path;
    let name = path.file_name().unwrap_or_default();
    let staged = staging.join(name);
    fs::copy(path, &staged).map_err(|e| Error::io(path, e))?;
    crash_point();

    kind.write(&staged, &written_fields(kind, item, file), &file.extra)?;
    crash_point();
    let data = kind.read(&staged)?;
    let differs = difference(kind, item, file, &found.hash, &staged, data)?;
    if let Some(name) = differs {
        return Err(Error::invalid(
            path,
            format!("not changed, because {name} didn't read back as written"),
        ));
    }

    fs::File::open(&staged)
        .and_then(|f| f.sync_all())
        .map_err(|e| Error::io(&staged, e))?;
    if Stat::of(path)? != found.stat {
        return Err(Error::Changed(path.clone()));
    }
    publish(&staged, path)
}

/// The values that a file holds when it matches the item.
pub(super) fn written_fields(
    kind: &dyn Kind,
    item: &Item,
    file: &File,
) -> Fields {
    let fields = kind.schema().fields.iter().filter(|def| def.in_files());
    fields
        .filter_map(|def| {
            let value = item.value(file, def.name)?;
            Some((def.name.to_owned(), value.clone()))
        })
        .collect()
}

/// The first thing in a file that isn't as in the item. `data` is what reading
/// the file returned.
pub(super) fn difference(
    kind: &dyn Kind,
    item: &Item,
    file: &File,
    hash: &ContentHash,
    path: &Path,
    mut data: FileData,
) -> Result<Option<String>> {
    let fields = written_fields(kind, item, file);
    data.fields.retain(|_, value| !value.is_empty());
    // Whatever is on only one side.
    let (kept, left) = (&file.extra, &data.extra);
    let odd = kept
        .iter()
        .filter(|e| !left.contains(e))
        .chain(left.iter().filter(|e| !kept.contains(e)));
    let names = kind.schema().fields.iter().map(|def| def.name);
    let differs = names
        .filter(|name| data.fields.get(*name) != fields.get(*name))
        .chain(odd.map(|(name, _)| name.as_str()))
        .next();
    if let Some(name) = differs {
        return Ok(Some(name.to_owned()));
    }
    let found = match data.hash {
        FileHash::Quick(hash) => hash,
        _ => kind.hash(path)?.hash,
    };
    Ok((found != *hash).then(|| "the audio".into()))
}

/// Saves hashing the files again just because they were written or renamed.
fn remember(cache: &Cache, dir: &Path, plan: &Plan) {
    let files = plan.desired.files.iter().zip(&plan.files);
    let hashes: Vec<_> = files
        .filter(|(_, found)| found.slow)
        .filter_map(|(file, found)| {
            let stat = Stat::of(&dir.join(&file.name)).ok()?;
            Some((file.name.clone(), stat, found.hash.clone()))
        })
        .collect();
    if !hashes.is_empty() {
        cache.put(dir, &hashes);
    }
}

/// Keeps other runs away from an item until dropped. It is on the folder, so
/// it holds when the item moves and leaves nothing behind.
pub(super) struct Guard(
    #[expect(dead_code, reason = "held for its lock")] fs::File,
);

/// How long a run that changes an item waits for others to finish reading it.
const PATIENCE: Duration = Duration::from_secs(5);

impl Guard {
    /// Waits a little for runs that only read the item.
    pub fn take(item: &Path) -> Result<Self> {
        let (path, dir) = Self::open(item)?;
        let start = Instant::now();
        while !locked(&path, dir.try_lock())? {
            // This only works while nobody holds it alone.
            if !locked(&path, dir.try_lock_shared())? {
                return Err(working(item));
            }
            dir.unlock().map_err(|e| Error::io(&path, e))?;
            if start.elapsed() > PATIENCE {
                return Err(Error::invalid(
                    item,
                    "another run of jeeves is still reading it, so try again \
                     when that is done",
                ));
            }
            thread::sleep(Duration::from_millis(50));
        }
        Ok(Guard(dir))
    }

    /// Only keeps away runs that would change the item, for one that reads it.
    pub fn share(item: &Path) -> Result<Self> {
        Self::try_share(item)?.ok_or_else(|| working(item))
    }

    /// Like `share`, but returns `None` if another run holds it alone.
    pub fn try_share(item: &Path) -> Result<Option<Self>> {
        let (path, dir) = Self::open(item)?;
        let free = locked(&path, dir.try_lock_shared())?;
        Ok(free.then_some(Guard(dir)))
    }

    fn open(item: &Path) -> Result<(PathBuf, fs::File)> {
        let path = item.join(DIR);
        let dir = fs::File::open(&path).map_err(|e| Error::io(&path, e))?;
        Ok((path, dir))
    }
}

fn working(item: &Path) -> Error {
    Error::invalid(item, "another run of jeeves is working on it")
}

/// Whether a lock was free.
fn locked(path: &Path, result: Result<(), TryLockError>) -> Result<bool> {
    match result {
        Ok(()) => Ok(true),
        Err(TryLockError::WouldBlock) => Ok(false),
        // Some network filesystems have no locks.
        Err(TryLockError::Error(e))
            if e.kind() == std::io::ErrorKind::Unsupported =>
        {
            Ok(true)
        }
        Err(TryLockError::Error(e)) => Err(Error::io(path, e)),
    }
}
