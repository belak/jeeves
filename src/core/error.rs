use std::fmt;
use std::io;
use std::path::{Path, PathBuf};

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
    /// A problem that isn't about one file.
    Other(String),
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
            Error::Other(problem) => f.write_str(problem),
            Error::Io { path, source } => {
                write!(f, "{}: {source}", path.display())
            }
        }
    }
}

impl std::error::Error for Error {}
