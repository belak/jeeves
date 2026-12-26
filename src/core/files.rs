//! Changes to the filesystem that a crash can't leave half done.

use std::collections::BTreeMap;
use std::ffi::{OsStr, OsString};
use std::fs;
use std::io::{self, ErrorKind, Read, Write};
use std::os::fd::{AsFd, OwnedFd};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::thread;
use std::time::Duration;

use rustix::fs::{AtFlags, CWD, Dir, FileType, Mode, OFlags, RenameFlags};
use rustix::io::{Errno, retry_on_intr};

use super::config::DIR;
use super::{Error, Result};

/// What identifies a file's content without reading it. The change time and
/// inode catch a write that put the old modified time back. On FAT and exFAT,
/// where Linux makes them up, they are 0. The modified time is in steps of 2
/// seconds there, since what is finer can get lost at any time.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Stat {
    pub size: u64,
    pub modified: (i64, i64),
    pub changed: (i64, i64),
    pub inode: u64,
}

impl Stat {
    /// Refuses anything but a regular file, so that a link is never replaced
    /// by a copy of what it points to.
    pub fn of(path: &Path) -> Result<Self> {
        let meta =
            fs::symlink_metadata(path).map_err(|e| Error::io(path, e))?;
        if !meta.is_file() {
            return Err(Error::invalid(path, "not a regular file"));
        }
        Ok(Self::new(&meta, is_fat(path, meta.dev())))
    }

    fn new(meta: &fs::Metadata, is_fat: bool) -> Self {
        let seconds = meta.mtime();
        if is_fat {
            return Stat {
                size: meta.size(),
                modified: (seconds - seconds.rem_euclid(2), 0),
                changed: (0, 0),
                inode: 0,
            };
        }
        Stat {
            size: meta.size(),
            modified: (seconds, meta.mtime_nsec()),
            changed: (meta.ctime(), meta.ctime_nsec()),
            inode: meta.ino(),
        }
    }
}

/// Whether the filesystem that holds `path` is FAT or exFAT.
pub fn on_fat(path: &Path) -> bool {
    fs::symlink_metadata(path).is_ok_and(|meta| is_fat(path, meta.dev()))
}

/// Whether `path`, on the device `dev`, is on FAT or exFAT. For tests,
/// `JEEVES_FAT` names a folder that counts as such.
fn is_fat(path: &Path, dev: u64) -> bool {
    if cfg!(debug_assertions)
        && let Some(dir) = std::env::var_os("JEEVES_FAT")
        && path.starts_with(dir)
    {
        return true;
    }
    static KNOWN: Mutex<BTreeMap<u64, bool>> = Mutex::new(BTreeMap::new());
    let mut known = KNOWN.lock().unwrap_or_else(PoisonError::into_inner);
    *known.entry(dev).or_insert_with(|| {
        rustix::fs::statfs(path).is_ok_and(|found| {
            #[cfg(target_os = "linux")]
            let is_fat = matches!(found.f_type as u32, 0x4d44 | 0x2011_bab0);
            #[cfg(target_os = "macos")]
            let is_fat = {
                let name = found.f_fstypename.iter().map(|c| *c as u8);
                let name: Vec<_> = name.take_while(|c| *c != 0).collect();
                matches!(&name[..], b"msdos" | b"exfat")
            };
            is_fat
        })
    })
}

/// How many bytes are free on the disk of `dir`, and in which steps files take
/// them. `None` if it doesn't say. Tests set the first with `JEEVES_FREE`.
pub fn free(dir: &Path) -> Option<(u64, u64)> {
    if cfg!(debug_assertions)
        && let Ok(free) = std::env::var("JEEVES_FREE")
    {
        return Some((free.parse().ok()?, 1));
    }
    let found = rustix::fs::statvfs(dir).ok()?;
    room(found.f_blocks, found.f_bavail, found.f_frsize)
}

