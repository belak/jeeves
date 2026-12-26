//! Finds out which item of the source is which one here.

use std::collections::{BTreeMap, HashMap, HashSet};
use std::fs;
use std::io::{self, ErrorKind};
use std::path::{Path, PathBuf};

use super::super::config::{DIR, Walked};
use super::super::names::fold;
use super::super::{Error, Library, Result};
use super::content;
use super::doubt::{Read, Reason, shares};
use super::manifest::Manifest;

/// The items here, by the number of their manifest.
pub type Known = BTreeMap<u64, Manifest>;

/// Which item here each one in the source is, and what about the others here.
pub struct Pairs {
    /// In the order of the source's items.
    pub known: Vec<Option<u64>>,
    /// Those that are gone from the source.
    pub gone: Vec<u64>,
    /// Those that could still be in the source.
    pub kept: Vec<(u64, Reason)>,
    /// Whether nothing in the source has any content of the items here, so that
    /// going on could only take them away.
    pub is_other: bool,
}

/// What is left of an item's folder in the source.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Trace {
    Nothing,
    /// The same, but a folder above it is still there, with nothing in it. That
    /// is also how a disk looks that isn't mounted.
    EmptyAbove(PathBuf),
    /// It is there, without being an item.
    Folder,
    /// It is below a folder that can't be read.
    Hidden,
}

/// An item is the one with exactly the same content. If several could be meant,
/// only their folders in the source can tell. Otherwise it is the one that was
/// made from its folder, whatever is in there by now.
pub fn pair(
    source: &Library,
    walked: &Walked,
    read: &[Read],
    known: &Known,
) -> Result<Pairs> {
    let at = by_folder(source, walked, known)?;
    let mut there = HashMap::new();
    for (i, id) in at.iter().enumerate() {
        there.extend(id.map(|id| (id, i)));
    }
    let contents = known.iter().map(|(id, item)| (*id, content(item)));
    let contents: BTreeMap<u64, Vec<String>> = contents.collect();

    let mut pairs = Pairs {
        known: vec![None; read.len()],
        gone: Vec::new(),
        kept: Vec::new(),
        is_other: false,
    };
    // Those that can be another item than the one in their folder, and why they
    // are kept if they aren't.
    let mut left = BTreeMap::new();
    let mut is_unsure = false;
    // What those hold that aren't among them, because of an error.
    let mut held = HashSet::new();
    for (id, manifest) in known {
        if let Some(i) = there.get(id) {
            let Read { wanted, content } = &read[*i];
            // One with an error is still the item that it was, unless it surely
            // holds something else.
            is_unsure |= content.is_none();
            let mut own = contents[id].iter();
            if wanted.is_ok()
                || content
                    .as_ref()
                    .is_some_and(|all| own.any(|hash| !all.contains(hash)))
            {
                left.insert(*id, None);
            } else {
                held.insert(&contents[id][..]);
            }
            continue;
        }
        match trace(source, walked, Path::new(&manifest.source))? {
            Trace::Hidden => {}
            Trace::Folder => pairs.kept.push((*id, Reason::Folder)),
            Trace::Nothing => {
                left.insert(*id, None);
            }
            Trace::EmptyAbove(dir) => {
                left.insert(*id, Some(Reason::EmptyAbove(dir)));
            }
        }
    }

    // Items on both sides, by content.
    type Same = (Vec<usize>, Vec<u64>);
    let mut same: HashMap<&[String], Same> = HashMap::new();
    for id in left.keys() {
        same.entry(&contents[id]).or_default().1.push(*id);
    }
    for (i, read) in read.iter().enumerate() {
        if let (Ok(_), Some(all)) = (&read.wanted, &read.content)
            && let Some((items, _)) = same.get_mut(&all[..])
        {
            items.push(i);
        }
    }
    for (mut items, mut ids) in same.into_values() {
        items.retain(|i| match at[*i] {
            Some(id) if ids.contains(&id) => {
                ids.retain(|other| *other != id);
                pairs.known[*i] = Some(id);
                false
            }
            _ => true,
        });
        if let ([i], [id]) = (&items[..], &ids[..]) {
            pairs.known[*i] = Some(*id);
        }
    }
    for id in pairs.known.iter().flatten() {
        left.remove(id);
    }
    // Other content in the same folder is still the same item, unless it is
    // exactly that of one whose folder an item with an error has by now.
    let mut replaces = false;
    for (i, read) in read.iter().enumerate() {
        if let (Ok(_), Some(all)) = (&read.wanted, &read.content)
            && let (Some(id), None) = (at[i], pairs.known[i])
            && !held.contains(&all[..])
            && left.remove(&id).is_some()
        {
            pairs.known[i] = Some(id);
            replaces |= !shares(&contents[&id], all);
        }
    }
    for (id, reason) in left {
        let holder = there.get(&id).map(|i| &read[*i].wanted);
        match (reason, holder) {
            (Some(reason), _) => pairs.kept.push((id, reason)),
            // The item in its folder has an error, which is reported.
            (None, Some(Err(_))) => {}
            (None, _) => pairs.gone.push(id),
        }
    }
    let all: HashSet<_> = contents.values().flatten().collect();
    let mut found = read.iter().flat_map(|read| read.content.iter().flatten());
    pairs.is_other = (replaces || !pairs.gone.is_empty())
        && !is_unsure
        && !found.any(|hash| all.contains(hash));
    Ok(pairs)
}

