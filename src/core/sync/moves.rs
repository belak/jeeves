//! Moves items to other folders of the synced library.
//!
//! All folders that move in one run first go to `.jeeves/pending/moves` and
//! then to their new places, so that they can swap, and one can go where another
//! leaves. `moves.toml` lists them and which of the two steps is under way, so
//! the next run can finish it without the source. The items that got another
//! folder in the source are in there too, since no two manifests can have the
//! same one.

use std::collections::BTreeMap;
use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};

use toml_edit::{ArrayOfTables, DocumentMut, Item, Table, value};

use super::super::config::parse;
use super::super::files::{
    clear_staging, crash_point, exists, make_dir, remove_empty, rename_new,
    sync_dir, write_small,
};
use super::super::pending::{Step, inside};
use super::super::{Error, Library, Result, folders};
use super::manifest::{self, Manifest};
use super::{check_above, forget, put_folder, replace};

const FILE: &str = "moves.toml";

pub struct Move {
    /// The number of the item's manifest.
    pub id: u64,
    /// Its folder here, and the one it gets, which can be the same.
    pub from: PathBuf,
    pub to: PathBuf,
    /// Its folder in the source from now on.
    pub source: String,
    /// Whether it goes back to the old one, since the new one is taken.
    pub goes_back: bool,
}

impl Move {
    /// Where its folder is, or goes from where it was set aside.
    fn target(&self) -> &Path {
        match self.goes_back {
            true => &self.from,
            false => &self.to,
        }
    }
}

pub struct Journal {
    pub moves: Vec<Move>,
    step: Step,
}

/// What became of the items.
#[derive(Default)]
pub struct Moved {
    /// Where the folders are now, also if they couldn't move.
    pub paths: BTreeMap<u64, PathBuf>,
    /// Folders that could go to neither place, so they are still set aside.
    pub stuck: Vec<u64>,
    /// Those that nothing is known about any more, since their manifest is
    /// damaged or missing.
    pub lost: Vec<u64>,
    pub errors: Vec<(u64, Error)>,
}

/// Moves folders, along with those that an earlier run couldn't put in place.
/// What is wrong with the latter was reported before.
pub fn run(library: &Library, new: Vec<Move>) -> Result<Moved> {
    let ids: Vec<_> = new.iter().map(|item| item.id).collect();
    let left = load(&library.root)?.map(|journal| journal.moves);
    let dir = folder(&library.root);
    make_dir(&replace::folder(&library.root))?;
    make_dir(&dir)?;
    let journal = Journal {
        moves: left.into_iter().flatten().chain(new).collect(),
        step: Step::Collect,
    };
    journal.save(&library.root)?;
    let mut moved = journal.finish(library)?;
    moved.errors.retain(|(id, _)| ids.contains(id));
    Ok(moved)
}

/// Finishes what was interrupted. Returns the new folders of those items, and
/// what is wrong with the ones that still can't be finished.
pub fn recover(library: &Library) -> Result<(Vec<PathBuf>, Vec<Error>)> {
    let root = &library.root;
    let Some(journal) = load(root)? else {
        // All that can be left is the empty folder.
        let _ = remove_empty(&folder(root));
        return Ok(Default::default());
    };
    let changes = |item: &&Move| item.from != item.to;
    let moving = journal.moves.iter().filter(changes);
    let moving: Vec<_> =
        moving.map(|item| (item.id, item.to.clone())).collect();
    let moved = journal.finish(library)?;
    clear_staging(root)?;
    let there = |(id, to): &(u64, PathBuf)| {
        moved.paths.get(id) == Some(to) && !moved.lost.contains(id)
    };
    let done = moving.into_iter().filter(there).map(|(_, to)| to);
    // The others are where they were, and are looked at again.
    let errors = moved.errors.into_iter();
    let errors = errors
        .filter(|(id, _)| moved.stuck.contains(id) || moved.lost.contains(id));
    Ok((done.collect(), errors.map(|(_, e)| e).collect()))
}

/// The moves that aren't finished, if there are any.
pub fn load(root: &Path) -> Result<Option<Journal>> {
    let dir = folder(root);
    let path = dir.join(FILE);
    if !exists(&path)? && manifest::numbers(&dir, "")?.is_empty() {
        return Ok(None);
    }
    let damaged = || {
        Error::invalid(
            &path,
            "is damaged, so nothing says where the folders beside it belong. \
             Move all but .jeeves/library.toml out of the synced library, and \
             sync again to make everything again",
        )
    };
    let doc = match parse(&path) {
        Err(Error::Io { source, .. })
            if matches!(
                source.kind(),
                ErrorKind::NotFound | ErrorKind::InvalidData
            ) =>
        {
            return Err(damaged());
        }
        Err(Error::Io { path, source }) => {
            return Err(Error::io(&path, source));
        }
        Err(_) => return Err(damaged()),
        Ok(doc) => doc,
    };
    let read = || {
        let step = Step::parse(doc.get("step")?.as_str()?)?;
        let moves = doc.get("move")?.as_array_of_tables()?.iter();
        let moves = moves.map(|entry| {
            let text = |name| entry.get(name)?.as_str();
            Some(Move {
                id: entry.get("id")?.as_integer()?.try_into().ok()?,
                from: inside(text("from")?)?,
                to: inside(text("to")?)?,
                source: text("source")?.to_owned(),
                goes_back: match entry.get("goes_back") {
                    Some(goes_back) => goes_back.as_bool()?,
                    None => false,
                },
            })
        });
        let moves = moves.collect::<Option<_>>()?;
        Some(Journal { moves, step })
    };
    read().map(Some).ok_or_else(damaged)
}

