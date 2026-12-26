//! Compares a synced library without changing it, or keeping others waiting.

use std::path::{Path, PathBuf};

use super::super::apply::Guard;
use super::super::config::FindKind;
use super::super::files::Stat;
use super::super::{Error, Library, Result, in_parallel};
use super::manifest;
use super::revision::Revision;
use super::source::is_there;
use super::{
    Claim, Lost, Present, Problem, Sync, check_above, find_interrupted,
    is_incomplete, replace, synced_from,
};

/// What `status` finds in a synced library.
pub struct Look<'a> {
    /// The folders of the items here.
    pub items: Vec<PathBuf>,
    /// Those whose changes were interrupted.
    pub interrupted: Vec<PathBuf>,
    /// What is wrong with those that can't be finished.
    pub errors: Vec<Error>,
    /// Whether the last sync didn't get to its end.
    pub is_incomplete: bool,
    pub lost: Lost,
    pub compared: Compared<'a>,
}

pub enum Compared<'a> {
    /// What `sync` would do.
    Source(Box<Sync<'a>>),
    /// Only the files that are here could be checked.
    Manifests {
        /// Why, unless the source just isn't there.
        error: Option<Error>,
        edits: Vec<Edits>,
        errors: Vec<Problem>,
    },
}

/// What was done to the files of an item here.
pub struct Edits {
    pub path: PathBuf,
    pub edited: Vec<String>,
    pub deleted: Vec<String>,
}

/// Compares the library with its source, or with its own manifests without that.
/// Those are only read for items that `covers` returns true for.
pub fn look<'a>(
    library: &'a Library,
    covers: &dyn Fn(&Path) -> bool,
    find_kind: FindKind,
) -> Result<Look<'a>> {
    let from = synced_from(library)?;
    let root = &library.root;
    // Only held while reading what is quick to read, since hashing files can
    // take long. What it is based on is compared at the end instead.
    let reading = hold(root)?;
    let before = stamp(root)?;
    let (interrupted, errors) = find_interrupted(library)?;
    let is_incomplete = is_incomplete(root)?;
    let present = Present::load(library)?;
    drop(reading);
    let known = present.known.values();
    let items = known.map(|manifest| manifest.item.path.clone()).collect();
    let check = |error| {
        let (edits, errors) = check_files(library, &present, covers)?;
        Ok(Compared::Manifests {
            error,
            edits,
            errors,
        })
    };
    let compare = || {
        if !is_there(from) {
            return check(None);
        }
        let claim = Claim {
            library,
            from,
            finished: Vec::new(),
            interrupted: Vec::new(),
            errors: Vec::new(),
            dry_run: true,
            present: Some(present.clone()),
            guard: None,
        };
        match Sync::plan(claim, None, find_kind) {
            Ok(sync) => Ok(Compared::Source(Box::new(sync))),
            Err(e) => check(Some(e)),
        }
    };
    let compared = compare();
    let _reading = hold(root)?;
    if stamp(root)? != before {
        return Err(Error::invalid(
            root,
            "was synced in the meantime, so run it again",
        ));
    }
    Ok(Look {
        items,
        interrupted,
        errors,
        is_incomplete,
        lost: present.lost,
        compared: compared?,
    })
}

fn hold(root: &Path) -> Result<Guard> {
    Guard::try_share(root)?.ok_or_else(|| {
        Error::invalid(
            root,
            "`sync` is running here, so try again when that is done",
        )
    })
}

/// What changes whenever `sync` changes something.
#[derive(PartialEq)]
struct Stamp {
    manifests: Vec<(u64, Stat)>,
    interrupted: Vec<u64>,
}

fn stamp(root: &Path) -> Result<Stamp> {
    let ids = manifest::list(root)?.into_iter();
    let stats = ids.map(|id| Ok((id, Stat::of(&manifest::path(root, id))?)));
    Ok(Stamp {
        manifests: stats.collect::<Result<_>>()?,
        interrupted: replace::list(root)?,
    })
}

/// Looks for changes to the files that are here.
fn check_files(
    library: &Library,
    present: &Present,
    covers: &dyn Fn(&Path) -> bool,
) -> Result<(Vec<Edits>, Vec<Problem>)> {
    let root = &library.root;
    let known = present.known.iter().filter(|(id, manifest)| {
        !present.interrupted.contains(id) && covers(&manifest.item.path)
    });
    let mut known: Vec<_> = known.collect();
    known.sort_by_key(|(_, manifest)| &manifest.item.path);
    let what = format!("reading {}", root.display());
    let found = in_parallel(&what, known.len(), |i| {
        let (id, manifest) = known[i];
        let path = &manifest.item.path;
        let read = || {
            check_above(root, &path.join("x"))?;
            Ok(Revision::gone(library, *id, manifest)?.edits())
        };
        Ok(read().map_err(|error| Problem {
            path: Some(path.clone()),
            error,
        }))
    })?;
    let (mut edits, mut errors) = (Vec::new(), Vec::new());
    for ((_, manifest), found) in known.into_iter().zip(found) {
        match found {
            Ok((edited, deleted)) => {
                if !edited.is_empty() || !deleted.is_empty() {
                    let path = manifest.item.path.clone();
                    edits.push(Edits {
                        path,
                        edited,
                        deleted,
                    });
                }
            }
            Err(problem) => errors.push(problem),
        }
    }
    Ok((edits, errors))
}