/// The item here that was made from the folder of each one in the source. That
/// can be spelled in another way by now.
fn by_folder(
    source: &Library,
    walked: &Walked,
    known: &Known,
) -> Result<Vec<Option<u64>>> {
    let folders = known.iter().map(|(id, m)| (Path::new(&m.source), *id));
    let folders: HashMap<_, _> = folders.collect();
    let mut at: Vec<_> = walked
        .items
        .iter()
        .map(|item| folders.get(&**item).copied())
        .collect();
    let taken: HashSet<_> = at.iter().flatten().copied().collect();
    let mut other: HashMap<_, Vec<_>> = HashMap::new();
    for (path, id) in folders {
        if !taken.contains(&id) {
            let key = fold(&path.to_string_lossy());
            other.entry(key).or_default().push((path, id));
        }
    }
    let mut spelled: HashMap<_, Vec<_>> = HashMap::new();
    for (i, item) in walked.items.iter().enumerate() {
        if at[i].is_none() {
            let key = fold(&item.to_string_lossy());
            spelled.entry(key).or_default().push(i);
        }
    }
    for (key, items) in spelled {
        if let ([i], Some([(path, id)])) =
            (&items[..], other.get(&key).map(|ids| &ids[..]))
        {
            let (old, new) = (source.root.join(path), &walked.items[*i]);
            if super::files::same(&old, &source.root.join(new))
                || matches!(
                    trace(source, walked, path)?,
                    Trace::Nothing | Trace::EmptyAbove(_)
                )
            {
                at[*i] = Some(*id);
            }
        }
    }
    Ok(at)
}

/// Finds out what is left of an item's folder in the source. One that is only
/// there to hold other items doesn't count, and in a synced library, neither does
/// one without media. `sync` leaves those there, if they hold files of the user.
pub fn trace(source: &Library, walked: &Walked, item: &Path) -> Result<Trace> {
    if walked.is_hidden(item) {
        return Ok(Trace::Hidden);
    }
    let dir = source.root.join(item);
    let holds = |other: &PathBuf| other != item && other.starts_with(item);
    let read = || {
        if source.sync_from.is_some() {
            return Ok(match has_media(source, walked, item)? {
                true => Trace::Folder,
                false => Trace::Nothing,
            });
        }
        for entry in fs::read_dir(&dir)? {
            let entry = entry?;
            let name = entry.file_name();
            let hidden = name.as_encoded_bytes().starts_with(b".");
            if name == DIR || !hidden && !entry.file_type()?.is_dir() {
                return Ok(Trace::Folder);
            }
        }
        Ok(match walked.items.iter().any(holds) {
            true => Trace::Nothing,
            false => Trace::Folder,
        })
    };
    match is_dir(&dir)? {
        Some(true) => return read().map_err(|e| Error::io(&dir, e)),
        Some(false) => return Ok(Trace::Folder),
        None => {}
    }
    // The first folder above that is there. The root always holds something.
    let above = item.ancestors().skip(1);
    for above in above.take_while(|above| !above.as_os_str().is_empty()) {
        let dir = source.root.join(above);
        let is_empty = || {
            for entry in fs::read_dir(&dir)? {
                let name = entry?.file_name();
                if !name.as_encoded_bytes().starts_with(b".") {
                    return Ok(false);
                }
            }
            Ok(true)
        };
        let is_empty = match is_dir(&dir)? {
            None => continue,
            Some(true) => is_empty().map_err(|e| Error::io(&dir, e))?,
            // Such as a link to a disk.
            Some(false) => true,
        };
        if is_empty {
            return Ok(Trace::EmptyAbove(above.to_owned()));
        }
        break;
    }
    Ok(Trace::Nothing)
}

/// Whether there could be media at any depth in a folder of a synced library, apart
/// from other items. It can be from an item whose manifest was lost.
fn has_media(
    source: &Library,
    walked: &Walked,
    dir: &Path,
) -> io::Result<bool> {
    let entries = match fs::read_dir(source.root.join(dir)) {
        Err(e) if e.kind() == ErrorKind::PermissionDenied => return Ok(true),
        entries => entries?,
    };
    for entry in entries {
        let entry = entry?;
        let (name, kind) = (entry.file_name(), entry.file_type()?);
        let below = dir.join(&name);
        let found = if kind.is_dir() {
            let is_item = walked.items.binary_search(&below).is_ok();
            name == DIR || !is_item && has_media(source, walked, &below)?
        } else {
            // A link can lead to anything.
            kind.is_symlink() || source.kind.is_media(&name.to_string_lossy())
        };
        if found {
            return Ok(true);
        }
    }
    Ok(false)
}

/// Whether a folder is at `path`, or `None` if nothing is.
fn is_dir(path: &Path) -> Result<Option<bool>> {
    match fs::symlink_metadata(path) {
        Ok(meta) => Ok(Some(meta.is_dir())),
        Err(e)
            if matches!(
                e.kind(),
                ErrorKind::NotFound | ErrorKind::NotADirectory
            ) =>
        {
            Ok(None)
        }
        Err(e) => Err(Error::io(path, e)),
    }
}
