//! Removes files from items.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use unicode_normalization::UnicodeNormalization;

use super::apply::Guard;
use super::config::{Lock, Texts};
use super::edit::remove_file;
use super::files::{clear_staging, crash_point, sync_dir};
use super::plan::load;
use super::{Error, FileKey, Library, Result};

/// Files to remove from one item, with their lockfile entries and overrides.
pub struct Removal {
    /// The item's folder, relative to the library root.
    pub item: PathBuf,
    pub files: Vec<(FileKey, String)>,
    before: Texts,
    after: Texts,
}

impl Removal {
    /// `names` are files of the item, whether or not they still exist.
    pub fn new(
        library: &Library,
        item: &Path,
        names: &[String],
    ) -> Result<Self> {
        let before = load(library, item)?;
        let schema = library.kind.schema();
        let mut lock = Lock::parse(&library.root, item, &before.lock, schema)?;
        let mut overrides = before.overrides.clone();
        let mut files = Vec::new();
        for name in names {
            let same = |other: &str| other.nfc().eq(name.nfc());
            let found = lock.item.files.iter().position(|f| same(&f.name));
            let Some(i) = found else {
                return Err(Error::invalid(
                    &item.join(name),
                    "not in the lockfile",
                ));
            };
            let file = lock.item.files.remove(i);
            overrides = overrides
                .map(|text| remove_file(&text, &file.key))
                .transpose()
                .map_err(|e| Error::invalid(item, e))?;
            files.push((file.key, file.name));
        }
        if lock.item.files.is_empty() {
            return Err(Error::invalid(
                item,
                "no files would be left, so delete the folder instead",
            ));
        }
        Ok(Removal {
            item: item.to_owned(),
            files,
            after: Texts {
                lock: lock.to_text(schema),
                overrides,
            },
            before,
        })
    }

    /// Removes the files first, so that after a crash the lockfile still
    /// names them and they can be removed again.
    pub fn run(&self, library: &Library) -> Result<()> {
        let dir = library.root.join(&self.item);
        let _guard = Guard::take(&dir)?;
        if load(library, &self.item)? != self.before {
            return Err(Error::Changed(self.item.clone()));
        }
        for path in self.existing(&dir).map_err(|e| Error::io(&dir, e))? {
            fs::remove_file(&path).map_err(|e| Error::io(&path, e))?;
            crash_point();
        }
        sync_dir(&dir);
        // Overrides for a file the lockfile doesn't have are an error, so they
        // go before it does.
        let overrides = Texts {
            lock: self.before.lock.clone(),
            overrides: self.after.overrides.clone(),
        };
        overrides.save(&dir, &self.before)?;
        self.after.save(&dir, &overrides)?;
        clear_staging(&dir)
    }

    /// The files that are still there. The name on disk can differ from the
    /// lockfile's in Unicode form.
    fn existing(&self, dir: &Path) -> io::Result<Vec<PathBuf>> {
        let mut out = Vec::new();
        for entry in fs::read_dir(dir)? {
            let entry = entry?;
            let name = entry.file_name().to_string_lossy().into_owned();
            if self.files.iter().any(|(_, n)| n.nfc().eq(name.nfc())) {
                out.push(entry.path());
            }
        }
        Ok(out)
    }
}
