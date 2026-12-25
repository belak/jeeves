//! Remembers what is slow to work out. Losing it only costs time.

use std::cell::RefCell;
use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

use md5::{Digest, Md5};
use toml_edit::{Array, DocumentMut, value};

use super::ContentHash;
use super::files::Stat;

pub struct Cache {
    /// `None` when the user has no cache folder.
    dir: Option<PathBuf>,
    /// What was noted since, so that a run without a cache folder doesn't
    /// work anything out twice.
    notes: RefCell<BTreeMap<String, String>>,
}

/// The hashes of one item's files, by name.
type Entries = BTreeMap<String, (Vec<i64>, ContentHash)>;

impl Cache {
    pub fn open() -> Self {
        let var = |name| std::env::var_os(name).filter(|v| !v.is_empty());
        let base = var("XDG_CACHE_HOME")
            .map(PathBuf::from)
            .or_else(|| Some(PathBuf::from(var("HOME")?).join(".cache")));
        Cache {
            dir: base.map(|dir| dir.join("jeeves")),
            notes: RefCell::default(),
        }
    }

    /// The hash of a file whose stat is still what it was when hashed.
    pub fn get(
        &self,
        item: &Path,
        name: &str,
        stat: &Stat,
    ) -> Option<ContentHash> {
        let mut entries = self.load(item)?;
        let (cached, hash) = entries.remove(name)?;
        (cached == numbers(stat)).then_some(hash)
    }

    /// Records hashes for an item's files, replacing what it had.
    pub fn put(&self, item: &Path, files: &[(String, Stat, ContentHash)]) {
        let Some(path) = self.path(item) else {
            return;
        };
        let mut doc = DocumentMut::new();
        for (name, stat, hash) in files {
            let mut entry = toml_edit::Table::new();
            entry["stat"] = value(numbers(stat).into_iter().collect::<Array>());
            entry["hash"] = value(hash.to_string());
            doc[name] = toml_edit::Item::Table(entry);
        }
        save(&path, &doc.to_string());
    }

    /// What was noted under a key, which has to name everything that the note
    /// depends on.
    pub fn recall(&self, key: &str) -> Option<String> {
        let noted = self.notes.borrow().get(key).cloned();
        noted.or_else(|| fs::read_to_string(self.note_path(key)?).ok())
    }

    pub fn note(&self, key: &str, text: &str) {
        self.notes.borrow_mut().insert(key.into(), text.into());
        if let Some(path) = self.note_path(key) {
            save(&path, text);
        }
    }

    fn note_path(&self, key: &str) -> Option<PathBuf> {
        let id = ContentHash::digest("md5", &Md5::digest(key));
        Some(self.dir.as_ref()?.join("notes").join(id.hex()))
    }

    fn load(&self, item: &Path) -> Option<Entries> {
        let text = fs::read_to_string(self.path(item)?).ok()?;
        let doc: DocumentMut = text.parse().ok()?;
        doc.iter()
            .map(|(name, entry)| {
                let stat = entry.get("stat")?.as_array()?;
                let stat: Option<_> =
                    stat.iter().map(|n| n.as_integer()).collect();
                let hash = ContentHash::parse(entry.get("hash")?.as_str()?)?;
                Some((name.to_owned(), (stat?, hash)))
            })
            .collect()
    }

    fn path(&self, item: &Path) -> Option<PathBuf> {
        let id = Md5::digest(item.as_os_str().as_encoded_bytes());
        let id = ContentHash::digest("md5", &id);
        let name = format!("{}.toml", id.hex());
        Some(self.dir.as_ref()?.join("hashes").join(name))
    }
}

/// Replaces a file in one step. Failing to is no reason to stop.
fn save(path: &Path, text: &str) {
    let staged = path.with_extension(std::process::id().to_string());
    let _ = path
        .parent()
        .map_or(Ok(()), fs::create_dir_all)
        .and_then(|()| fs::write(&staged, text))
        .and_then(|()| fs::rename(&staged, path));
}

fn numbers(stat: &Stat) -> Vec<i64> {
    vec![
        stat.size as i64,
        stat.modified.0,
        stat.modified.1,
        stat.changed.0,
        stat.changed.1,
        stat.inode as i64,
    ]
}