/// What `free` returns. A filesystem that has no blocks at all, as some that
/// aren't on a disk say, doesn't know what is free.
fn room(blocks: u64, free: u64, block: u64) -> Option<(u64, u64)> {
    let block = block.max(1);
    (blocks > 0).then(|| (free.saturating_mul(block), block))
}

/// Something in a folder.
pub struct Entry {
    pub name: OsString,
    kind: FileType,
}

impl Entry {
    pub fn is_dir(&self) -> bool {
        self.kind == FileType::Directory
    }

    pub fn is_file(&self) -> bool {
        self.kind == FileType::RegularFile
    }

    pub fn is_link(&self) -> bool {
        self.kind == FileType::Symlink
    }
}

const FOLDER: OFlags = OFlags::RDONLY
    .union(OFlags::DIRECTORY)
    .union(OFlags::CLOEXEC);

/// Everything in a folder. `fs::read_dir` and `fs::remove_dir_all` panic if
/// closing a folder fails, as it does when its disk was unplugged.
pub fn entries(dir: &Path) -> io::Result<Vec<Entry>> {
    let open = || rustix::fs::open(dir, FOLDER, Mode::empty());
    Ok(read_entries(retry_on_intr(open)?)?.1)
}

/// Also returns the folder, which stays open.
fn read_entries(dir: OwnedFd) -> io::Result<(Dir, Vec<Entry>)> {
    let mut dir = Dir::new(dir)?;
    let mut entries = Vec::new();
    while let Some(entry) = dir.read() {
        let entry = entry?;
        let name = entry.file_name();
        if matches!(name.to_bytes(), b"." | b"..") {
            continue;
        }
        let kind = match entry.file_type() {
            // Not every filesystem says.
            FileType::Unknown => {
                let flags = AtFlags::SYMLINK_NOFOLLOW;
                let stat = rustix::fs::statat(dir.fd()?, name, flags)?;
                FileType::from_raw_mode(stat.st_mode)
            }
            kind => kind,
        };
        let name = OsStr::from_bytes(name.to_bytes()).to_owned();
        entries.push(Entry { name, kind });
    }
    Ok((dir, entries))
}

/// Deletes a folder and everything in it. Links are deleted and not followed. A
/// folder in it that is on another disk is an error.
pub fn remove_all(dir: &Path) -> io::Result<()> {
    if fs::symlink_metadata(dir)?.is_symlink() {
        return fs::remove_file(dir);
    }
    remove_in(CWD, dir, None)
}

/// Does that for a folder in `parent`. All of it goes by folders that are open,
/// so moving one in the meantime can't lead anywhere else.
fn remove_in(
    parent: impl AsFd,
    name: &Path,
    disk: Option<&rustix::fs::Stat>,
) -> io::Result<()> {
    let parent = parent.as_fd();
    let remove = || rustix::fs::unlinkat(parent, name, AtFlags::REMOVEDIR);
    let flags = FOLDER | OFlags::NOFOLLOW;
    let open = || rustix::fs::openat(parent, name, flags, Mode::empty());
    let dir = match retry_on_intr(open) {
        // It doesn't have to be read if it is empty.
        Err(Errno::ACCESS) => {
            return remove().map_err(|_| Errno::ACCESS.into());
        }
        dir => dir?,
    };
    let stat = rustix::fs::fstat(&dir)?;
    let disk = disk.unwrap_or(&stat);
    if stat.st_dev != disk.st_dev {
        return Err(Errno::XDEV.into());
    }
    let (dir, entries) = read_entries(dir)?;
    for entry in entries {
        let name = Path::new(&entry.name);
        let removed = match entry.is_dir() {
            true => remove_in(dir.fd()?, name, Some(disk)),
            false => rustix::fs::unlinkat(dir.fd()?, name, AtFlags::empty())
                .map_err(io::Error::from),
        };
        match removed {
            // Something else was faster.
            Err(e) if e.kind() == ErrorKind::NotFound => {}
            removed => removed?,
        }
    }
    Ok(remove()?)
}