impl Journal {
    fn save(&self, root: &Path) -> Result<()> {
        let mut doc = DocumentMut::new();
        doc["step"] = value(self.step.name());
        let mut moves = ArrayOfTables::new();
        for item in &self.moves {
            let mut entry = Table::new();
            entry["id"] = value(item.id as i64);
            entry["from"] = value(item.from.to_string_lossy().as_ref());
            entry["to"] = value(item.to.to_string_lossy().as_ref());
            entry["source"] = value(&item.source);
            if item.goes_back {
                entry["goes_back"] = value(true);
            }
            moves.push(entry);
        }
        doc["move"] = Item::ArrayOfTables(moves);
        write_small(root, &folder(root).join(FILE), &doc.to_string())
    }

    /// Carries out the moves from wherever they stopped.
    fn finish(mut self, library: &Library) -> Result<Moved> {
        let root = &library.root;
        let dir = folder(root);
        let aside = |item: &Move| dir.join(item.id.to_string());
        let mut out = Moved::default();
        if self.step == Step::Collect {
            for item in &mut self.moves {
                if item.target() == item.from || exists(&aside(item))? {
                    continue;
                }
                if let Err(e) = collect(root, &item.from, &aside(item)) {
                    out.errors.push((item.id, e));
                    // It stays, and only its source changes.
                    item.to = item.from.clone();
                }
            }
            sync_dir(&dir);
            self.step = Step::Place;
            self.save(root)?;
        }
        for item in &self.moves {
            if item.from != item.to {
                folders::remove_empty_parents(root, &item.from);
            }
        }

        // One whose place is taken goes back to the old one. If it was going
        // back already, the new one can be free by now.
        let mut taken: BTreeMap<u64, Error> = BTreeMap::new();
        for is_last in [false, true] {
            let mut left = Vec::new();
            for mut item in std::mem::take(&mut self.moves) {
                let aside = aside(&item);
                let result = match exists(&aside)? {
                    true => place(root, &aside, item.target()),
                    // It got there before an interruption, or never moved.
                    false if item.from == item.to => Ok(item.to.clone()),
                    false => {
                        folders::settle(root, Path::new(""), item.target())
                    }
                };
                let path = match result {
                    Ok(path) => path,
                    Err(e) => {
                        if !item.goes_back || !taken.contains_key(&item.id) {
                            taken.insert(item.id, e);
                        }
                        if !is_last {
                            item.goes_back = !item.goes_back;
                        }
                        left.push(item);
                        continue;
                    }
                };
                if !record(library, &item, &path)? {
                    out.lost.push(item.id);
                    if exists(&root.join(&path))? {
                        out.errors.push((item.id, lost(&path)));
                    }
                }
                // Going back is only a problem if the new place isn't free.
                if let Some(e) = taken.remove(&item.id)
                    && item.goes_back
                {
                    out.errors.push((item.id, e));
                }
                out.paths.insert(item.id, path);
            }
            self.moves = left;
            if self.moves.is_empty() {
                break;
            }
            self.save(root)?;
        }
        for item in &self.moves {
            if !record(library, item, &item.from)? {
                out.lost.push(item.id);
            }
            out.paths.insert(item.id, item.from.clone());
            out.stuck.push(item.id);
            let own = aside(item);
            let own = own.strip_prefix(root).unwrap_or(&own).display();
            let problem = match taken.remove(&item.id) {
                Some(e) => e.to_string(),
                None => String::new(),
            };
            out.errors.push((
                item.id,
                Error::invalid(
                    &item.from,
                    format!(
                        "couldn't move, or go back, so it is in {own} until \
                         `sync` can put it in its place: {problem}"
                    ),
                ),
            ));
        }
        if self.moves.is_empty() {
            let path = dir.join(FILE);
            fs::remove_file(&path).map_err(|e| Error::io(&path, e))?;
            sync_dir(&dir);
            crash_point();
            let _ = remove_empty(&dir);
        }
        Ok(out)
    }
}

/// Moves an item's folder out of the way. One that someone deleted is made
/// again later.
fn collect(root: &Path, from: &Path, aside: &Path) -> Result<()> {
    check_above(root, &from.join("x"))?;
    let path = root.join(from);
    if exists(&path)? {
        rename_new(&path, aside)?;
        sync_dir(path.parent().unwrap_or(root));
    }
    Ok(())
}

fn place(root: &Path, aside: &Path, to: &Path) -> Result<PathBuf> {
    let path = folders::settle(root, Path::new(""), to)?;
    put_folder(root, aside, &path)?;
    Ok(path)
}

/// Saves where an item is by now, here and in the source. Returns whether its
/// manifest is still there. A damaged one is deleted, since the item can only be
/// made again then.
fn record(library: &Library, item: &Move, path: &Path) -> Result<bool> {
    let own = manifest::path(&library.root, item.id);
    let schema = library.kind.schema();
    let mut manifest = match Manifest::load(&own, schema) {
        Ok(manifest) => manifest,
        Err(e) if e.is_missing() => return Ok(false),
        Err(Error::Io { path, source })
            if source.kind() != ErrorKind::InvalidData =>
        {
            return Err(Error::Io { path, source });
        }
        Err(_) => {
            forget(&library.root, &own)?;
            return Ok(false);
        }
    };
    if manifest.source != item.source || manifest.item.path != path {
        manifest.source.clone_from(&item.source);
        manifest.item.path = path.to_owned();
        write_small(&library.root, &own, &manifest.to_text(schema))?;
    }
    Ok(true)
}

fn lost(path: &Path) -> Error {
    Error::invalid(
        path,
        "its manifest was damaged or deleted while this folder was moving, so \
         move or delete the folder, and sync again to make the item again",
    )
}

/// Where the folders are while they move.
pub fn folder(root: &Path) -> PathBuf {
    replace::folder(root).join("moves")
}
