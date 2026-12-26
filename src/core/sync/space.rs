//! Finds out whether a disk has room for what `sync` writes.

use std::path::{Path, PathBuf};
use std::sync::Mutex;

use super::super::files::free;
use super::super::{Kind, Result, in_parallel};
use super::{Sync, Use, Wanted, lock};

/// What the disk of a synced library has room for, in bytes.
pub struct Space {
    pub free: u64,
    /// About how much is needed at the worst moment, with one item at a time.
    pub needed: u64,
    /// Whether not even what is certain to be written fits.
    pub is_short: bool,
}

/// What an item needs until it is in its place.
#[derive(Default)]
pub struct Need {
    /// About how much is written for it, and the most that is likely.
    about: u64,
    most: u64,
    /// How much its old files take, which are deleted after that.
    frees: u64,
}

impl Need {
    /// `block` is in which steps files take space.
    fn new(wanted: &Wanted, block: u64) -> Self {
        let takes = |size| takes(size, block);
        let mut need = Need::default();
        let mut add = |size, most| {
            need.about += takes(size);
            need.most += takes(most);
        };
        for n in wanted.jobs() {
            match way(wanted, n) {
                Way::Copy(_, size) => add(size, size),
                Way::Convert(size) => add(size, size / 2 * 3),
            }
        }
        for (k, size) in wanted.added_sizes.iter().enumerate() {
            if wanted.is_fresh(k) {
                add(*size, *size);
            }
        }
        if let Some(old) = &wanted.old {
            let files = old.replacement(wanted);
            let gone = files.moved.iter().filter(|file| file.to.is_none());
            let sizes = gone.map(|file| file.mark.0);
            let sizes = sizes.chain(files.replaced.values().map(|mark| mark.0));
            need.frees = sizes.map(takes).sum();
        }
        need
    }
}

/// How a file gets here.
enum Way {
    /// Made from this one, which has this size.
    Copy(PathBuf, u64),
    /// Converted to one of about this size.
    Convert(u64),
}

fn way(wanted: &Wanted, n: usize) -> Way {
    let file = &wanted.files[n];
    if let Some(old) = &wanted.old
        && let Use::Tag(i) = old.uses[n]
    {
        let (path, made) = old.copy(i);
        return Way::Copy(path, made.size);
    }
    match file.converts {
        true => Way::Convert(file.expected),
        false => Way::Copy(file.path.clone(), file.expected),
    }
}

/// How much of what is written for an item is certain. A copy can get other tags
/// and pictures than what it is made from, which may be most of it.
fn least(kind: &dyn Kind, wanted: &Wanted, block: u64) -> u64 {
    let files = wanted.jobs().map(|n| match way(wanted, n) {
        Way::Copy(path, _) => kind.content_size(&path).unwrap_or(0),
        Way::Convert(size) => size / 4,
    });
    let added = wanted.added_sizes.iter().enumerate();
    let added = added.filter(|(k, _)| wanted.is_fresh(*k));
    files
        .chain(added.map(|(_, size)| *size))
        .map(|size| takes(size, block))
        .sum()
}

/// How much space a file of this size takes.
fn takes(size: u64, block: u64) -> u64 {
    size.div_ceil(block) * block
}

/// The most that is needed at once when each item is written, and then frees
/// what it replaces. `freed` is what was removed before.
fn worst(freed: u64, items: impl Iterator<Item = (u64, u64)>) -> u64 {
    let (mut now, mut most) = (-i128::from(freed), 0);
    for (writes, frees) in items {
        now += i128::from(writes);
        most = now.max(most);
        now -= i128::from(frees);
    }
    most.try_into().unwrap_or(u64::MAX)
}

impl Sync<'_> {
    /// What the run needs, or `None` if the disk doesn't say what is free.
    pub fn space(&self) -> Result<Option<Space>> {
        let root = &self.library.root;
        let Some((free, block)) = free(root) else {
            return Ok(None);
        };
        let needs = self.needs(block);
        let order = self.order(&needs);
        let removed = self.removals.iter();
        let removed = removed.flat_map(|item| item.old.removal().moved);
        let freed = removed.map(|file| takes(file.mark.0, block)).sum();
        let most = |writes: &dyn Fn(usize) -> u64| {
            let items = order.iter().map(|i| (writes(*i), needs[*i].frees));
            worst(freed, items)
        };
        let needed = most(&|i| needs[i].about);
        // That takes reading all files, so only if it matters.
        let is_short = needed > free && {
            let what = format!("checking the space in {}", root.display());
            let wanted = &self.wanted;
            let least = in_parallel(&what, wanted.len(), |i| {
                Ok(least(self.library.kind, &wanted[i], block))
            })?;
            most(&|i| least[i]) > free
        };
        Ok(Some(Space {
            free,
            needed,
            is_short,
        }))
    }

    pub(super) fn needs(&self, block: u64) -> Vec<Need> {
        let needs = self.wanted.iter();
        needs.map(|wanted| Need::new(wanted, block)).collect()
    }

    /// The order to do the items in: first those that make room for others.
    pub(super) fn order(&self, needs: &[Need]) -> Vec<usize> {
        let mut order: Vec<_> = (0..needs.len()).collect();
        order.sort_by_key(|i| needs[*i].frees <= needs[*i].about);
        order
    }
}

/// Keeps items from being begun while others may need the space that is left.
#[derive(Default)]
pub struct Room(Mutex<(usize, u64)>);

impl Room {
    /// Takes space for an item, if there is enough. A single one always gets
    /// it, since waiting wouldn't help.
    pub fn take(&self, root: &Path, need: &Need) -> bool {
        self.take_from(need.most, || free(root).map(|(free, _)| free))
    }

    fn take_from(&self, need: u64, free: impl Fn() -> Option<u64>) -> bool {
        let (count, taken) = &mut *lock(&self.0);
        // What the others wrote already is counted twice, to be careful.
        let all = taken.saturating_add(need);
        if *count > 0 && free().is_some_and(|free| all > free) {
            return false;
        }
        (*count, *taken) = (*count + 1, all);
        true
    }

    pub fn give_back(&self, need: &Need) {
        let (count, taken) = &mut *lock(&self.0);
        (*count, *taken) = (*count - 1, taken.saturating_sub(need.most));
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn the_worst_moment_counts() {
        let worst = |freed, items: &[_]| worst(freed, items.iter().copied());
        assert_eq!(worst(0, &[]), 0);
        assert_eq!(worst(0, &[(10, 0), (5, 0)]), 15);
        // Updates only need room for one at a time.
        assert_eq!(worst(0, &[(10, 10), (12, 12), (3, 3)]), 12);
        assert_eq!(worst(0, &[(10, 30), (15, 0)]), 10);
        // Removals come first.
        assert_eq!(worst(8, &[(10, 0), (5, 0)]), 7);
        assert_eq!(worst(20, &[(10, 0), (5, 0)]), 0);
    }

    #[test]
    fn items_wait_for_room() {
        let room = Room::default();
        let need = |most| Need {
            most,
            ..Need::default()
        };
        let take = |n| room.take_from(n, || Some(100));
        assert!(take(60));
        assert!(!take(60));
        assert!(take(40));
        assert!(!take(1));
        room.give_back(&need(60));
        assert!(take(60));
        room.give_back(&need(60));
        room.give_back(&need(40));
        // One that is too large still gets its try, alone.
        assert!(take(200));
        assert!(!take(1));
        room.give_back(&need(200));
        // Without knowing what is free, nothing waits.
        assert!(room.take_from(1000, || None) && room.take_from(9, || None));
    }
}
