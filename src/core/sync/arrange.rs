//! Finds out which items can have the folders they need, when many of them move
//! at once.

use std::collections::{HashMap, HashSet};
use std::fs;
use std::path::{Path, PathBuf};

use unicode_normalization::UnicodeNormalization;

use super::super::files::{exists, same};
use super::super::names::fold;
use super::super::{Error, Result, folders};
use super::{check_above, in_the_way};

/// An item that needs a folder.
pub struct Place<'a> {
    /// Its folder in the source, for errors.
    pub from: &'a Path,
    /// The folder that it should have here.
    pub path: &'a Path,
    /// The one that it has, unless it is new.
    pub old: Option<&'a Path>,
}

/// An item that gets no other folder.
#[derive(Clone, Copy)]
pub struct Here<'a> {
    pub path: &'a Path,
    pub source: &'a str,
    /// Whether files from others are in its folder, which then stays.
    pub others: bool,
}

/// Works out the folders that items get when all of those that move, and those
/// that are removed, are out of the way.
pub fn arrange(
    root: &Path,
    places: &[Place],
    stays: &[Here],
    removed: &[Here],
) -> Vec<Result<PathBuf>> {
    let mut errors = collisions(places);
    let olds = places.iter().filter_map(|item| item.old);
    let own = olds.clone().chain(stays.iter().map(|item| item.path));
    let owned = Folders::new(root, own, removed);
    loop {
        // An item with an error stays where it is, which can be in the way of
        // others.
        let failed = places.iter().zip(&errors).filter(|(_, e)| e.is_some());
        let failed = failed.filter_map(|(item, _)| item.old);
        let spelling = Spelling::new(
            places
                .iter()
                .zip(&errors)
                .filter(|(_, error)| error.is_none())
                .map(|(item, _)| item.path)
                .chain(failed)
                .chain(stays.iter().map(|item| item.path)),
        );
        let settle = |item: &Place| {
            // New ones are settled when they are put there.
            if item.old.is_none_or(|old| old == item.path) {
                return Ok(item.path.to_owned());
            }
            folders::settle_unless(root, item.path, |old, new| {
                Ok(spelling.is_shared(new) && owned.can_empty(old)?)
            })
        };
        let targets = places.iter().zip(&mut errors).map(|(item, error)| {
            if error.is_some() {
                return None;
            }
            settle(item).map_err(|e| *error = Some(e)).ok()
        });
        let targets: Vec<_> = targets.collect();

        let moves = |i: usize| {
            let (old, to) = (places[i].old?, targets[i].as_ref()?);
            (old != to).then_some(old)
        };
        let leaving = (0..places.len()).filter_map(moves);
        let leaving = Folders::new(root, leaving, removed);
        let mut taken = Taken::default();
        for item in stays {
            taken.add(item.path, item.source);
        }
        for (i, item) in places.iter().enumerate() {
            if let (Some(old), None) = (item.old, moves(i)) {
                taken.add(old, &item.from.to_string_lossy());
            }
        }
        let mut failed = false;
        for ((item, to), error) in places.iter().zip(&targets).zip(&mut errors)
        {
            if let Some(to) = to
                && item.old != Some(to)
                && let Err(e) = check(root, item, to, &taken, &leaving)
            {
                *error = Some(e);
                failed = true;
            }
        }
        if !failed {
            let places = targets.into_iter().zip(errors);
            return places
                .filter_map(|(to, e)| e.map(Err).or(to.map(Ok)))
                .collect();
        }
    }
}

/// Errors for items that need the same folder.
fn collisions(places: &[Place]) -> Vec<Option<Error>> {
    let mut claims: HashMap<String, Vec<&Path>> = HashMap::new();
    for item in places {
        claims.entry(key(item.path)).or_default().push(item.from);
    }
    let error = |item: &Place| {
        let mut others = claims[&key(item.path)]
            .iter()
            .filter(|from| **from != item.from);
        let other = others.next()?.display();
        let more = match others.count() {
            0 => String::new(),
            n => format!(" and {n} more"),
        };
        let path = item.path.display();
        Some(Error::invalid(
            item.from,
            format!("would be at {path}, and so would {other}{more}"),
        ))
    };
    places.iter().map(error).collect()
}

/// Checks that an item can move, and that nothing will be at `to`.
fn check(
    root: &Path,
    item: &Place,
    to: &Path,
    taken: &Taken,
    leaving: &Folders,
) -> Result<()> {
    if let Some(other) = taken.by(to) {
        return Err(Error::invalid(
            item.from,
            format!(
                "would be at {}, which is still taken by {other}",
                to.display()
            ),
        ));
    }
    if let Some(old) = item.old {
        check_above(root, &old.join("x"))?;
    }
    // What is in a folder that moves goes with it.
    if leaving.moves_with(to) {
        return Ok(());
    }
    check_above(root, to)?;
    if leaving.at(to) == Some(Left::Others) {
        return Err(Error::invalid(
            to,
            "is still needed by the files from others in it, although its item \
             is removed, so move or delete those",
        ));
    }
    match exists(&root.join(to))? && !leaving.can_empty(to)? {
        true => Err(in_the_way(to)),
        false => Ok(()),
    }
}

