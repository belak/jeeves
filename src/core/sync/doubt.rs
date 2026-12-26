//! Keeps copies here that could be of something that can't be synced now.

use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};

use toml_edit::{Array, ArrayOfTables, DocumentMut, Table, value};

use super::super::config::{
    DIR, Lock, Section, VERSION, Walked, lock_path, parse,
};
use super::super::files::{clear_staging, exists, write_small};
use super::super::pending::Pending;
use super::super::plan::{hashes, stray_hashes};
use super::super::{
    Cache, ContentHash, Error, Library, Result, Target, in_parallel,
};
use super::manifest::Manifest;
use super::pair::Known;
use super::{Upstream, Wanted, content};

/// What an item in the source holds, and what it should be here.
pub struct Read {
    pub wanted: Result<Wanted>,
    /// The content of its files, in a fixed order. If the item has an error,
    /// this is all that its lockfile names and all that is there, or `None` if
    /// either isn't known. In a synced library, its manifest names all of it.
    pub content: Option<Vec<String>>,
}

/// An item in the source that can't be synced, or a folder that could hold one.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct Failed {
    pub item: PathBuf,
    /// The same as in `Read`.
    pub content: Option<Vec<String>>,
    /// Whether it isn't an item, so that it can't hold only a part of one.
    pub is_folder: bool,
}

/// Where a synced library puts its notes, for itself and for others that are
/// synced from it.
fn path(root: &Path) -> PathBuf {
    root.join(DIR).join("failed.toml")
}

/// What a synced library notes at the end of a run.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Notes {
    /// The items that it couldn't get.
    pub failed: Vec<Failed>,
    /// Those that it has.
    pub items: Vec<Noted>,
}

/// An item that a synced library should have.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct Noted {
    /// The number of its manifest.
    pub id: u64,
    /// Its folder.
    pub path: PathBuf,
    /// Its folder in the library that it is from.
    pub source: PathBuf,
    /// The same as in `Read`.
    pub content: Vec<String>,
}

impl Noted {
    pub fn new(id: u64, manifest: &Manifest) -> Self {
        Noted {
            id,
            path: manifest.item.path.clone(),
            source: manifest.source.clone().into(),
            content: content(manifest),
        }
    }
}

/// What a synced library should have, but doesn't.
#[derive(Clone, Debug, Default)]
pub struct Lost {
    /// Items whose manifests are gone, although `sync` didn't remove them.
    pub items: Vec<Noted>,
    /// Whether the notes can't be read, so that nobody knows.
    pub is_unsure: bool,
}

impl Lost {
    /// Compares the notes with the manifests that are there.
    pub fn find(root: &Path, known: &Known, is_empty: bool) -> Self {
        let noted = match load(root) {
            Ok(Some(notes)) => notes.items,
            // They are written before the first item is made.
            Ok(None) if is_empty => Vec::new(),
            _ => {
                return Lost {
                    items: Vec::new(),
                    is_unsure: true,
                };
            }
        };
        let ids: BTreeSet<_> = noted.iter().map(|one| one.id).collect();
        // An interrupted run can have made some of them again.
        let new = known.iter().filter(|(id, _)| !ids.contains(id));
        let new = new.map(|(id, manifest)| Noted::new(*id, manifest));
        let gone = noted.into_iter().filter(|one| !known.contains_key(&one.id));
        Lost {
            items: still_lost(gone.collect(), new.collect()),
            is_unsure: false,
        }
    }
}

/// The lost items that aren't among those that were made since. Each of these
/// is only one of them, since items can be duplicates.
pub fn still_lost(mut lost: Vec<Noted>, mut made: Vec<Noted>) -> Vec<Noted> {
    let is_same: [fn(&Noted, &Noted) -> bool; 3] = [
        |a, b| a.content == b.content && a.source == b.source,
        |a, b| a.content == b.content,
        // It changed in the meantime.
        |a, b| a.source == b.source && shares(&a.content, &b.content),
    ];
    for is_same in is_same {
        lost.retain(|one| {
            let found = made.iter().position(|other| is_same(one, other));
            found.map(|i| made.swap_remove(i)).is_none()
        });
    }
    lost
}

/// Reads the notes, or returns `None` if there are none.
pub fn load(root: &Path) -> Result<Option<Notes>> {
    let path = path(root);
    if !exists(&path)? {
        return Ok(None);
    }
    let doc = parse(&path)?;
    Section::top(&path, &doc)?;
    let tables = |name| match doc.get(name) {
        Some(items) => Some(items.as_array_of_tables()?.iter().collect()),
        None => Some(Vec::new()),
    };
    let texts = |v: &toml_edit::Item| {
        let texts = v.as_array()?.iter();
        texts
            .map(|v| v.as_str().map(str::to_owned))
            .collect::<Option<Vec<_>>>()
    };
    let read = || {
        let failed = tables("failed")?.into_iter().map(|entry| {
            Some(Failed {
                item: entry.get("item")?.as_str()?.into(),
                content: match entry.get("content") {
                    Some(v) => Some(texts(v)?),
                    None => None,
                },
                is_folder: match entry.get("folder") {
                    Some(v) => v.as_bool()?,
                    None => false,
                },
            })
        });
        let items = tables("item")?.into_iter().map(|entry| {
            Some(Noted {
                id: entry.get("manifest")?.as_integer()?.try_into().ok()?,
                path: entry.get("path")?.as_str()?.into(),
                source: entry.get("source")?.as_str()?.into(),
                content: texts(entry.get("content")?)?,
            })
        });
        let notes = Notes {
            failed: failed.collect::<Option<_>>()?,
            items: items.collect::<Option<_>>()?,
        };
        // The items come last, so this also notices a file that was cut short.
        let count = doc.get("manifests")?.as_integer()?;
        (usize::try_from(count) == Ok(notes.items.len())).then_some(notes)
    };
    read()
        .map(Some)
        .ok_or_else(|| Error::invalid(&path, "not valid"))
}

