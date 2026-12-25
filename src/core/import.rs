//! Adds new items to a library.

use std::collections::BTreeMap;
use std::fs;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::time::{SystemTime, UNIX_EPOCH};

use md5::{Digest, Md5};
use toml_edit::{Date, Datetime};

use super::apply::{Guard, apply_held, create};
use super::cache::Cache;
use super::config::{DIR, Lock, NO_METADATA, Overrides, Texts, toml_value};
use super::diff::Change;
use super::files::{self, Stat, crash_point, exists};
use super::plan::{ask, check_free, compare, desired, plan};
use super::update::{Length, compare_lengths};
use super::{
    ContentHash, Entry, Error, Fields, File, FileHash, FileKey, Folder,
    InputFile, Item, Library, NewFile, Offer, OnDisk, Preview, Previews,
    Result, Role, Scope, Source, Unused, Value, folders,
};

/// A folder of files to import, as read.
pub struct Input {
    dir: PathBuf,
    pub files: Vec<InputFile>,
    media: Vec<Media>,
    /// Everything else that is copied, relative to the folder.
    others: Vec<PathBuf>,
    /// The cover that the user chose.
    cover: Option<Offer>,
}

/// Reads an image file that the user chose as the cover of a new item. It is
/// only read once, so what is approved is what is used.
pub fn chosen_cover(library: &Library, path: &Path) -> Result<Offer> {
    let settings = library.kind.schema().settings(&[&library.normalize]);
    let bytes = fs::read(path).map_err(|e| Error::io(path, e))?;
    let data = library
        .kind
        .check_cover(bytes, &settings)
        .map_err(|e| Error::invalid(path, e))?;
    Ok(Offer {
        from: path.to_string_lossy().into_owned(),
        data,
    })
}

/// What core needs to know of a file besides its fields.
struct Media {
    extra: Vec<(String, Value)>,
    hash: FileHash,
    stat: Stat,
}

impl Input {
    pub fn read(
        library: &Library,
        source: &dyn Source,
        path: &Path,
        cover: Option<Offer>,
    ) -> Result<Self> {
        let dir = fs::canonicalize(path).map_err(|e| Error::io(path, e))?;
        if !dir.is_dir() {
            return Err(Error::invalid(&dir, "not a folder"));
        }
        if dir.starts_with(&library.root) {
            return Err(Error::invalid(&dir, "already in the library"));
        }
        if library.root.starts_with(&dir) {
            return Err(Error::invalid(&dir, "holds the library"));
        }
        if exists(&dir.join(DIR))? {
            return Err(Error::invalid(
                &dir,
                "already managed by jeeves, so copy the folder instead",
            ));
        }

        let mut names = Vec::new();
        walk(&dir, Path::new(""), &mut names)?;
        let (media, others): (Vec<_>, Vec<_>) =
            names.into_iter().partition(|name| {
                let name = name.file_name().unwrap_or_default();
                library.kind.is_media(&name.to_string_lossy())
            });
        source
            .check_input(&media, &others)
            .map_err(|e| Error::invalid(&dir, e))?;
        if media.is_empty() {
            return Err(Error::invalid(&dir, "nothing to import"));
        }

        let mut input = Input {
            dir,
            files: Vec::new(),
            media: Vec::new(),
            others,
            cover,
        };
        for name in media {
            let path = input.dir.join(&name);
            let stat = Stat::of(&path)?;
            let data = library.kind.read(&path)?;
            input.files.push(InputFile {
                name,
                fields: data.fields,
                length: data.length,
            });
            input.media.push(Media {
                extra: data.extra,
                hash: data.hash,
                stat,
            });
        }
        Ok(input)
    }
}

