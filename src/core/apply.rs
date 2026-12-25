//! Carries out a plan.

use std::fs::{self, TryLockError};
use std::io::Write;
use std::path::{Path, PathBuf};

use super::cache::Cache;
use super::config::DIR;
use super::diff::Change;
use super::files::{self, Stat, crash_point, publish};
use super::pending::{Pending, Rename};
use super::plan::{Found, Plan, load, plan_with};
use super::spool::Spooled;
use super::{
    Data, Error, Fields, File, FileHash, Item, Library, NewFile, Result,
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
    let write = || {
        let mut file = fs::File::create(&staged)?;
        file.write_all(bytes)?;
        file.sync_all()?;
        fs::read(&staged)
    };
    let written = write().map_err(|e| Error::io(&staged, e))?;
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

    let fields: Fields = kind
        .schema()
        .fields
        .iter()
        .filter(|def| def.in_files())
        .filter_map(|def| {
            let value = item.value(file, def.name)?;
            Some((def.name.to_owned(), value.clone()))
        })
        .collect();
    kind.write(&staged, &fields, &file.extra)?;
    crash_point();

    let mut data = kind.read(&staged)?;
    data.fields.retain(|_, value| !value.is_empty());
    let hash = match data.hash {
        FileHash::Quick(hash) => hash,
        _ => kind.hash(&staged)?.hash,
    };
    // Whatever is on only one side.
    let (kept, left) = (&file.extra, &data.extra);
    let odd = kept
        .iter()
        .filter(|e| !left.contains(e))
        .chain(left.iter().filter(|e| !kept.contains(e)));
    let field = kind.schema().fields.iter().map(|def| def.name);
    let differs = field
        .filter(|name| data.fields.get(*name) != fields.get(*name))
        .chain(odd.map(|(name, _)| name.as_str()))
        .chain((hash != found.hash).then_some("the audio"))
        .next();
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

impl Guard {
    pub fn take(item: &Path) -> Result<Self> {
        let path = item.join(DIR);
        let dir = fs::File::open(&path).map_err(|e| Error::io(&path, e))?;
        match dir.try_lock() {
            Ok(()) => {}
            Err(TryLockError::WouldBlock) => {
                return Err(Error::invalid(
                    item,
                    "another run of jeeves is changing it",
                ));
            }
            // Some network filesystems have no locks.
            Err(TryLockError::Error(e))
                if e.kind() == std::io::ErrorKind::Unsupported => {}
            Err(TryLockError::Error(e)) => return Err(Error::io(&path, e)),
        }
        Ok(Guard(dir))
    }
}
