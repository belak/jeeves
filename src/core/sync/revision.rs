//! Works out what has to change about an item that was synced before.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::ErrorKind;
use std::path::{Path, PathBuf};

use super::super::apply::{difference, written_fields};
use super::super::diff::{Change, diff};
use super::super::files::{Stat, entries, exists, is_junk, on_fat, same};
use super::super::names::fold;
use super::super::render::size;
use super::super::{
    ContentHash, Data, Error, File, FileHash, Item, Kind, Library, Result,
};
use super::doubt::shares;
use super::manifest::{Added, Made, Manifest};
use super::replace::{Moved, Replacement};
use super::{Steps, Sync, Wanted, check_above, content, in_the_way};

/// An item that is here, and how its files become what they should be.
pub struct Revision {
    /// The number of its manifest.
    pub id: u64,
    old: Manifest,
    /// Its folder here.
    dir: PathBuf,
    /// Its files as they are now, in the manifest's order, and then the files
    /// beside them.
    found: Vec<Found>,
    beside: Vec<Found>,
    /// Where each of the wanted files comes from.
    pub uses: Vec<Use>,
    /// Which of the wanted files beside them have to be written.
    pub fresh: Vec<bool>,
}

/// How to get a file, with the place in the old manifest of the one to use.
#[derive(Clone, Copy, PartialEq, Eq)]
pub enum Use {
    /// It is right, except that it can need another name.
    Keep(usize),
    /// Only what it says about itself is wrong.
    Tag(usize),
    /// It is copied or converted from the source.
    Build,
}

struct Found {
    /// Its size and time, unless it was deleted.
    mark: Option<Mark>,
    /// Whether the size or time isn't the one in the manifest.
    touched: bool,
    /// Whether someone changed what it holds.
    edited: bool,
    /// Whether it still has the content that was synced.
    sound: bool,
}

/// The size and time of a file.
pub type Mark = (u64, (i64, i64));

impl Found {
    fn at(path: &Path, expected: Mark) -> Result<Self> {
        let mark = mark(path)?;
        let touched = mark.is_some_and(|mark| !is_same(path, &mark, &expected));
        Ok(Found {
            mark,
            touched,
            edited: false,
            sound: mark.is_some(),
        })
    }

    /// Looks at one of the item's files. Only reading it can tell whether one
    /// with another size or time was edited.
    fn file(
        kind: &dyn Kind,
        item: &Item,
        file: &File,
        made: &Made,
        path: &Path,
    ) -> Result<Self> {
        let mut found = Self::at(path, (made.size, made.modified))?;
        if !found.touched {
            return Ok(found);
        }
        // One that can't be opened isn't taken for a damaged one.
        fs::File::open(path).map_err(|e| Error::io(path, e))?;
        found.sound = is_sound(kind, made, path)?;
        found.edited = !found.sound
            || differs(kind, item, file, &made.hash, path)?.is_some();
        Ok(found)
    }

    fn beside(added: &Added, path: &Path) -> Result<Self> {
        let mut found = Self::at(path, (added.size, added.modified))?;
        if found.touched {
            let bytes = fs::read(path).map_err(|e| Error::io(path, e))?;
            found.edited = Data::hash(&bytes) != added.hash;
            found.sound = !found.edited;
        }
        Ok(found)
    }
}

/// Whether a file that was touched can be read and has the content it was made
/// with, all of which is checked.
fn is_sound(kind: &dyn Kind, made: &Made, path: &Path) -> Result<bool> {
    let hash = match kind.read_synced(path).map(|data| data.hash) {
        // The file only says so, whatever the rest of it is.
        Ok(FileHash::Quick(hash)) => {
            if hash == made.hash
                && let Some(source) = kind.source()
                && let Some(_) =
                    source.verify(path).map_err(|e| e.within(path))?
            {
                return Ok(false);
            }
            Ok(hash)
        }
        Ok(_) => kind.hash(path).map(|hashed| hashed.hash),
        Err(e) => Err(e),
    };
    Ok(hash.is_ok_and(|hash| hash == made.hash))
}

/// The first thing in a file here that isn't as in the item.
pub fn differs(
    kind: &dyn Kind,
    item: &Item,
    file: &File,
    hash: &ContentHash,
    path: &Path,
) -> Result<Option<String>> {
    let data = kind.read_synced(path)?;
    difference(kind, item, file, hash, path, data)
}

/// Returns `None` if nothing is at `path`.
pub fn mark(path: &Path) -> Result<Option<Mark>> {
    if !exists(path)? {
        return Ok(None);
    }
    let stat = Stat::of(path)?;
    Ok(Some((stat.size, stat.modified)))
}

