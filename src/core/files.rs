//! Changes to the filesystem that a crash can't leave half done.

use std::fs;
use std::io::{ErrorKind, Write};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::thread;
use std::time::Duration;

use rustix::fs::{CWD, RenameFlags};
use rustix::io::Errno;

use super::config::DIR;
use super::{Error, Result};

/// What identifies a file's content without reading it. The change time and
/// inode catch a write that put the old modified time back.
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
        Ok(Stat {
            size: meta.size(),
            modified: (meta.mtime(), meta.mtime_nsec()),
            changed: (meta.ctime(), meta.ctime_nsec()),
            inode: meta.ino(),
        })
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
        // Some network filesystems can't check and rename in one step.
        Err(Errno::INVAL | Errno::NOTSUP | Errno::NOSYS) => {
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
    fs::create_dir_all(&dir).map_err(|e| Error::io(&dir, e))?;
    Ok(dir)
}

pub fn clear_staging(item: &Path) -> Result<()> {
    let dir = staging(item);
    let mut tries = 20;
    loop {
        match fs::remove_dir_all(&dir) {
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
    fs::create_dir_all(&dir).map_err(|e| Error::io(&dir, e))?;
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
        file.sync_all()
    };
    write().map_err(|e| Error::io(path, e))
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
