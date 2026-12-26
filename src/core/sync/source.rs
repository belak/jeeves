//! Reads the library that a synced one is a copy of, which can be a synced one
//! too. Then its manifests say what its items are, and not where it got them.

use std::collections::{BTreeMap, BTreeSet};
use std::io::ErrorKind;
use std::path::{Path, PathBuf};

use super::super::apply::Guard;
use super::super::config::{FindKind, NameOverrides, Walked, library_path};
use super::super::files::{Stat, check_readable, exists, staging};
use super::super::plan::plan_now;
use super::super::{
    Cache, ContentHash, Error, Item, Library, NewFile, Result, Settings,
};
use super::doubt::{self, Failed};
use super::manifest::{COPY, Manifest};
use super::revision::{is_same, mark};
use super::{Original, Present, content, is_incomplete, walk};

pub struct Upstream {
    pub library: Library,
    /// What its manifests say, by the folder of each item, if it is a synced
    /// library.
    manifests: Option<BTreeMap<PathBuf, Manifest>>,
    /// The items that a synced library couldn't get itself.
    pub failed: Vec<Failed>,
    /// Some of its media files, to find out whether it can still be read.
    samples: Vec<PathBuf>,
}

/// An item in the source, before it is fitted to the library here.
pub struct Listed {
    pub item: Item,
    pub names: NameOverrides,
    /// In the order of the item's files.
    pub files: Vec<Original>,
    /// The names of other files in its folder.
    pub others: Vec<String>,
    /// Files that `fix` would add to it.
    pub new: Vec<NewFile>,
    /// The `[normalize]` settings in effect there.
    pub settings: Settings,
}

/// How many files are tried before a library counts as gone.
const SAMPLES: usize = 5;

/// Whether a library can be read at `from` now. A folder without one is also how
/// a disk looks that isn't mounted.
pub fn is_there(from: &Path) -> bool {
    library_path(from).is_file()
}

impl Upstream {
    /// Opens the library to sync from. Its items are only known after `load`.
    pub fn open(
        library: &Library,
        from: &Path,
        find_kind: FindKind,
    ) -> Result<Self> {
        if !exists(from)? {
            return Err(Error::invalid(
                from,
                "the library to sync from isn't there, so mount it, or use \
                 --from if it is somewhere else",
            ));
        }
        Ok(Upstream {
            library: library.open_source(from, find_kind)?,
            manifests: None,
            failed: Vec::new(),
            samples: Vec::new(),
        })
    }

    /// Whether its disk still works. For a while after a disk was unplugged,
    /// what the system remembers looks as if it was there.
    pub fn is_readable(&self) -> bool {
        let works = |path: &PathBuf| match check_readable(path) {
            Ok(()) => true,
            // Only that file changed.
            Err(e) => matches!(
                e.kind(),
                ErrorKind::NotFound | ErrorKind::PermissionDenied
            ),
        };
        // Some filesystems remember a small file along with its folder.
        check_readable(&library_path(&self.library.root)).is_ok()
            && (self.samples.is_empty() || self.samples.iter().any(works))
    }

    /// Picks a few of these files for `is_readable`, far from each other, since
    /// a single one can be on a bad part of the disk.
    pub fn sample(&mut self, files: Vec<&PathBuf>) {
        let step = files.len().div_ceil(SAMPLES).max(1);
        self.samples = files.into_iter().step_by(step).cloned().collect();
    }

    /// The error for a source that isn't readable.
    pub fn gone(&self, problem: &str) -> Error {
        let root = &self.library.root;
        let first = self.samples.first();
        // All that is wrong can be the only files that it has.
        match first.filter(|_| check_readable(&library_path(root)).is_ok()) {
            Some(first) => {
                let first = first.strip_prefix(root).unwrap_or(first).display();
                let tried = self.samples.len();
                Error::invalid(
                    root,
                    format!("{problem} (tried {tried} of its files: {first})"),
                )
            }
            None => Error::invalid(root, problem),
        }
    }