/// The folders of items that stay, with where those are from.
#[derive(Default)]
struct Taken {
    at: HashMap<String, String>,
    /// The ones above them.
    above: HashMap<String, String>,
}

impl Taken {
    fn add(&mut self, path: &Path, source: &str) {
        for above in parents(path) {
            let above = self.above.entry(key(above));
            above.or_insert_with(|| source.to_owned());
        }
        self.at.insert(key(path), source.to_owned());
    }

    /// The item that is at `path`, above it, or below.
    fn by(&self, path: &Path) -> Option<&String> {
        let around = path.ancestors();
        let found = around.filter_map(|path| self.at.get(&key(path))).next();
        found.or_else(|| self.above.get(&key(path)))
    }
}

/// What is left of a folder once its item is out of the way.
#[derive(Clone, Copy, PartialEq, Eq)]
enum Left {
    /// All that is in it goes along.
    Nothing,
    /// Only the item's own files are removed, and there are no others.
    Emptied,
    Others,
}

/// Folders that items leave.
struct Folders<'a> {
    root: &'a Path,
    left: HashMap<String, Vec<(&'a Path, Left)>>,
    /// The ones above them.
    above: HashSet<String>,
}

impl<'a> Folders<'a> {
    fn new(
        root: &'a Path,
        moved: impl Iterator<Item = &'a Path>,
        removed: &[Here<'a>],
    ) -> Self {
        let mut folders = Folders {
            root,
            left: HashMap::new(),
            above: HashSet::new(),
        };
        let removed = removed.iter().map(|item| match item.others {
            true => (item.path, Left::Others),
            false => (item.path, Left::Emptied),
        });
        let moved = moved.map(|path| (path, Left::Nothing));
        for (path, left) in moved.chain(removed) {
            let at = folders.left.entry(key(path)).or_default();
            at.push((path, left));
            folders.above.extend(parents(path).map(key));
        }
        folders
    }

    fn at(&self, path: &Path) -> Option<Left> {
        let here = self.root.join(path);
        let mut left = self.left.get(&key(path))?.iter();
        left.find(|(other, _)| same(&here, &self.root.join(other)))
            .map(|(_, left)| *left)
    }

    /// Whether `path` is the folder of an item that moves, or in it.
    fn moves_with(&self, path: &Path) -> bool {
        path.ancestors()
            .any(|path| self.at(path) == Some(Left::Nothing))
    }

    /// Whether a folder is gone afterwards, since only these items are in it.
    fn can_empty(&self, path: &Path) -> Result<bool> {
        if let Some(left) = self.at(path) {
            return Ok(left != Left::Others);
        }
        if !self.above.contains(&key(path)) {
            return Ok(false);
        }
        let dir = self.root.join(path);
        let read = || -> std::io::Result<_> {
            let entries = fs::read_dir(&dir)?.map(|entry| {
                let entry = entry?;
                Ok((entry.file_name(), entry.file_type()?.is_dir()))
            });
            entries.collect::<Result<Vec<_>, _>>()
        };
        for (name, is_dir) in read().map_err(|e| Error::io(&dir, e))? {
            if !is_dir || !self.can_empty(&path.join(name))? {
                return Ok(false);
            }
        }
        Ok(true)
    }
}

/// How the items spell the names of the folders above them.
struct Spelling(HashMap<String, Option<String>>);

impl Spelling {
    fn new<'a>(paths: impl Iterator<Item = &'a Path>) -> Self {
        let mut names = HashMap::new();
        for above in paths.flat_map(parents) {
            let name = spelled(above);
            let known = names.entry(key(above));
            let known = known.or_insert_with(|| Some(name.clone()));
            if known.as_ref() != Some(&name) {
                *known = None;
            }
        }
        Spelling(names)
    }

    /// Whether all items in a folder spell its name like this.
    fn is_shared(&self, path: &Path) -> bool {
        let name = self.0.get(&key(path)).and_then(Option::as_ref);
        name == Some(&spelled(path))
    }
}

fn spelled(path: &Path) -> String {
    let name = path.file_name().unwrap_or_default().to_string_lossy();
    name.nfc().collect()
}

/// The folders above `path` in the library.
fn parents(path: &Path) -> impl Iterator<Item = &Path> {
    let above = path.ancestors().skip(1);
    above.take_while(|path| !path.as_os_str().is_empty())
}

/// The same for all paths that some filesystem doesn't tell apart.
fn key(path: &Path) -> String {
    fold(&path.to_string_lossy())
}