/// Fails for the files whose paths end with one of those in `JEEVES_BAD`, which
/// tests set, as if they were on a bad part of the disk.
pub fn check_bad(path: &Path) -> io::Result<()> {
    #[cfg(debug_assertions)]
    if let Some(bad) = std::env::var_os("JEEVES_BAD")
        && std::env::split_paths(&bad).any(|bad| path.ends_with(bad))
    {
        return Err(Errno::IO.into());
    }
    let _ = path;
    Ok(())
}

/// Checks that a file can be read from its disk, and not only from what the
/// system remembers of it.
pub fn check_readable(path: &Path) -> io::Result<()> {
    check_bad(path)?;
    let file = fs::File::open(path)?;
    // Without this, reading it can still tell.
    #[cfg(target_os = "linux")]
    let _ = rustix::fs::fadvise(&file, 0, None, rustix::fs::Advice::DontNeed);
    #[cfg(target_os = "macos")]
    let _ = rustix::fs::fcntl_nocache(&file, true);
    file.take(4096).read_to_end(&mut Vec::new())?;
    Ok(())
}

/// Whether a file is one that systems create by themselves, which doesn't count
/// as the user's: folder settings and previews of macOS and Windows, and what
/// macOS can't store in a file itself on FAT and exFAT.
pub fn is_junk(name: &str) -> bool {
    name.starts_with("._")
        || [".DS_Store", "Thumbs.db", "desktop.ini"]
            .iter()
            .any(|junk| junk.eq_ignore_ascii_case(name))
}

/// The junk in a folder, if that is all it holds.
fn only_junk(dir: &Path) -> io::Result<Option<Vec<PathBuf>>> {
    if !fs::symlink_metadata(dir)?.is_dir() {
        return Ok(None);
    }
    let mut junk = Vec::new();
    for entry in entries(dir)? {
        if !entry.is_file() || !is_junk(&entry.name.to_string_lossy()) {
            return Ok(None);
        }
        junk.push(dir.join(entry.name));
    }
    Ok(Some(junk))
}

/// Whether a folder has junk in it and nothing else.
pub fn has_only_junk(dir: &Path) -> bool {
    matches!(only_junk(dir), Ok(Some(junk)) if !junk.is_empty())
}

/// Removes a folder if it is empty, apart from junk.
pub fn remove_empty(dir: &Path) -> io::Result<()> {
    let Some(junk) = only_junk(dir)? else {
        return Err(ErrorKind::DirectoryNotEmpty.into());
    };
    for path in junk {
        match fs::remove_file(path) {
            // macOS removes some of it by itself.
            Err(e) if e.kind() != ErrorKind::NotFound => return Err(e),
            _ => {}
        }
    }
    fs::remove_dir(dir)
}

/// Makes a folder unless it is there, but not the ones above it. After a disk
/// was unplugged, those would end up in the folder where it was mounted.
pub fn make_dir(dir: &Path) -> Result<()> {
    match fs::create_dir(dir) {
        Err(e) if e.kind() != ErrorKind::AlreadyExists => {
            Err(Error::io(dir, e))
        }
        _ => Ok(()),
    }
}

/// Whether something is at `path`, even a broken link.
pub fn exists(path: &Path) -> Result<bool> {
    match fs::symlink_metadata(path) {
        Ok(_) => Ok(true),
        Err(e) if e.kind() == ErrorKind::NotFound => Ok(false),
        Err(e) => Err(Error::io(path, e)),
    }
}

/// Whether two paths lead to the same thing, as names that differ only in
/// letter case do on some filesystems.
pub fn same(a: &Path, b: &Path) -> bool {
    match (fs::symlink_metadata(a), fs::symlink_metadata(b)) {
        (Ok(a), Ok(b)) => (a.dev(), a.ino()) == (b.dev(), b.ino()),
        _ => false,
    }
}

