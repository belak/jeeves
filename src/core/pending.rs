//! Renames that survive being interrupted.
//!
//! Every file first moves to a folder of its own and then to its new name, so
//! files can swap names. `pending.toml` lists the renames and which of the two
//! steps is under way, which is enough to tell where each file is.

use std::fs;
use std::path::{Path, PathBuf};

use toml_edit::{DocumentMut, Item, Table, value};

use super::config::{DIR, is_file_name, lock_path, parse};
use super::files::{self, exists, make_dir, rename_new, sync_dir, write_small};
use super::{Error, FileKey, Result, folders};

const FILE: &str = "pending.toml";

pub struct Pending {
    pub files: Vec<Rename>,
    /// Where the item's folder was and where it goes, if it moves.
    pub folder: Option<(PathBuf, PathBuf)>,
    step: Step,
}

pub struct Rename {
    pub key: FileKey,
    pub from: String,
    pub to: String,
}

#[derive(Clone, Copy, PartialEq, Eq)]
pub(super) enum Step {
    /// Files are moving out of the way.
    Collect,
    /// Every file is out of the way, and they are moving to their new names.
    Place,
}

impl Step {
    pub fn name(self) -> &'static str {
        match self {
            Step::Collect => "collect",
            Step::Place => "place",
        }
    }

    pub fn parse(name: &str) -> Option<Self> {
        let steps = [Step::Collect, Step::Place];
        steps.into_iter().find(|step| step.name() == name)
    }
}

/// Moves files in `dir` out of the way, to a folder of their own. Also goes on
/// after being interrupted. The place in `names` says which file is which, so
/// one that is left out is `None`.
pub(super) fn collect<'a>(
    dir: &Path,
    aside: &Path,
    names: impl IntoIterator<Item = Option<&'a str>>,
) -> Result<()> {
    make_dir(aside)?;
    for (i, name) in names.into_iter().enumerate() {
        let to = aside.join(i.to_string());
        if let Some(name) = name
            && !exists(&to)?
        {
            rename_new(&dir.join(name), &to)?;
        }
    }
    sync_dir(aside);
    sync_dir(dir);
    Ok(())
}

/// Moves the files that `collect` put in `aside` to their new names. One whose
/// name is `None` stays there. The caller has to flush `dir`.
pub(super) fn place<'a>(
    dir: &Path,
    aside: &Path,
    names: impl IntoIterator<Item = Option<&'a str>>,
) -> Result<()> {
    for (i, name) in names.into_iter().enumerate() {
        let from = aside.join(i.to_string());
        if let Some(name) = name
            && exists(&from)?
        {
            rename_new(&from, &dir.join(name))?;
        }
    }
    Ok(())
}

impl Pending {
    pub fn new(files: Vec<Rename>, folder: Option<(PathBuf, PathBuf)>) -> Self {
        Pending {
            files,
            folder,
            step: Step::Collect,
        }
    }

    pub fn exists(item: &Path) -> Result<bool> {
        exists(&item.join(DIR).join(FILE))
    }

    pub fn load(item: &Path) -> Result<Self> {
        let path = item.join(DIR).join(FILE);
        let doc = parse(&path)?;
        let read = || {
            let step = Step::parse(doc.as_table().get("step")?.as_str()?)?;
            let mut files = Vec::new();
            if let Some(table) = doc.as_table().get("file") {
                for (key, entry) in table.as_table()?.iter() {
                    let name = |field| {
                        let name = entry.get(field)?.as_str()?;
                        is_file_name(name).then(|| name.to_owned())
                    };
                    files.push(Rename {
                        key: FileKey(key.to_owned()),
                        from: name("from")?,
                        to: name("to")?,
                    });
                }
            }
            let folder = match doc.as_table().get("folder") {
                Some(folder) => {
                    let path = |field| folder.get(field)?.as_str();
                    // An import moves from a folder in the library's own.
                    let from = path("from")?;
                    let below = from.strip_prefix(".jeeves/").unwrap_or(from);
                    inside(below)?;
                    Some((from.into(), inside(path("to")?)?))
                }
                None => None,
            };
            Some(Pending {
                files,
                folder,
                step,
            })
        };
        read().ok_or_else(|| Error::invalid(&path, "not valid"))
    }