/// Lists the files below a folder in order of name. Hidden ones, such as
/// `.DS_Store`, are left out.
fn walk(root: &Path, below: &Path, out: &mut Vec<PathBuf>) -> Result<()> {
    let dir = root.join(below);
    let read = || {
        let mut entries = Vec::new();
        for entry in fs::read_dir(&dir)? {
            let entry = entry?;
            entries.push((entry.file_name(), entry.file_type()?));
        }
        entries.sort_by(|a, b| a.0.cmp(&b.0));
        Ok(entries)
    };
    for (name, ty) in read().map_err(|e| Error::io(&dir, e))? {
        if name.as_encoded_bytes().starts_with(b".") {
            continue;
        }
        let path = below.join(name);
        if ty.is_dir() {
            walk(root, &path, out)?;
        } else if ty.is_file() {
            out.push(path);
        } else {
            return Err(Error::invalid(&root.join(path), "not a regular file"));
        }
    }
    Ok(())
}

/// An item to be added, for review.
pub struct Import<'a> {
    input: &'a Input,
    /// Where the item goes, relative to the library root.
    pub target: PathBuf,
    /// From what the input holds to what the item will.
    pub changes: Vec<Change>,
    /// Files whose length differs from the entry's.
    pub lengths: Vec<Length>,
    /// Parts of the entry that no file is.
    pub absent: Vec<FileKey>,
    pub warnings: Vec<String>,
    /// What could have been used instead of what the changes add.
    pub unused: Vec<Unused>,
    /// Has the files' new names, but not their hashes.
    lock: Lock,
    overrides: Option<String>,
    /// Which input file each of the item's files is.
    order: Vec<usize>,
    /// Files that are added to the input's.
    new: Vec<NewFile>,
    /// The input's files that aren't copied.
    left_out: Vec<PathBuf>,
}

impl<'a> Import<'a> {
    /// Imports the input as an entry in the metadata source.
    pub fn matched(
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
        input: &'a Input,
        entry: &Entry,
    ) -> Result<Self> {
        let assigned = source.assign(&input.files, &entry.parts);
        let files = input.files.iter().zip(&assigned);
        let unmatched: Vec<_> = files
            .filter(|(_, part)| part.is_none())
            .map(|(file, _)| file.name.clone())
            .collect();
        if !unmatched.is_empty() {
            return Err(Error::Unmatched {
                id: entry.id.clone(),
                files: unmatched,
            });
        }

        let mut files = Vec::new();
        let mut ids = BTreeMap::new();
        let mut absent = Vec::new();
        for (i, part) in entry.parts.iter().enumerate() {
            match assigned.iter().position(|a| *a == Some(i)) {
                Some(file) => {
                    files.push((file, part.key.clone(), part.fields.clone()));
                    ids.insert(part.key.clone(), part.id.clone());
                }
                None => absent.push(part.key.clone()),
            }
        }
        let lengths = compare_lengths(files.iter().map(|(file, key, _)| {
            let part = entry.parts.iter().find(|p| p.key == *key);
            let expected = part.and_then(|p| p.length);
            (key, input.files[*file].length, expected)
        }));
        let import = Self::new(
            library,
            source,
            cache,
            input,
            files,
            Lock {
                metadata: entry.id.clone(),
                fetched: Some(today()),
                item: Item {
                    path: PathBuf::new(),
                    fields: entry.fields.clone(),
                    files: Vec::new(),
                },
                hashes: BTreeMap::new(),
                ids,
            },
            None,
        )?;
        Ok(Import {
            lengths,
            absent,
            ..import
        })
    }