/// Whether `path` is `dir` or below it. Both must be resolved, but can differ
/// in letter case. A folder below `dir` that is also mounted elsewhere isn't
/// noticed there.
pub fn inside(path: &Path, dir: &Path) -> bool {
    path.ancestors()
        .any(|above| above == dir || same(above, dir))
}

/// Renames without ever replacing what is already at `to`.
pub fn rename_new(from: &Path, to: &Path) -> Result<()> {
    let result =
        rustix::fs::renameat_with(CWD, from, CWD, to, RenameFlags::NOREPLACE);
    match result {
        Ok(()) => {}
        // Not every filesystem can check and rename in one step.
        Err(e) if is_unsupported(&e.into()) => {
            if exists(to)? {
                return Err(Error::io(to, ErrorKind::AlreadyExists.into()));
            }
            fs::rename(from, to).map_err(|e| Error::io(from, e))?;
        }
        Err(Errno::EXIST) => {
            return Err(Error::io(to, ErrorKind::AlreadyExists.into()));
        }
        Err(e) => return Err(Error::io(from, e.into())),
    }
    crash_point();
    Ok(())
}

/// An item's folder for files that aren't finished. It is in the item so that
/// a rename out of it stays on one filesystem.
pub fn staging(item: &Path) -> PathBuf {
    item.join(DIR).join("staging")
}

/// Empties the staging folder and makes sure it exists.
pub fn create_staging(item: &Path) -> Result<PathBuf> {
    clear_staging(item)?;
    let dir = staging(item);
    make_dir(&dir)?;
    Ok(dir)
}

pub fn clear_staging(item: &Path) -> Result<()> {
    let dir = staging(item);
    let mut tries = 20;
    loop {
        match remove_all(&dir) {
            Ok(()) => return Ok(()),
            Err(e) if e.kind() == ErrorKind::NotFound => return Ok(()),
            // A program that a killed run started can still add its file.
            Err(e) if e.kind() == ErrorKind::DirectoryNotEmpty && tries > 0 => {
                tries -= 1;
                thread::sleep(Duration::from_millis(50));
            }
            Err(e) => return Err(Error::io(&dir, e)),
        }
    }
}

/// Replaces a small file, which has the old content or the new one whenever
/// the write is cut short. `path` is in the `.jeeves` folder of `item`.
pub fn write_small(item: &Path, path: &Path, text: &str) -> Result<()> {
    let dir = staging(item);
    make_dir(&dir)?;
    let staged = dir.join("text");
    write_synced(&staged, text.as_bytes())?;
    crash_point();
    publish(&staged, path)
}

/// Writes a file that nothing uses yet, and waits until it is on the disk.
pub fn write_synced(path: &Path, bytes: &[u8]) -> Result<()> {
    let write = || {
        let mut file = fs::File::create(path)?;
        file.write_all(bytes)?;
        flush(&file)
    };
    write().map_err(|e| Error::io(path, e))
}

/// Waits until a file is on the disk, if the filesystem can do that. Tests set
/// `JEEVES_FAIL_AT` to `N:ERRNO`, so that this fails from the nth time on, as
/// when the disk is full or gone.
pub fn flush(file: &fs::File) -> io::Result<()> {
    #[cfg(debug_assertions)]
    {
        use std::sync::atomic::{AtomicU32, Ordering};
        static PASSED: AtomicU32 = AtomicU32::new(0);
        let n = PASSED.fetch_add(1, Ordering::Relaxed) + 1;
        let at = std::env::var("JEEVES_FAIL_AT").unwrap_or_default();
        if let Some((at, error)) = at.split_once(':')
            && n >= at.parse().expect("a number")
        {
            let error = error.parse().expect("a number");
            return Err(io::Error::from_raw_os_error(error));
        }
    }
    match file.sync_all() {
        // On macOS, that also empties the disk's own cache.
        Err(e) if is_unsupported(&e) => match rustix::fs::fsync(file) {
            Err(e) if !is_unsupported(&e.into()) => Err(e.into()),
            _ => Ok(()),
        },
        result => result,
    }
}