/// Writes the notes, unless they are there already.
pub fn save(
    root: &Path,
    mut failed: Vec<Failed>,
    mut items: Vec<Noted>,
) -> Result<()> {
    failed.sort();
    failed.dedup();
    items.sort();
    let notes = Notes { failed, items };
    if load(root).is_ok_and(|old| old.as_ref() == Some(&notes)) {
        return Ok(());
    }
    let text = |path: &Path| value(path.to_string_lossy().as_ref());
    let texts = |all: &[String]| value(all.iter().collect::<Array>());
    let mut failed = ArrayOfTables::new();
    for one in &notes.failed {
        let mut entry = Table::new();
        entry["item"] = text(&one.item);
        if let Some(content) = &one.content {
            entry["content"] = texts(content);
        }
        if one.is_folder {
            entry["folder"] = value(true);
        }
        failed.push(entry);
    }
    let mut items = ArrayOfTables::new();
    for one in &notes.items {
        let mut entry = Table::new();
        entry["manifest"] = value(one.id as i64);
        entry["path"] = text(&one.path);
        entry["source"] = text(&one.source);
        entry["content"] = texts(&one.content);
        items.push(entry);
    }
    let mut doc = DocumentMut::new();
    doc["version"] = value(VERSION);
    doc["manifests"] = value(notes.items.len() as i64);
    doc["failed"] = toml_edit::Item::ArrayOfTables(failed);
    doc["item"] = toml_edit::Item::ArrayOfTables(items);
    write_small(root, &path(root), &doc.to_string())?;
    clear_staging(root)
}

/// The folders in the source that could hold an item that nobody knows of. This
/// library sees that itself for what it got from there before, but others that
/// are synced from it can have more.
pub fn folders(
    source: &Library,
    cache: &Cache,
    walked: &Walked,
) -> Result<Vec<Failed>> {
    let folder = |item: &Path, content| Failed {
        item: item.to_owned(),
        content,
        is_folder: true,
    };
    let unreadable = walked.unreadable.iter().filter(|dir| !is_lost(dir));
    let mut out: Vec<_> = unreadable.map(|dir| folder(dir, None)).collect();
    let stray: Vec<_> = walked.stray.iter().collect();
    let what = format!("reading {}", source.root.display());
    let found = in_parallel(&what, stray.len(), |i| {
        Ok(stray_hashes(source, cache, stray[i]).ok())
    })?;
    for (dir, found) in stray.into_iter().zip(found) {
        let all = found.map(|found| {
            let all = found.iter().map(ContentHash::to_string);
            Vec::from_iter(all.collect::<BTreeSet<_>>())
        });
        // Nothing here can be from there if none of it is media.
        if all.as_ref().is_none_or(|all| !all.is_empty()) {
            out.push(folder(dir, all));
        }
    }
    Ok(out)
}

/// Whether a folder is one that a disk has for itself.
fn is_lost(dir: &Path) -> bool {
    dir == Path::new("lost+found")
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
    /// This folder isn't an item, but has some of the same content.
    Stray(PathBuf),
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
            Reason::Stray(dir) => {
                let dir = dir.display();
                format!("{dir} isn't an item, but has some of the same content")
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
        source: &Upstream,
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
    source: &Upstream,
    cache: &Cache,
    item: &Path,
) -> Result<Option<Vec<String>>> {
    if source.is_synced() {
        return Ok(source.content(item));
    }
    let _reading = source.share(item)?;
    let source = &source.library;
    let dir = source.root.join(item);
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
    let mut failed = failed.iter().filter(|one| is_whole || !one.is_folder);
    let unknown = failed.clone().find(|one| one.content.is_none());
    if let Some(Failed {
        item, is_folder, ..
    }) = unknown
    {
        return Some(match is_folder {
            true => Reason::Unreadable(item.clone()),
            false => Reason::Unknown(item.clone()),
        });
    }
    let unreadable = unreadable.iter().find(|dir| !is_lost(dir));
    if let Some(dir) = unreadable.filter(|_| is_whole) {
        return Some(Reason::Unreadable(dir.clone()));
    }
    let holds = |one: &&Failed| {
        let content = one.content.as_ref();
        content.is_some_and(|content| shares(lost, content))
    };
    failed.find(holds).map(|one| match one.is_folder {
        true => Reason::Stray(one.item.clone()),
        false => Reason::Shared(one.item.clone()),
    })
}

/// Whether two items have any content in common.
pub fn shares(one: &[String], other: &[String]) -> bool {
    one.iter().any(|hash| other.contains(hash))
}