    /// Imports the input without an entry. The values of its files become
    /// overrides.
    pub fn unmatched(
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
        input: &'a Input,
    ) -> Result<Self> {
        let mut described = source
            .describe(&input.files)
            .map_err(|e| Error::invalid(&input.dir, e))?;
        let schema = library.kind.schema();

        let mut item = Fields::new();
        for def in schema.fields {
            // A value of the wrong type can't be kept, which the review shows.
            for (_, fields) in &mut described {
                let ok = fields.get(def.name).is_some_and(|value| {
                    def.role == Role::Stored
                        && !value.is_empty()
                        && def
                            .parse(&toml_edit::value(toml_value(value)))
                            .is_ok()
                });
                if !ok {
                    fields.remove(def.name);
                }
            }
            let first = described[0].1.get(def.name).cloned();
            if let Some(value) = first
                && def.scope != Scope::File
                && described
                    .iter()
                    .all(|(_, f)| f.get(def.name) == Some(&value))
            {
                item.insert(def.name.to_owned(), value);
                for (_, fields) in &mut described {
                    fields.remove(def.name);
                }
            }
        }

        let files: Vec<_> = described
            .iter()
            .enumerate()
            .map(|(i, (key, _))| (i, key.clone(), Fields::new()))
            .collect();
        let overrides = Overrides::to_text(schema, &item, &described);
        let lock = Lock {
            metadata: NO_METADATA.to_owned(),
            fetched: None,
            item: Item {
                path: PathBuf::new(),
                fields: Fields::new(),
                files: Vec::new(),
            },
            hashes: BTreeMap::new(),
            ids: BTreeMap::new(),
        };
        Self::new(library, source, cache, input, files, lock, Some(overrides))
    }

    /// `files` holds the input file, key, and source fields of each file.
    fn new(
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
        input: &'a Input,
        files: Vec<(usize, FileKey, Fields)>,
        mut lock: Lock,
        overrides: Option<String>,
    ) -> Result<Self> {
        let schema = library.kind.schema();
        let staged = staging(&input.dir);
        lock.item.path = staged.clone();
        for (i, key, fields) in &files {
            let name = input.files[*i].name.file_name().unwrap_or_default();
            // The real one is calculated from the copy.
            let unknown = ContentHash::digest("none", &[]);
            lock.hashes.insert(key.clone(), unknown);
            lock.item.files.push(File {
                key: key.clone(),
                name: name.to_string_lossy().into_owned(),
                fields: fields.clone(),
                extra: Vec::new(),
            });
        }

        let invalid = |e| Error::invalid(&input.dir, e);
        let parsed = Overrides::parse(
            &library.root,
            &lock,
            overrides.as_deref(),
            schema,
        )?;
        let mut desired =
            desired(library, lock.item.clone(), &parsed).map_err(invalid)?;
        desired.path = folders::settle(&library.root, &staged, &desired.path)?;
        let beside: Vec<_> = input
            .others
            .iter()
            .filter_map(|path| path.iter().next())
            .map(|name| name.to_string_lossy().into_owned())
            .collect();
        check_free(library, &staged, &desired, &beside).map_err(invalid)?;

        let current = Item {
            path: desired.path.clone(),
            fields: Fields::new(),
            files: files
                .iter()
                .map(|(i, key, _)| File {
                    key: key.clone(),
                    name: input.files[*i].name.to_string_lossy().into_owned(),
                    fields: input.files[*i].fields.clone(),
                    extra: input.media[*i].extra.clone(),
                })
                .collect(),
        };
        let mut warnings = Vec::new();
        let id = &lock.metadata;
        let offers = match input.cover {
            Some(_) => Some(Vec::new()),
            None => {
                ask(library, source, id, &beside, true, &parsed, &mut warnings)
            }
        };
        let paths: Vec<_> = files
            .iter()
            .map(|(i, _, _)| input.dir.join(&input.files[*i].name))
            .collect();
        let hashes = files.iter().zip(&paths).map(|((i, _, _), path)| {
            Ok(match &input.media[*i].hash {
                FileHash::Quick(hash) => Some(hash.clone()),
                FileHash::Slow => Some(library.kind.hash(path)?),
                FileHash::Unstable => None,
            })
        });
        let hashes: Vec<_> = hashes.collect::<Result<_>>()?;
        let on_disk = files.iter().zip(&paths).zip(&hashes);
        let on_disk = on_disk.map(|(((i, _, _), path), hash)| OnDisk {
            path,
            hash: hash.as_ref(),
            stat: input.media[*i].stat,
        });
        let on_disk: Vec<_> = on_disk.collect();
        let folder = Folder {
            dir: &input.dir,
            item: &current,
            files: &on_disk,
            others: &beside,
            offers: offers.as_deref(),
            cover: input.cover.as_ref(),
            importing: true,
            cache,
        };
        let (changes, additions) =
            compare(library, &parsed, &folder, &mut desired)
                .map_err(|e| Error::invalid(&input.dir, e))?;
        for (file, desired) in lock.item.files.iter_mut().zip(&desired.files) {
            file.name.clone_from(&desired.name);
        }
        warnings.extend(additions.warnings);
        let left_out = additions.left_out.into_iter();
        Ok(Import {
            input,
            changes,
            target: desired.path,
            lengths: Vec::new(),
            absent: Vec::new(),
            warnings,
            unused: additions.unused,
            lock,
            overrides,
            order: files.into_iter().map(|(i, _, _)| i).collect(),
            new: additions.files,
            left_out: left_out.map(|file| file.name.into()).collect(),
        })
    }