    /// Keeps `sync` from changing the source until dropped. Items of an ordinary
    /// library are locked one by one instead, with `share`.
    pub fn hold(&self) -> Result<Option<Guard>> {
        if self.library.sync_from.is_none() {
            return Ok(None);
        }
        let root = &self.library.root;
        match Guard::try_share(root)? {
            Some(guard) => Ok(Some(guard)),
            None => Err(Error::invalid(
                root,
                "is being synced itself, so try again when that is done",
            )),
        }
    }

    /// Reads the manifests of a synced library, which has to be held. One that is
    /// only half done looks like one that lost items, so it is refused.
    pub fn load(&mut self) -> Result<()> {
        if self.library.sync_from.is_none() {
            return Ok(());
        }
        let root = &self.library.root;
        let present = Present::load(&self.library)?;
        if is_incomplete(root)?
            || exists(&staging(root))?
            || !present.interrupted.is_empty()
        {
            return Err(Error::invalid(
                root,
                "its own last sync was interrupted, so run `jeeves sync` there \
                 first",
            ));
        }
        // A failing disk can lose files without an error.
        let lost = &present.lost.items;
        let problem = match lost.first().map(|one| one.path.display()) {
            _ if present.lost.is_unsure => {
                "its .jeeves/failed.toml is missing or damaged, so nobody knows \
                 whether it lost any items"
                    .into()
            }
            Some(first) if lost.len() == 1 => {
                format!("the manifest of {first} is gone")
            }
            Some(first) => format!(
                "{} of its manifests are gone, such as that of {first}",
                lost.len()
            ),
            None => String::new(),
        };
        if !problem.is_empty() {
            return Err(Error::invalid(
                root,
                format!(
                    "{problem}. If its disk is fine, run `jeeves sync` there \
                     first, without --yes, so that it can ask about what it \
                     can't make again"
                ),
            ));
        }
        let notes = doubt::load(root)?.unwrap_or_default();
        let mut manifests = BTreeMap::new();
        for manifest in present.known.into_values() {
            let path = manifest.item.path.clone();
            if manifests.insert(path.clone(), manifest).is_some() {
                let path = path.display();
                return Err(Error::invalid(
                    root,
                    format!("two of its manifests are for {path}"),
                ));
            }
        }
        self.manifests = Some(manifests);
        self.failed = notes.failed;
        Ok(())
    }

    /// Finds the items, and other libraries among them. In a synced library, only
    /// what is in a manifest is one.
    pub fn walk(&self, library: &Library) -> Result<(Walked, Vec<PathBuf>)> {
        let (mut walked, skipped) = walk(library, &self.library)?;
        if let Some(manifests) = &self.manifests {
            walked.items = manifests.keys().cloned().collect();
            walked.nested.clear();
            walked.unlocked.clear();
            // What a converted file was made from can't be told from it.
            walked.stray.clear();
        }
        Ok((walked, skipped))
    }

    /// Keeps `fix` away from an item while it is read.
    pub fn share(&self, item: &Path) -> Result<Option<Guard>> {
        match self.manifests {
            // All of it is held.
            Some(_) => Ok(None),
            None => Guard::share(&self.library.root.join(item)).map(Some),
        }
    }

    /// Reads an item, as `fix` would leave it, or as it was synced.
    pub fn read(&self, cache: &Cache, item: &Path) -> Result<Listed> {
        let Some(manifests) = &self.manifests else {
            let plan = plan_now(&self.library, cache, item)?;
            let files = plan.files.into_iter().map(|found| Original {
                path: found.path,
                expected: found.stat.size,
                stat: found.stat,
                source: found.hash.clone(),
                hash: found.hash,
                made: COPY.into(),
                encoder: None,
                converts: false,
            });
            return Ok(Listed {
                item: plan.desired,
                names: plan.names,
                files: files.collect(),
                others: plan.others,
                new: plan.new,
                settings: plan.settings,
            });
        };
        let manifest = manifests
            .get(item)
            .ok_or_else(|| Error::Changed(item.to_owned()))?;
        self.check_files(manifest)?;
        let dir = self.library.root.join(item);
        let mut files = Vec::new();
        for (file, made) in manifest.item.files.iter().zip(&manifest.files) {
            let path = dir.join(&file.name);
            let stat = Stat::of(&path)?;
            files.push(Original {
                expected: stat.size,
                stat,
                path,
                hash: made.hash.clone(),
                // As if it was made from there, so that nothing is copied again
                // only because the same was converted again.
                source: made.source.clone(),
                made: made.made.clone(),
                encoder: made.encoder.clone(),
                converts: false,
            });
        }
        Ok(Listed {
            item: manifest.item.clone(),
            names: manifest.names.clone(),
            files,
            others: manifest.added.iter().map(|a| a.name.clone()).collect(),
            new: Vec::new(),
            settings: self.library.kind.schema().settings(&[]),
        })
    }