/// The same for a file that something else wrote.
pub fn flush_path(path: &Path) -> Result<()> {
    fs::File::open(path)
        .and_then(|file| flush(&file))
        .map_err(|e| Error::io(path, e))
}

/// Whether an error says that a filesystem can't do something at all.
pub fn is_unsupported(e: &io::Error) -> bool {
    e.kind() == ErrorKind::Unsupported
        || Errno::from_io_error(e).is_some_and(|e| {
            [
                Errno::INVAL,
                Errno::NOTSUP,
                Errno::OPNOTSUPP,
                Errno::NOSYS,
                Errno::NOTTY,
            ]
            .contains(&e)
        })
}

/// Checks that a library can still be written to. A program that couldn't finish
/// its file can have left a little space.
pub fn check_disk(root: &Path) -> Result<()> {
    let dir = staging(root);
    make_dir(&dir)?;
    let path = dir.join("check");
    let result = write_synced(&path, &vec![0; 1 << 20]);
    let _ = fs::remove_file(&path);
    result
}

/// Renames a finished file over the one it replaces.
pub fn publish(staged: &Path, path: &Path) -> Result<()> {
    fs::rename(staged, path).map_err(|e| Error::io(path, e))?;
    if let Some(dir) = path.parent() {
        sync_dir(dir);
    }
    crash_point();
    Ok(())
}

/// Makes renames in a folder survive a power cut. Not every filesystem can.
pub fn sync_dir(dir: &Path) {
    let _ = fs::File::open(dir).and_then(|dir| dir.sync_all());
}

