//! Keeps copies here that could be of something that can't be synced now.

use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};

use super::super::apply::Guard;
use super::super::config::{Lock, Walked, lock_path};
use super::super::pending::Pending;
use super::super::plan::hashes;
use super::super::{Cache, ContentHash, Error, Library, Result, Target};
use super::Wanted;

/// What an item in the source holds, and what it should be here.
pub struct Read {
    pub wanted: Result<Wanted>,
    /// The content of its files, in a fixed order. If the item has an error,
    /// this is all that its lockfile names and all that is there, or `None` if
    /// either isn't known.
    pub content: Option<Vec<String>>,
}

/// An item in the source that can't be synced.
pub struct Failed {
    pub item: PathBuf,
    /// The same as in `Read`.
    pub content: Option<Vec<String>>,
}

/// Why something here is kept, although it seems to be gone from the source.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Reason {
    /// Its folder is still there, without being an item.
    Folder,
    /// This folder above that is there, with nothing in it.
    EmptyAbove(PathBuf),
    /// This item has an error, and some of the same content.
    Shared(PathBuf),
    /// This item has an error, and nobody knows what it holds.
    Unknown(PathBuf),
    /// This folder can't be read.
    Unreadable(PathBuf),
}

impl Reason {
    /// What is wrong, for the middle of an error.
    pub fn problem(&self) -> String {
        match self {
            Reason::Folder => "its folder is still there".into(),
            Reason::EmptyAbove(dir) => {
                format!("{} is still there, but empty", dir.display())
            }
            Reason::Shared(item) => {
                let item = item.display();
                format!("{item} has an error, and some of the same content")
            }
            Reason::Unknown(item) => {
                let item = item.display();
                format!("{item} has an error, and could be that")
            }
            Reason::Unreadable(dir) => {
                format!("{} can't be read, and could hold it", dir.display())
            }
        }
    }
}

impl Read {
    pub fn new(
        library: &Library,
        target: Option<&dyn Target>,
        source: &Library,
        cache: &Cache,
        walked: &Walked,
        item: &Path,
    ) -> Self {
        let wanted = match walked.nested.get(item) {
            Some(inner) => {
                let inner = inner.display();
                let problem = format!("holds another item, {inner}");
                Err(Error::invalid(item, problem))
            }
            None if walked.unlocked.contains(item) => Err(Error::invalid(
                item,
                "has a .jeeves folder without a lock.toml, so nobody knows \
                 what it holds",
            )),
            None => Wanted::read(library, target, source, cache, item, false),
        };
        match wanted {
            Ok(mut wanted) => {
                wanted.forget_content();
                Read {
                    content: Some(wanted.content()),
                    wanted: Ok(wanted),
                }
            }
            Err(e) => Read {
                wanted: Err(e),
                content: all_content(source, cache, item).ok().flatten(),
            },
        }
    }
}

/// All that an item's lockfile names, and all that is in its folder.
fn all_content(
    source: &Library,
    cache: &Cache,
    item: &Path,
) -> Result<Option<Vec<String>>> {
    let dir = source.root.join(item);
    let _reading = Guard::share(&dir)?;
    if Pending::exists(&dir)? {
        return Ok(None);
    }
    let path = lock_path(&dir);
    let text = fs::read_to_string(&path).map_err(|e| Error::io(&path, e))?;
    let lock = Lock::parse(&source.root, item, &text, source.kind.schema())?;
    let Some(found) = hashes(source, cache, &lock)? else {
        return Ok(None);
    };
    let all = lock.hashes.values().chain(&found);
    let all: BTreeSet<_> = all.map(ContentHash::to_string).collect();
    Ok(Some(all.into_iter().collect()))
}

/// Why `lost` can't be given up, which are contents that nothing here would have
/// afterwards. `is_whole` says that this is all that an item has.
pub fn doubt(
    failed: &[Failed],
    unreadable: &[PathBuf],
    lost: &[String],
    is_whole: bool,
) -> Option<Reason> {
    if lost.is_empty() {
        return None;
    }
    if let Some(one) = failed.iter().find(|one| one.content.is_none()) {
        return Some(Reason::Unknown(one.item.clone()));
    }
    // A disk has this one for itself.
    let mut unreadable = unreadable.iter();
    let unreadable = unreadable.find(|dir| **dir != *Path::new("lost+found"));
    if let Some(dir) = unreadable.filter(|_| is_whole) {
        return Some(Reason::Unreadable(dir.clone()));
    }
    let holds = |one: &&Failed| {
        let content = one.content.as_ref();
        content.is_some_and(|content| shares(lost, content))
    };
    let shared = failed.iter().find(holds);
    shared.map(|one| Reason::Shared(one.item.clone()))
}

/// Whether two items have any content in common.
pub fn shares(one: &[String], other: &[String]) -> bool {
    one.iter().any(|hash| other.contains(hash))
}