    /// The new item's images, if they are to be drawn.
    pub fn previews(
        &self,
        library: &Library,
        previews: &mut Previews,
    ) -> Vec<Preview> {
        previews.of(library.kind, &self.changes, &self.new)
    }

    /// Whether the item gets a cover file that the user didn't choose.
    pub fn chose_cover(&self) -> bool {
        self.input.cover.is_none() && !self.new.is_empty()
    }

    /// Adds the item to the library, and returns its path. It is finished in
    /// a staging folder and then moved into place, so a crash leaves either
    /// all of it or nothing.
    pub fn run(
        &self,
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
    ) -> Result<PathBuf> {
        let staged = library.root.join(&self.lock.item.path);
        let marker = staged.join(DIR);
        fs::create_dir_all(&marker).map_err(|e| Error::io(&marker, e))?;
        let _guard = Guard::take(&staged)?;
        let result = self.build(library, source, cache, &staged);
        if result.is_err() {
            let _ = fs::remove_dir_all(&staged);
            folders::remove_empty_parents(&library.root, &self.lock.item.path);
        }
        result
    }

    fn build(
        &self,
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
        staged: &Path,
    ) -> Result<PathBuf> {
        clear(staged)?;
        let mut lock = self.lock.clone();
        for (file, i) in lock.item.files.iter().zip(&self.order) {
            let from = self.input.dir.join(&self.input.files[*i].name);
            let to = staged.join(&file.name);
            if Stat::of(&from)? != self.input.media[*i].stat {
                return Err(Error::Changed(from));
            }
            copy(&from, &to)?;
            source.verify(&to).map_err(|e| Error::invalid(&from, e))?;
            lock.hashes
                .insert(file.key.clone(), library.kind.hash(&to)?);
        }
        for name in &self.input.others {
            if !self.left_out.contains(name) {
                copy(&self.input.dir.join(name), &staged.join(name))?;
            }
        }
        let unfinished = files::create_staging(staged)?;
        for new in &self.new {
            create(staged, new, &unfinished)?;
        }
        let texts = Texts {
            lock: lock.to_text(library.kind.schema()),
            overrides: self.overrides.clone(),
        };
        let nothing = Texts {
            lock: String::new(),
            overrides: None,
        };
        texts.save(staged, &nothing)?;

        // The copies already have their new names, and the folder the files
        // that were approved, so the item must need no others.
        let plan = plan(library, cache, &lock.item.path)?;
        let renamed =
            |change: &&Change| matches!(change, Change::Rename { .. });
        let added = |change: &&Change| matches!(change, Change::File { .. });
        let approved = self.changes.iter();
        if plan.desired.path != self.target
            || !plan
                .changes
                .iter()
                .filter(|c| !renamed(c))
                .eq(approved.filter(|c| !renamed(c) && !added(c)))
        {
            return Err(Error::Changed(self.input.dir.clone()));
        }
        apply_held(library, cache, &plan)
    }
}