    /// Checks that the files of a synced item are those that its manifest
    /// describes.
    fn check_files(&self, manifest: &Manifest) -> Result<()> {
        let dir = self.library.root.join(&manifest.item.path);
        let files = manifest.item.files.iter().zip(&manifest.files);
        let files = files
            .map(|(file, made)| (&file.name, (made.size, made.modified)))
            .chain(
                manifest
                    .added
                    .iter()
                    .map(|added| (&added.name, (added.size, added.modified))),
            );
        let (mut missing, mut changed) = (Vec::new(), Vec::new());
        for (name, expected) in files {
            let path = dir.join(name);
            match mark(&path) {
                Ok(Some(mark)) if is_same(&path, &mark, &expected) => {}
                Ok(None) => missing.push(&name[..]),
                Ok(_) | Err(Error::Invalid { .. }) => changed.push(&name[..]),
                Err(e) => return Err(e),
            }
        }
        let mut problems = Vec::new();
        for (names, what) in [(missing, "missing"), (changed, "changed")] {
            if !names.is_empty() {
                problems.push(format!("{what}: {}", names.join(", ")));
            }
        }
        if problems.is_empty() {
            return Ok(());
        }
        Err(Error::invalid(
            &manifest.item.path,
            format!(
                "isn't as it was synced to {}, so run `jeeves sync` there first \
                 ({})",
                self.library.root.display(),
                problems.join("; ")
            ),
        ))
    }

    /// The content that an item of a synced library was made from, which is known
    /// even if its files are gone.
    pub fn content(&self, item: &Path) -> Option<Vec<String>> {
        self.manifests.as_ref()?.get(item).map(content)
    }

    pub fn is_synced(&self) -> bool {
        self.library.sync_from.is_some()
    }

    /// A copied file that isn't what the source's manifest says, although its
    /// size and time are, which `sync` doesn't notice there either.
    pub fn check_content(
        &self,
        item: &Path,
        path: &Path,
        hash: &ContentHash,
    ) -> Result<()> {
        let kind = self.library.kind;
        if !self.is_synced()
            || kind.hash(path).is_ok_and(|found| found.hash == *hash)
        {
            return Ok(());
        }
        let name = item.join(path.file_name().unwrap_or_default());
        Err(Error::invalid(
            &name,
            format!(
                "is damaged, so delete it, run `jeeves sync` in {}, and then \
                 here again",
                self.library.root.display()
            ),
        ))
    }

    /// Settings of the library here that have no effect with this source.
    pub fn useless(&self, library: &Library) -> Vec<String> {
        let Some(manifests) = &self.manifests else {
            return Vec::new();
        };
        let from = self.library.root.display();
        let mut out = Vec::new();
        if let Some(convert) = &library.convert {
            let made = manifests.values().flat_map(|item| &item.files);
            let made = made.map(|file| &file.made[..]);
            let other: BTreeSet<_> = made
                .filter(|made| made != convert && *made != COPY)
                .collect();
            if !other.is_empty() {
                let other = Vec::from_iter(other).join(" and ");
                out.push(format!(
                    "files that are {other} in {from} stay that, since \
                     converted files aren't converted again to {convert}"
                ));
            }
        }
        for setting in library.kind.sync_settings() {
            let name = setting.name;
            if setting.needs_source
                && library.sync.contains_key(name)
                && !self.library.sync.contains_key(name)
            {
                out.push(format!(
                    "`{name}` has nothing to copy, since it isn't set in {from}"
                ));
            }
        }
        out
    }
}
