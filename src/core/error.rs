use std::fmt;
use std::io;
use std::path::{Path, PathBuf};

use rustix::io::Errno;

use super::FileKey;

pub type Result<T, E = Error> = std::result::Result<T, E>;

#[derive(Debug)]
pub enum Error {
    /// The folder doesn't hold the files the lockfile names.
    Mismatch {
        item: PathBuf,
        missing: Vec<(FileKey, String)>,
        unmanaged: Vec<String>,
    },
    /// A file's content isn't what the lockfile recorded.
    WrongContent {
        path: PathBuf,
        key: FileKey,
        expected: String,
        found: String,
    },
    /// Renames were cut short, and `fix` has to finish them.
    Interrupted(PathBuf),
    /// Something changed after its changes were worked out.
    Changed(PathBuf),
    /// A file that can't be used as it is.
    Invalid {
        path: PathBuf,
        problem: String,
    },
    /// The metadata source has no entry with this ID.
    NoEntry(String),
    /// Files that are nothing in the entry they should match.
    Unmatched {
        id: String,
        files: Vec<PathBuf>,
    },
    /// A problem that isn't about one file.
    Other(String),
    /// A problem that other overrides could solve, such as a name that is too
    /// long.
    Overridable(Box<Error>),
    Io {
        path: PathBuf,
        source: io::Error,
    },
}

impl Error {
    pub fn invalid(path: &Path, problem: impl fmt::Display) -> Self {
        Error::Invalid {
            path: path.to_owned(),
            problem: problem.to_string(),
        }
    }

    pub fn io(path: &Path, source: io::Error) -> Self {
        Error::Io {
            path: path.to_owned(),
            source,
        }
    }

    pub fn overridable(problem: impl fmt::Display) -> Self {
        Error::Overridable(Box::new(Error::Other(problem.to_string())))
    }

    /// Whether the user isn't allowed to read or write something.
    pub fn is_denied(&self) -> bool {
        matches!(self, Error::Io { source, .. }
            if source.kind() == io::ErrorKind::PermissionDenied)
    }

    /// Whether something isn't there.
    pub fn is_missing(&self) -> bool {
        matches!(self, Error::Io { source, .. }
            if source.kind() == io::ErrorKind::NotFound)
    }

    /// Whether a disk is full.
    pub fn is_full(&self) -> bool {
        matches!(self, Error::Io { source, .. } if matches!(
            source.kind(),
            io::ErrorKind::StorageFull | io::ErrorKind::QuotaExceeded
        ))
    }

    /// Adds where a problem is.
    pub fn within(self, path: &Path) -> Self {
        let error = Error::invalid(path, &self);
        match self {
            Error::Overridable(_) => Error::Overridable(Box::new(error)),
            _ => error,
        }
    }

    /// Fixed advice for the user, if there is any.
    pub fn help(&self) -> Option<&'static str> {
        match self {
            Error::Mismatch { .. } => {
                Some("restore missing files, or remove them with `jeeves rm`")
            }
            Error::WrongContent { .. } => {
                Some("check whether two files were swapped")
            }
            Error::Interrupted(_) => {
                Some("run `jeeves fix` to finish renaming its files")
            }
            Error::Changed(_) => Some("run it again to see what is needed now"),
            Error::Unmatched { .. } => {
                Some("choose another entry with --metadata")
            }
            Error::Io { source, .. }
                if source.kind() == io::ErrorKind::FileTooLarge =>
            {
                Some("FAT32 can't hold files of 4 GB or more, but exFAT can")
            }
            // Names don't have anything else that FAT and exFAT refuse.
            Error::Io { path, source }
                if !path.as_os_str().is_ascii()
                    && matches!(
                        Errno::from_io_error(source),
                        Some(Errno::INVAL | Errno::ILSEQ)
                    ) =>
            {
                Some(
                    "the disk may not be able to store this name, so mount it \
                     with UTF-8 names, or set `ascii = true` in [names]",
                )
            }
            _ => None,
        }
    }
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Error::Mismatch {
                item,
                missing,
                unmanaged,
            } => {
                let item = item.display();
                write!(f, "files don't match the lockfile: {item}")?;
                for (key, name) in missing {
                    write!(f, "\n  missing: {name} ({key})")?;
                }
                for name in unmanaged {
                    write!(f, "\n  unmanaged: {name}")?;
                }
                Ok(())
            }
            Error::WrongContent {
                path,
                key,
                expected,
                found,
            } => write!(
                f,
                "content doesn't match the lockfile: {} ({key})\
                 \n  expected: {expected}\n  found: {found}",
                path.display()
            ),
            Error::Interrupted(path) => {
                write!(f, "{}: an earlier run was interrupted", path.display())
            }
            Error::Changed(path) => {
                write!(f, "{}: changed since it was read", path.display())
            }
            Error::Invalid { path, problem } => {
                write!(f, "{}: {problem}", path.display())
            }
            Error::NoEntry(id) => write!(f, "{id} doesn't exist"),
            Error::Unmatched { id, files } => {
                write!(f, "files don't match {id}")?;
                for file in files {
                    write!(f, "\n  no match: {}", file.display())?;
                }
                Ok(())
            }
            Error::Other(problem) => f.write_str(problem),
            Error::Overridable(e) => e.fmt(f),
            Error::Io { path, source } => {
                write!(f, "{}: {source}", path.display())
            }
        }
    }
}

impl std::error::Error for Error {}