    fn save(&self, item: &Path) -> Result<()> {
        let mut doc = DocumentMut::new();
        doc["step"] = value(self.step.name());
        if let Some((from, to)) = &self.folder {
            let mut entry = Table::new();
            entry["from"] = value(from.to_string_lossy().into_owned());
            entry["to"] = value(to.to_string_lossy().into_owned());
            doc["folder"] = Item::Table(entry);
        }
        let mut table = Table::new();
        for file in &self.files {
            let mut entry = Table::new();
            entry["from"] = value(&file.from);
            entry["to"] = value(&file.to);
            table.insert(&file.key.0, Item::Table(entry));
        }
        doc["file"] = Item::Table(table);
        write_small(item, &item.join(DIR).join(FILE), &doc.to_string())
    }

    /// Records the renames and carries them out. Returns the item's new path,
    /// which like `path` is relative to the root.
    pub fn start(self, root: &Path, path: &Path) -> Result<PathBuf> {
        self.save(&root.join(path))?;
        self.finish(root, path)
    }

    /// Carries out the renames from wherever they stopped.
    pub fn finish(mut self, root: &Path, path: &Path) -> Result<PathBuf> {
        let item = root.join(path);
        let aside = item.join(DIR).join("renaming");
        if self.step == Step::Collect {
            let names = self.files.iter().map(|file| Some(&file.from[..]));
            collect(&item, &aside, names)?;
            self.step = Step::Place;
            self.save(&item)?;
        }
        let names = self.files.iter().map(|file| Some(&file.to[..]));
        place(&item, &aside, names)?;
        sync_dir(&item);
        if !self.files.is_empty() {
            self.update_lock(&item)?;
        }
        if exists(&aside)? {
            files::remove_empty(&aside).map_err(|e| Error::io(&aside, e))?;
        }

        let path = match &self.folder {
            Some((from, to)) => {
                if to != path {
                    folders::move_item(root, path, to)?;
                }
                folders::remove_empty_parents(root, from);
                to.clone()
            }
            None => path.to_owned(),
        };
        let done = root.join(&path).join(DIR).join(FILE);
        fs::remove_file(&done).map_err(|e| Error::io(&done, e))?;
        files::crash_point();
        Ok(path)
    }

    fn update_lock(&self, item: &Path) -> Result<()> {
        let path = lock_path(item);
        let mut doc = parse(&path)?.into_mut();
        for file in &self.files {
            let name = doc
                .get_mut("file")
                .and_then(|files| files.get_mut(&file.key.0))
                .and_then(|entry| entry.get_mut("name"))
                .ok_or_else(|| {
                    Error::invalid(&path, format!("{} is missing", file.key))
                })?;
            *name = value(&file.to);
        }
        write_small(item, &path, &doc.to_string())
    }
}

/// A relative path that stays inside the folder it is joined to.
pub(super) fn inside(path: &str) -> Option<PathBuf> {
    let ok = !path.is_empty() && path.split('/').all(is_file_name);
    ok.then(|| path.into())
}

#[cfg(test)]
mod tests {
    use super::*;

    /// As when the disk was unplugged, and only the folder where it was mounted
    /// is left.
    #[test]
    fn folders_above_arent_made_again() {
        let dir = tempfile::tempdir().unwrap();
        let item = dir.path().join("a");
        let aside = item.join(".jeeves/renaming");
        assert!(collect(&item, &aside, [Some("x")]).is_err());
        assert!(!item.exists());

        fs::create_dir_all(item.join(".jeeves")).unwrap();
        fs::write(item.join("x"), "x").unwrap();
        // Also if it is there already.
        for _ in 0..2 {
            collect(&item, &aside, [Some("x")]).unwrap();
            assert!(aside.join("0").exists() && !item.join("x").exists());
        }
    }
}