/// Whether the file at `path`, which had this size and time, can still be the
/// same. On FAT and exFAT its time can have been rounded since, to steps of up to
/// 2 seconds.
pub fn is_same(path: &Path, now: &Mark, was: &Mark) -> bool {
    now == was || is_close(now, was) && on_fat(path)
}

fn is_close(now: &Mark, was: &Mark) -> bool {
    let nanos = |(s, n): (i64, i64)| i128::from(s) * 1_000_000_000 + n as i128;
    let apart = (nanos(now.1) - nanos(was.1)).abs();
    now.0 == was.0 && apart <= 2_000_000_000
}

impl Revision {
    pub fn new(
        sync: &Sync,
        wanted: &Wanted,
        id: u64,
        old: &Manifest,
    ) -> Result<Self> {
        let kind = sync.library.kind;
        let mut revision = Self::gone(sync.library, id, old)?;
        let (dir, found) = (&revision.dir, &mut revision.found);
        // A file keeps its copy, or gets one with the same content that no
        // other needs, as when two of them swapped keys.
        let mut taken = vec![false; found.len()];
        let mut picks = vec![None; wanted.files.len()];
        for same_key in [true, false] {
            for (n, original) in wanted.files.iter().enumerate() {
                if picks[n].is_some() {
                    continue;
                }
                let key = &wanted.item.files[n].key;
                picks[n] = (0..found.len()).find(|&i| {
                    !taken[i]
                        && found[i].sound
                        && (!same_key || old.item.files[i].key == *key)
                        && old.files[i].source == original.source
                        && old.files[i].made == original.made
                });
                if let Some(i) = picks[n] {
                    taken[i] = true;
                }
            }
        }
        let mut uses = Vec::new();
        for (file, pick) in wanted.item.files.iter().zip(picks) {
            let Some(i) = pick else {
                uses.push(Use::Build);
                continue;
            };
            let (before, made) = (&old.item.files[i], &old.files[i]);
            let differs = if found[i].touched {
                let path = dir.join(&before.name);
                differs(kind, &wanted.item, file, &made.hash, &path)?.is_some()
            } else {
                before.extra != file.extra
                    || written_fields(kind, &old.item, before)
                        != written_fields(kind, &wanted.item, file)
            };
            // An edit can be what the source says by now.
            found[i].edited &= differs;
            uses.push(match differs {
                true => Use::Tag(i),
                false => Use::Keep(i),
            });
        }
        let fresh = wanted.added.iter().map(|new| {
            let mut had = old.added.iter().zip(&revision.beside);
            !had.any(|(added, found)| {
                found.sound
                    && (&added.name, &added.hash) == (&new.name, &new.data.hash)
            })
        });
        revision.fresh = fresh.collect();
        revision.uses = uses;
        Ok(revision)
    }

    /// An item that is gone from the source, so that none of its files are
    /// used.
    pub fn gone(library: &Library, id: u64, old: &Manifest) -> Result<Self> {
        let dir = library.root.join(&old.item.path);
        let mut found = Vec::new();
        for (file, made) in old.item.files.iter().zip(&old.files) {
            let path = dir.join(&file.name);
            found.push(Found::file(
                library.kind,
                &old.item,
                file,
                made,
                &path,
            )?);
        }
        let mut beside = Vec::new();
        for added in &old.added {
            beside.push(Found::beside(added, &dir.join(&added.name))?);
        }
        Ok(Revision {
            id,
            old: old.clone(),
            dir,
            found,
            beside,
            uses: Vec::new(),
            fresh: Vec::new(),
        })
    }

    pub fn manifest(&self) -> &Manifest {
        &self.old
    }

    /// The content that it was made from, but that isn't in the source's item any
    /// more.
    pub fn lost(&self, wanted: &Wanted) -> Vec<String> {
        let mut lost = content(&self.old);
        let now = wanted.content();
        lost.retain(|hash| !now.contains(hash));
        lost
    }

    /// Whether that is everything.
    pub fn gives_up(&self, wanted: &Wanted) -> bool {
        !shares(&content(&self.old), &wanted.content())
    }

    /// Follows the item after its folder moved, or that of its source.
    pub fn relocate(&mut self, root: &Path, path: &Path, source: &str) {
        self.dir = root.join(path);
        self.old.item.path = path.to_owned();
        self.old.source = source.to_owned();
    }