/// Where an input is put together, relative to the library root. It is always
/// the same, so that importing again replaces what a crash left there.
fn staging(input: &Path) -> PathBuf {
    let id = Md5::digest(input.as_os_str().as_encoded_bytes());
    let id = ContentHash::digest("md5", &id);
    [DIR, "import", id.hex()].iter().collect()
}

/// Empties a staging folder, except for the folder its guard is on.
fn clear(staged: &Path) -> Result<()> {
    let clear = |dir: &Path| {
        for entry in fs::read_dir(dir)? {
            let entry = entry?;
            if entry.file_name() == DIR {
                continue;
            }
            match entry.file_type()?.is_dir() {
                true => fs::remove_dir_all(entry.path())?,
                false => fs::remove_file(entry.path())?,
            }
        }
        Ok(())
    };
    for dir in [staged, &staged.join(DIR)] {
        clear(dir).map_err(|e| Error::io(dir, e))?;
    }
    Ok(())
}

/// Copies a file to a new one, and checks that it reads back the same.
fn copy(from: &Path, to: &Path) -> Result<()> {
    if let Some(dir) = to.parent() {
        fs::create_dir_all(dir).map_err(|e| Error::io(dir, e))?;
    }
    let mut source = fs::File::open(from).map_err(|e| Error::io(from, e))?;
    let mut hash = Md5::new();
    let mut write = || {
        let mut file = fs::File::create_new(to)?;
        each_block(&mut source, |block| {
            hash.update(block);
            file.write_all(block)
        })?;
        file.sync_all()?;
        let mut copied = Md5::new();
        each_block(&mut fs::File::open(to)?, |block| {
            copied.update(block);
            Ok(())
        })?;
        Ok(copied.finalize())
    };
    let copied = write().map_err(|e| Error::io(to, e))?;
    if copied != hash.finalize() {
        return Err(Error::invalid(to, "didn't read back as written"));
    }
    crash_point();
    Ok(())
}

fn each_block(
    file: &mut impl Read,
    mut each: impl FnMut(&[u8]) -> std::io::Result<()>,
) -> std::io::Result<()> {
    let mut buffer = vec![0; 1 << 20];
    loop {
        match file.read(&mut buffer)? {
            0 => return Ok(()),
            n => each(&buffer[..n])?,
        }
    }
}

/// The date in UTC.
pub fn today() -> Datetime {
    let now = SystemTime::now().duration_since(UNIX_EPOCH);
    let days = now.map_or(0, |d| d.as_secs() / 86400);
    let (year, month, day) = date(days);
    Datetime {
        date: Some(Date { year, month, day }),
        time: None,
        offset: None,
    }
}

/// The date a number of days after 1970-01-01.
fn date(mut days: u64) -> (u16, u8, u8) {
    let mut year = 1970;
    let leap = |y: u16| {
        y.is_multiple_of(4) && !y.is_multiple_of(100) || y.is_multiple_of(400)
    };
    while days >= 365 + u64::from(leap(year)) {
        days -= 365 + u64::from(leap(year));
        year += 1;
    }
    let february = 28 + u64::from(leap(year));
    let mut month = 1;
    for length in [31, february, 31, 30, 31, 30, 31, 31, 30, 31, 30] {
        if days < length {
            break;
        }
        days -= length;
        month += 1;
    }
    (year, month, days as u8 + 1)
}

#[cfg(test)]
mod tests {
    use super::date;

    #[test]
    fn dates() {
        assert_eq!(date(0), (1970, 1, 1));
        assert_eq!(date(11_016), (2000, 2, 29));
        assert_eq!(date(11_017), (2000, 3, 1));
        assert_eq!(date(20_812), (2026, 12, 25));
        assert_eq!(date(20_818), (2026, 12, 31));
        assert_eq!(date(20_819), (2027, 1, 1));
    }
}