/// Marks a place where being killed matters. Tests set `JEEVES_CRASH_AT` to
/// die at the nth one.
pub fn crash_point() {
    #[cfg(debug_assertions)]
    {
        use std::sync::atomic::{AtomicU32, Ordering};
        static PASSED: AtomicU32 = AtomicU32::new(0);
        let n = PASSED.fetch_add(1, Ordering::Relaxed) + 1;
        let at = std::env::var("JEEVES_CRASH_AT");
        if at.is_ok_and(|at| at == n.to_string()) {
            let me = rustix::process::getpid();
            let _ = rustix::process::kill_process(
                me,
                rustix::process::Signal::KILL,
            );
            loop {
                std::thread::park();
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use std::os::unix::fs::{PermissionsExt, symlink};

    use super::*;

    #[test]
    fn fat_has_no_inodes() {
        let dir = tempfile::tempdir().unwrap();
        let (a, b) = (dir.path().join("a"), dir.path().join("b"));
        let mut stats = Vec::new();
        for (path, seconds, nanos) in [(&a, 1001, 123), (&b, 1000, 0)] {
            fs::write(path, "x").unwrap();
            let time = std::time::UNIX_EPOCH + Duration::new(seconds, nanos);
            let file = fs::File::options().write(true).open(path).unwrap();
            file.set_modified(time).unwrap();
            stats.push(fs::metadata(path).unwrap());
        }
        let new = |i: usize, is_fat| Stat::new(&stats[i], is_fat);
        assert_eq!(new(0, true), new(1, true));
        assert_ne!(new(0, false), new(1, false));
        assert_eq!(new(0, false), Stat::of(&a).unwrap());
    }

    #[test]
    fn no_blocks_is_unknown_space() {
        assert_eq!(room(0, 0, 4096), None);
        assert_eq!(room(10, 0, 4096), Some((0, 4096)));
        assert_eq!(room(10, 3, 4096), Some((12288, 4096)));
    }

    #[test]
    fn deleting_stays_in_the_folder() {
        let dir = tempfile::tempdir().unwrap();
        let (own, other) = (dir.path().join("own"), dir.path().join("other"));
        let link = |to: &Path, at: &Path| symlink(to, at);
        let mode = |path: &Path, mode| {
            fs::set_permissions(path, fs::Permissions::from_mode(mode))
        };
        fs::create_dir_all(other.join("sub")).unwrap();
        fs::write(other.join("sub/x"), "x").unwrap();
        fs::create_dir_all(own.join("a/b")).unwrap();
        fs::write(own.join("a/b/x"), "x").unwrap();
        link(&other, &own.join("link")).unwrap();
        link(&other.join("sub/x"), &own.join("a/file")).unwrap();
        link(Path::new(".."), &own.join("a/b/up")).unwrap();
        link(Path::new("nowhere"), &own.join("a/broken")).unwrap();
        let mut kinds: Vec<_> = entries(&own).unwrap();
        kinds.sort_by(|a, b| a.name.cmp(&b.name));
        let kinds = kinds.iter().map(|e| (e.is_dir(), e.is_link()));
        assert_eq!(kinds.collect::<Vec<_>>(), [(true, false), (false, true)]);
        remove_all(&own).unwrap();
        assert!(!exists(&own).unwrap());
        assert_eq!(fs::read(other.join("sub/x")).unwrap(), b"x");
        let gone = remove_all(&own).unwrap_err();
        assert_eq!(gone.kind(), ErrorKind::NotFound);

        // A link to a folder, and something that isn't one.
        link(&other, &own).unwrap();
        remove_all(&own).unwrap();
        assert!(!exists(&own).unwrap() && other.join("sub/x").exists());
        assert!(remove_all(&other.join("sub/x")).is_err());
        assert!(other.join("sub/x").exists());

        // One that can't be read can go if it is empty, but isn't forced.
        let closed = own.join("closed");
        fs::create_dir_all(&closed).unwrap();
        mode(&closed, 0).unwrap();
        remove_all(&own).unwrap();
        fs::create_dir_all(&closed).unwrap();
        fs::write(closed.join("x"), "x").unwrap();
        mode(&closed, 0).unwrap();
        // Unless this runs as root.
        if entries(&closed).is_err() {
            let denied = remove_all(&own).unwrap_err();
            assert_eq!(denied.kind(), ErrorKind::PermissionDenied);
        }
        mode(&closed, 0o755).unwrap();
        if closed.exists() {
            assert_eq!(fs::read(closed.join("x")).unwrap(), b"x");
            // The same if nothing can be deleted from it.
            mode(&closed, 0o555).unwrap();
            assert!(remove_all(&own).is_err());
            mode(&closed, 0o755).unwrap();
            remove_all(&own).unwrap();
        }
    }

    #[test]
    fn only_junk_goes_with_a_folder() {
        let dir = tempfile::tempdir().unwrap();
        let folder = dir.path().join("a");
        let names = [".DS_Store", "._01. X.flac", "thumbs.db", "Desktop.ini"];
        for theirs in [None, Some(".notes"), Some("x.txt"), Some("sub/")] {
            fs::create_dir(&folder).unwrap();
            assert!(!has_only_junk(&folder));
            for name in names {
                fs::write(folder.join(name), "").unwrap();
            }
            match theirs {
                None => {}
                Some("sub/") => fs::create_dir(folder.join("sub")).unwrap(),
                Some(name) => fs::write(folder.join(name), "").unwrap(),
            }
            assert_eq!(has_only_junk(&folder), theirs.is_none());
            assert_eq!(remove_empty(&folder).is_ok(), theirs.is_none());
            let left = fs::read_dir(&folder).map_or(0, Iterator::count);
            assert_eq!(left, theirs.map_or(0, |_| names.len() + 1));
            let _ = fs::remove_dir_all(&folder);
        }
        // Nothing is removed through a link.
        fs::create_dir(&folder).unwrap();
        fs::write(folder.join(".DS_Store"), "").unwrap();
        let link = dir.path().join("link");
        symlink(&folder, &link).unwrap();
        assert!(!has_only_junk(&link));
        assert!(remove_empty(&link).is_err());
        assert!(folder.join(".DS_Store").exists());
    }
}