    /// Takes all of the item's files away.
    pub fn removal(&self) -> Replacement {
        let files = self.here().map(|(_, name, mark)| (name, mark));
        let files = files.chain(self.here_beside());
        let files = files.map(|(name, mark)| Moved {
            from: name.to_owned(),
            to: None,
            mark,
        });
        Replacement::removal(files.collect())
    }

    /// What else is in the item's folder, apart from junk.
    pub fn others(&self) -> Result<Vec<String>> {
        let entries = match entries(&self.dir) {
            Err(e) if e.kind() == ErrorKind::NotFound => return Ok(Vec::new()),
            entries => entries.map_err(|e| Error::io(&self.dir, e))?,
        };
        let mut others = Vec::new();
        for entry in entries {
            let name = entry.name.to_string_lossy().into_owned();
            if is_junk(&name) {
                continue;
            }
            let own = |own: &str| {
                fold(own) == fold(&name)
                    && same(&self.dir.join(own), &self.dir.join(&entry.name))
            };
            if !self.all().any(|(name, _)| own(name)) {
                others.push(name);
            }
        }
        others.sort();
        Ok(others)
    }

    /// Adds what is lost with an item that is removed to the review.
    pub fn describe_removal<'a>(&'a self, steps: &mut Steps<'a>) {
        steps.is_removed = true;
        for (name, found) in self.all() {
            if found.mark.is_some() {
                steps.removed.push(name);
            }
            if found.edited {
                steps.edited.push(name);
            }
        }
    }

    /// The names of the files that were edited, and of those that are gone.
    pub fn edits(&self) -> (Vec<String>, Vec<String>) {
        let names = |which: fn(&Found) -> bool| {
            let all = self.all().filter(|(_, found)| which(found));
            all.map(|(name, _)| name.to_owned()).collect()
        };
        (
            names(|found| found.edited),
            names(|found| found.mark.is_none()),
        )
    }

    /// The item's folder in the synced library.
    pub fn folder(&self) -> &Path {
        &self.old.item.path
    }

    /// Whether the files are all as they should be.
    pub fn is_done(&self, wanted: &Wanted) -> bool {
        let files = self.replacement(wanted);
        files.moved.is_empty() && self.written(wanted).is_empty()
    }

    /// The manifest, if only that has to change.
    pub fn record(
        &self,
        sync: &Sync,
        wanted: &Wanted,
    ) -> Result<Option<Manifest>> {
        let made = (0..wanted.files.len()).filter_map(|n| self.kept(n));
        let added =
            (0..wanted.added.len()).filter_map(|k| self.left(wanted, k));
        let (made, added) = (made.collect(), added.collect());
        let new = sync.manifest(wanted, self.folder(), made, added)?;
        Ok((new != self.old).then_some(new))
    }

    /// What the manifest says about a file that isn't written.
    pub fn kept(&self, n: usize) -> Option<Made> {
        let Use::Keep(i) = self.uses[n] else {
            return None;
        };
        let found = &self.found[i];
        let mut made = self.old.files[i].clone();
        if found.touched {
            (made.size, made.modified) = found.mark?;
        }
        Some(made)
    }

    /// The same for a file beside the item's own.
    pub fn left(&self, wanted: &Wanted, k: usize) -> Option<Added> {
        let name = &wanted.added[k].name;
        let mut old = self.old.added.iter().zip(&self.beside);
        let (added, found) =
            old.find(|(added, _)| !self.fresh[k] && added.name == *name)?;
        let mut added = added.clone();
        if found.touched {
            (added.size, added.modified) = found.mark?;
        }
        Some(added)
    }

    /// A file that is here, and what the manifest says about it.
    pub fn copy(&self, i: usize) -> (PathBuf, &Made) {
        (
            self.dir.join(&self.old.item.files[i].name),
            &self.old.files[i],
        )
    }

    /// The names of the files that are written.
    fn written<'a>(&self, wanted: &'a Wanted) -> BTreeSet<&'a str> {
        let files = wanted.item.files.iter().zip(&self.uses);
        let files = files
            .filter(|(_, how)| !matches!(how, Use::Keep(_)))
            .map(|(file, _)| &file.name[..]);
        let added = wanted.added.iter().zip(&self.fresh);
        files
            .chain(added.filter(|(_, new)| **new).map(|(new, _)| &new.name[..]))
            .collect()
    }

    /// What has to happen to the files that are here.
    pub fn replacement(&self, wanted: &Wanted) -> Replacement {
        let written = self.written(wanted);
        let (mut moved, mut replaced) = (Vec::new(), BTreeMap::new());
        let mut leaves = |name: &str, mark| match written.contains(name) {
            true => {
                replaced.insert(name.to_owned(), mark);
            }
            false => moved.push(Moved {
                from: name.to_owned(),
                to: None,
                mark,
            }),
        };
        let mut renamed = Vec::new();
        for (i, name, mark) in self.here() {
            let kept = |how: &Use| *how == Use::Keep(i);
            match self.uses.iter().position(kept) {
                Some(n) => {
                    let to = &wanted.item.files[n].name;
                    if to != name {
                        renamed.push(Moved {
                            from: name.to_owned(),
                            to: Some(to.clone()),
                            mark,
                        });
                    }
                }
                None => leaves(name, mark),
            }
        }
        for (name, mark) in self.here_beside() {
            let mut kept = wanted.added.iter().zip(&self.fresh);
            if !kept.any(|(new, fresh)| !fresh && new.name == name) {
                leaves(name, mark);
            }
        }
        moved.extend(renamed);
        Replacement::new(moved, replaced)
    }

    /// The files that are here, with their places in the old manifest.
    fn here(&self) -> impl Iterator<Item = (usize, &str, Mark)> {
        let files = self.old.item.files.iter().zip(&self.found).enumerate();
        files.filter_map(|(i, (file, found))| {
            Some((i, &file.name[..], found.mark?))
        })
    }

    fn here_beside(&self) -> impl Iterator<Item = (&str, Mark)> {
        let added = self.old.added.iter().zip(&self.beside);
        added.filter_map(|(added, found)| Some((&added.name[..], found.mark?)))
    }

    /// All of the old files, with how they were found.
    fn all(&self) -> impl Iterator<Item = (&str, &Found)> {
        let files = self.old.item.files.iter().map(|file| &file.name[..]);
        let added = self.old.added.iter().map(|added| &added.name[..]);
        let beside = added.zip(&self.beside);
        files.zip(&self.found).chain(beside)
    }

    /// Checks that the files here are still as they were when read.
    pub fn check_unchanged(&self) -> Result<()> {
        for (name, found) in self.all() {
            if mark(&self.dir.join(name))? != found.mark {
                return Err(Error::Changed(self.folder().join(name)));
            }
        }
        Ok(())
    }

    /// Checks that nothing else has a name that a file is going to get.
    pub fn check_free(&self, root: &Path, wanted: &Wanted) -> Result<()> {
        check_above(root, &self.folder().join("x"))?;
        let files = self.replacement(wanted);
        let written = self.written(wanted);
        let new = written
            .iter()
            .filter(|name| !files.replaced.contains_key(**name));
        let renamed = files.moved.iter().filter_map(|file| file.to.as_deref());
        for name in new.copied().chain(renamed) {
            let path = self.dir.join(name);
            let leaves = |from: &str| {
                fold(from) == fold(name) && same(&self.dir.join(from), &path)
            };
            if exists(&path)?
                && !files.moved.iter().any(|file| leaves(&file.from))
            {
                return Err(in_the_way(&self.folder().join(name)));
            }
        }
        Ok(())
    }

    /// The old files whose content is neither used nor made again.
    fn dropped(&self, wanted: &Wanted) -> impl Iterator<Item = usize> {
        let built = wanted.item.files.iter().zip(&self.uses);
        let built: BTreeSet<_> = built
            .filter(|(_, how)| **how == Use::Build)
            .map(|(file, _)| &file.key)
            .collect();
        (0..self.found.len()).filter(move |&i| {
            !self
                .uses
                .iter()
                .any(|how| matches!(how, Use::Keep(n) | Use::Tag(n) if *n == i))
                && !built.contains(&self.old.item.files[i].key)
        })
    }

    /// The old files beside the item's own that nothing replaces.
    fn dropped_beside<'a>(
        &'a self,
        wanted: &'a Wanted,
    ) -> impl Iterator<Item = (usize, &'a str)> {
        let added = self.old.added.iter().enumerate();
        added
            .map(|(i, added)| (i, &added.name[..]))
            .filter(|(_, name)| {
                !wanted.added.iter().any(|new| fold(&new.name) == fold(name))
            })
    }

    /// Adds what is only about files that are here to the review.
    pub fn describe<'a>(&'a self, wanted: &'a Wanted, steps: &mut Steps<'a>) {
        steps.gives_up =
            self.gives_up(wanted).then_some(self.old.item.files.len());
        let removed = self
            .dropped(wanted)
            .filter(|&i| self.found[i].mark.is_some())
            .map(|i| &self.old.item.files[i].name[..]);
        let beside = self
            .dropped_beside(wanted)
            .filter(|(i, _)| self.beside[*i].mark.is_some())
            .map(|(_, name)| name);
        steps.removed = removed.chain(beside).collect();
        for (file, how) in wanted.item.files.iter().zip(&self.uses) {
            let (Use::Keep(i) | Use::Tag(i)) = *how else {
                continue;
            };
            steps.retagged += usize::from(*how == Use::Tag(i));
            let renamed = self.old.item.files[i].name != file.name;
            steps.renamed += usize::from(renamed);
        }
        // Those with a file to replace aren't new.
        let had =
            |name: &str| self.here_beside().any(|(n, _)| fold(n) == fold(name));
        (steps.replaced, steps.added) =
            steps.added.iter().partition(|name| had(name));
        for (name, found) in self.all() {
            if found.edited {
                steps.edited.push(name);
            }
        }
        let gone = self.dropped(wanted).collect::<BTreeSet<_>>();
        let files = self.old.item.files.iter().zip(&self.found).enumerate();
        let files = files
            .filter(|(i, (_, found))| found.mark.is_none() && !gone.contains(i))
            .map(|(_, (file, _))| &file.name[..]);
        let gone: BTreeSet<_> = self.dropped_beside(wanted).collect();
        let added = self.old.added.iter().zip(&self.beside).enumerate();
        let added = added
            .map(|(i, (added, found))| ((i, &added.name[..]), found))
            .filter(|(added, found)| {
                found.mark.is_none() && !gone.contains(added)
            })
            .map(|((_, name), _)| name);
        steps.deleted = files.chain(added).collect();
    }

    /// The changes field by field, apart from edits that are undone.
    pub fn changes(&self, sync: &Sync, wanted: &Wanted) -> Vec<Change> {
        let item = |item: &Item| Item {
            path: self.folder().to_owned(),
            fields: item.fields.clone(),
            files: Vec::new(),
        };
        let (mut before, mut after) =
            (item(&self.old.item), item(&wanted.item));
        let mut files = Vec::new();
        let sized = |bytes| Data::new(Vec::new(), size(bytes));
        for (n, file) in wanted.item.files.iter().enumerate() {
            let same_key = |old: &File| old.key == file.key;
            let old = match self.uses[n] {
                Use::Keep(i) | Use::Tag(i) => Some(i),
                Use::Build => self.old.item.files.iter().position(same_key),
            };
            match old {
                Some(i) => {
                    let mut old = self.old.item.files[i].clone();
                    old.key = file.key.clone();
                    before.files.push(old);
                    after.files.push(file.clone());
                }
                None => files.push(Change::File {
                    name: file.name.clone(),
                    before: None,
                    after: Some(sized(wanted.files[n].stat.size)),
                }),
            }
        }
        let mut changes = diff(sync.library.kind.schema(), &before, &after);
        for i in self.dropped(wanted) {
            files.push(Change::File {
                name: self.old.item.files[i].name.clone(),
                before: Some(sized(self.old.files[i].size)),
                after: None,
            });
        }
        let gone = self.dropped_beside(wanted);
        files.extend(gone.map(|(i, name)| Change::File {
            name: name.to_owned(),
            before: Some(sized(self.old.added[i].size)),
            after: None,
        }));
        let added = wanted.added.iter().zip(&self.fresh);
        for (new, _) in added.filter(|(_, fresh)| **fresh) {
            let old = self.old.added.iter().find(|old| old.name == new.name);
            files.push(Change::File {
                name: new.name.clone(),
                before: old.map(|old| sized(old.size)),
                after: Some(new.data.clone()),
            });
        }
        changes.extend(files);
        changes
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn rounded_times_are_close() {
        let was = (5, (1001, 123_456_789));
        for (now, close) in [
            (was, true),
            ((6, was.1), false),
            // It can be rounded either way.
            ((5, (1000, 0)), true),
            ((5, (1002, 0)), true),
            ((5, (1004, 0)), false),
            ((5, (998, 0)), false),
        ] {
            assert_eq!(is_close(&now, &was), close, "{now:?}");
        }
    }

    /// Temporary folders aren't on FAT.
    #[test]
    fn other_filesystems_dont_round() {
        let dir = tempfile::tempdir().unwrap();
        let was = (5, (1001, 123_456_789));
        assert!(is_same(dir.path(), &was, &was));
        assert!(!is_same(dir.path(), &(5, (1000, 0)), &was));
        assert!(!is_same(dir.path(), &(5, (1001, 120_000_000)), &was));
    }
}
