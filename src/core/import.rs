//! Adds new items to a library.

use std::cell::Cell;
use std::collections::BTreeMap;
use std::fs;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use md5::{Digest, Md5};
use toml_edit::{Date, Datetime};

use super::apply::{Guard, apply_held, create};
use super::cache::Cache;
use super::config::{
    DIR, Lock, NO_METADATA, Overrides, Texts, refuse_synced, toml_value,
};
use super::diff::{Change, diff};
use super::edit::{edited, to_edit};
use super::files::{self, Stat, crash_point, exists};
use super::plan::{
    ask, check_free, compare, desired, plan, settings, wants_offers,
};
use super::update::{Length, compare_lengths};
use super::{
    ContentHash, Entry, Error, Fields, File, FileHash, FileKey, Folder, Hashed,
    InputFile, Item, Library, NewFile, Offer, OnDisk, Preview, Previews,
    Result, Role, Scope, Source, Unused, Value, folders, in_parallel,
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
/// only read once, so what is approved is what is used. If overrides can still
/// be set, whether the settings allow a cover is only checked with them.
pub fn chosen_cover(
    library: &Library,
    path: &Path,
    editable: bool,
) -> Result<Offer> {
    let kind = library.kind;
    let settings = kind.schema().settings(&[&library.normalize]);
    let resolved = fs::canonicalize(path).map_err(|e| Error::io(path, e))?;
    refuse_from_synced(&resolved)?;
    let bytes = fs::read(&resolved).map_err(|e| Error::io(path, e))?;
    if !editable {
        kind.allows_cover(&settings).map_err(|e| e.within(path))?;
    }
    let data = kind.check_cover(bytes).map_err(|e| e.within(path))?;
    Ok(Offer {
        from: path.to_string_lossy().into_owned(),
        data,
    })
}

/// Refuses input that is in a synced library. The path must be resolved.
fn refuse_from_synced(path: &Path) -> Result<()> {
    path.ancestors().try_for_each(refuse_synced)
}

/// What core needs to know of a file besides its fields.
struct Media {
    extra: Vec<(String, Value)>,
    hash: Option<ContentHash>,
    maybe_cut: bool,
    warnings: Vec<String>,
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
        refuse_from_synced(&dir)?;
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
            let hashed = match data.hash {
                FileHash::Unstable => None,
                FileHash::Quick(hash) if data.length.is_some() => {
                    Some(hash.into())
                }
                _ => Some(library.kind.hash(&path)?),
            };
            let counted = hashed.as_ref().and_then(|h: &Hashed| h.length);
            input.files.push(InputFile {
                name,
                fields: data.fields,
                length: data.length.or(counted),
            });
            input.media.push(Media {
                extra: data.extra,
                warnings: data.warnings,
                maybe_cut: hashed.as_ref().is_some_and(|h| h.maybe_cut),
                hash: hashed.map(|h| h.hash),
                stat,
            });
        }
        Ok(input)
    }

    /// Warns about files that could be cut short, from the index of each one
    /// and the length its entry says.
    fn unchecked(
        &self,
        files: impl Iterator<Item = (usize, Option<Duration>)>,
    ) -> Vec<String> {
        files
            .filter(|(i, entry)| self.media[*i].maybe_cut && entry.is_none())
            .map(|(i, _)| {
                let name = self.files[i].name.display();
                format!("can't tell whether {name} is complete")
            })
            .collect()
    }
}

/// Lists the files below a folder in order of name. Hidden ones, such as
/// `.DS_Store`, are left out. A synced library among them is an error.
fn walk(root: &Path, below: &Path, out: &mut Vec<PathBuf>) -> Result<()> {
    let dir = root.join(below);
    refuse_synced(&dir)?;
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

/// What the metadata source had for an entry, or `None` if asking failed, and
/// warnings about it.
type Offered = (Option<Vec<Offer>>, Vec<String>);

/// An input with its metadata, whose overrides can still be edited.
pub struct Draft<'a> {
    input: &'a Input,
    /// Has no real hashes. Its files have the names of the input's until their
    /// new ones are known.
    lock: Lock,
    /// These can always be parsed.
    overrides: Option<String>,
    edited: bool,
    /// Which input file each of the item's files is.
    order: Vec<usize>,
    lengths: Vec<Length>,
    absent: Vec<FileKey>,
    /// Warnings about files that could be cut short.
    unchecked: Vec<String>,
    /// Kept, so that nothing is downloaded again after an edit. `None` until
    /// it is needed.
    offered: Option<Offered>,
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
    /// What the item will be.
    desired: Item,
    /// Which input file each of the item's files is.
    order: Vec<usize>,
    /// Files that are added to the input's.
    new: Vec<NewFile>,
    /// The input's files that aren't copied.
    left_out: Vec<PathBuf>,
}

impl<'a> Draft<'a> {
    /// Imports the input as an entry in the metadata source.
    pub fn matched(
        library: &Library,
        source: &dyn Source,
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
        let expected = |key: &FileKey| {
            let part = entry.parts.iter().find(|p| p.key == *key);
            part.and_then(|p| p.length)
        };
        let lengths = compare_lengths(files.iter().map(|(file, key, _)| {
            (key, input.files[*file].length, expected(key))
        }));
        let unchecked = input.unchecked(
            files.iter().map(|(file, key, _)| (*file, expected(key))),
        );
        let lock = Lock {
            metadata: entry.id.clone(),
            fetched: Some(today()),
            item: Item {
                path: PathBuf::new(),
                fields: entry.fields.clone(),
                files: Vec::new(),
            },
            hashes: BTreeMap::new(),
            ids,
        };
        Ok(Draft {
            lengths,
            absent,
            unchecked,
            ..Self::new(library, input, files, lock, None)
        })
    }

    /// Imports the input without an entry. The values of its files become
    /// overrides.
    pub fn unmatched(
        library: &Library,
        source: &dyn Source,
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
        let unchecked = input.unchecked(files.iter().map(|f| (f.0, None)));
        Ok(Draft {
            unchecked,
            ..Self::new(library, input, files, lock, Some(overrides))
        })
    }

    /// `files` holds the input file, key, and source fields of each file.
    fn new(
        library: &Library,
        input: &'a Input,
        files: Vec<(usize, FileKey, Fields)>,
        mut lock: Lock,
        overrides: Option<String>,
    ) -> Self {
        lock.item.path = staging(&input.dir);
        let mut order = Vec::new();
        for (i, key, fields) in files {
            let name = &input.files[i].name;
            let name = match library.kind.conversion(name) {
                Some(to) => name.with_extension(to.extension),
                None => name.clone(),
            };
            let name = name.file_name().unwrap_or_default();
            // The real one is calculated from the copy.
            let unknown = ContentHash::digest("none", &[]);
            lock.hashes.insert(key.clone(), unknown);
            lock.item.files.push(File {
                key,
                name: name.to_string_lossy().into_owned(),
                fields,
                extra: Vec::new(),
            });
            order.push(i);
        }
        Draft {
            input,
            lock,
            overrides,
            edited: false,
            order,
            lengths: Vec::new(),
            absent: Vec::new(),
            unchecked: Vec::new(),
            offered: None,
        }
    }

    fn parse(
        &self,
        library: &Library,
        text: Option<&str>,
    ) -> Result<Overrides> {
        let schema = library.kind.schema();
        let parsed = Overrides::parse(&library.root, &self.lock, text, schema);
        // They have no path yet.
        parsed.map_err(|e| match e {
            Error::Invalid { problem, .. } => invalid_overrides(problem),
            e => e,
        })
    }

    /// The overrides, as `Edit` shows them.
    pub fn to_edit(&self, library: &Library) -> Result<String> {
        let text = self.overrides.as_deref();
        let overrides = self.parse(library, text)?;
        to_edit(library, &self.lock, text.unwrap_or_default(), &overrides)
    }

    /// Takes the overrides that the user saved, if they can be parsed. Returns
    /// whether they are different.
    pub fn edit(&mut self, library: &Library, saved: &str) -> Result<bool> {
        let old = self.overrides.as_deref().unwrap_or_default();
        let Some(text) = edited(old, saved).map_err(invalid_overrides)? else {
            return Ok(false);
        };
        self.parse(library, Some(&text))?;
        self.overrides = Some(text).filter(|text| !text.trim().is_empty());
        self.edited = true;
        Ok(true)
    }

    /// The overrides, if the user edited them.
    pub fn edited(&self) -> Option<&str> {
        let text = self.overrides.as_deref().unwrap_or_default();
        self.edited.then_some(text)
    }

    /// Works out the new item, from the input as it was read and the overrides
    /// as they are now.
    pub fn import(
        &mut self,
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
    ) -> Result<Import<'a>> {
        let input = self.input;
        let lock = self.lock.clone();
        let staged = &lock.item.path;
        let parsed = self.parse(library, self.overrides.as_deref())?;
        let settings = settings(library, &parsed);
        if let Some(cover) = &input.cover {
            let allowed = library.kind.allows_cover(&settings);
            allowed.map_err(|e| e.within(Path::new(&cover.from)))?;
        }

        let within = |e: Error| e.within(&input.dir);
        let mut desired =
            desired(library, lock.item.clone(), &parsed).map_err(within)?;
        desired.path = folders::settle(&library.root, staged, &desired.path)?;
        let beside: Vec<_> = input
            .others
            .iter()
            .filter_map(|path| path.iter().next())
            .map(|name| name.to_string_lossy().into_owned())
            .collect();
        check_free(library, staged, &desired, &beside).map_err(within)?;

        let keys = lock.item.files.iter().map(|file| &file.key);
        let files: Vec<_> = self
            .order
            .iter()
            .map(|i| (&input.files[*i], &input.media[*i]))
            .collect();
        let current = Item {
            path: desired.path.clone(),
            fields: Fields::new(),
            files: files
                .iter()
                .zip(keys)
                .map(|((file, media), key)| File {
                    key: key.clone(),
                    name: file.name.to_string_lossy().into_owned(),
                    fields: file.fields.clone(),
                    extra: media.extra.clone(),
                })
                .collect(),
        };
        let mut warnings = Vec::new();
        for (file, media) in &files {
            let name = file.name.display();
            let of_file = media.warnings.iter();
            warnings
                .extend(of_file.map(|problem| format!("{name}: {problem}")));
        }
        let id = &lock.metadata;
        let offers = if input.cover.is_none()
            && wants_offers(library, id, &beside, true, &settings)
        {
            let (offers, problems) = self.offered.get_or_insert_with(|| {
                let mut problems = Vec::new();
                let offers = ask(
                    library,
                    source,
                    id,
                    &beside,
                    true,
                    &parsed,
                    &mut problems,
                );
                (offers, problems)
            });
            warnings.extend(problems.iter().cloned());
            offers.as_deref()
        } else {
            Some(&[][..])
        };
        let paths: Vec<_> = files
            .iter()
            .map(|(file, _)| input.dir.join(&file.name))
            .collect();
        let on_disk = files.iter().zip(&paths);
        let on_disk = on_disk.map(|((_, media), path)| OnDisk {
            path,
            hash: media.hash.as_ref(),
            stat: media.stat,
        });
        let on_disk: Vec<_> = on_disk.collect();
        let folder = Folder {
            dir: &input.dir,
            item: &current,
            files: &on_disk,
            others: &beside,
            offers,
            cover: input.cover.as_ref(),
            importing: true,
            cache,
        };
        let (changes, additions) =
            compare(library, &parsed, &folder, &mut desired).map_err(within)?;
        let names = desired.files.iter().map(|file| &file.name);
        for (file, name) in self.lock.item.files.iter_mut().zip(names) {
            file.name.clone_from(name);
        }
        warnings.extend(additions.warnings);
        warnings.extend(self.unchecked.iter().cloned());
        let left_out = additions.left_out.into_iter();
        Ok(Import {
            input,
            changes,
            target: desired.path.clone(),
            lengths: self.lengths.clone(),
            absent: self.absent.clone(),
            warnings,
            unused: additions.unused,
            lock: self.lock.clone(),
            overrides: self.overrides.clone(),
            desired,
            order: self.order.clone(),
            new: additions.files,
            left_out: left_out.map(|file| file.name.into()).collect(),
        })
    }
}

fn invalid_overrides(problem: String) -> Error {
    Error::invalid(Path::new("overrides.toml"), problem)
}

impl Import<'_> {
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

    /// What will be done to the item's files besides copying them, and to how
    /// many.
    pub fn conversions(&self, library: &Library) -> Vec<(&'static str, usize)> {
        let mut counts = BTreeMap::new();
        for i in &self.order {
            let name = &self.input.files[*i].name;
            if let Some(to) = library.kind.conversion(name) {
                *counts.entry(to.what).or_insert(0) += 1;
            }
        }
        counts.into_iter().collect()
    }

    /// Adds the item to the library. Returns its path, and how many bytes were
    /// saved by converting files, or 0 if they grew. It is finished in a
    /// staging folder and then moved into place, so a crash leaves either all
    /// of it or nothing.
    pub fn run(
        &self,
        library: &Library,
        source: &dyn Source,
        cache: &Cache,
    ) -> Result<(PathBuf, u64)> {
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
    ) -> Result<(PathBuf, u64)> {
        clear(staged)?;
        let mut lock = self.lock.clone();
        for (file, i) in lock.item.files.iter().zip(&self.order) {
            let (input, media) = (&self.input.files[*i], &self.input.media[*i]);
            let from = self.input.dir.join(&input.name);
            let to = staged.join(copy_name(library, &input.name, &file.name));
            if Stat::of(&from)? != media.stat {
                return Err(Error::Changed(from));
            }
            copy(&from, &to)?;
            let problem = source.verify(&to);
            if let Some(problem) =
                problem.unwrap_or_else(|e| Some(e.to_string()))
            {
                return Err(Error::invalid(&from, problem));
            }
            // The changes that were approved are from what was read then.
            let data = library.kind.read(&to)?;
            let hash = library.kind.hash(&to)?.hash;
            if data.fields != input.fields
                || data.extra != media.extra
                || media.hash.as_ref().is_some_and(|e| *e != hash)
            {
                return Err(Error::Changed(from));
            }
            lock.hashes.insert(file.key.clone(), hash);
        }
        let unfinished = files::create_staging(staged)?;
        let saved = self.convert(library, staged, &unfinished, &mut lock)?;
        for name in &self.input.others {
            if !self.left_out.contains(name) {
                let to = staged.join(name);
                let dir = to.parent().unwrap_or(staged);
                fs::create_dir_all(dir).map_err(|e| Error::io(dir, e))?;
                copy(&self.input.dir.join(name), &to)?;
            }
        }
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

        // Converting can lose fields, so this compares what the item will be,
        // and not the changes. What the input held was compared above. The
        // folder has the files that were approved, and must need no others.
        let plan = plan(library, cache, &lock.item.path)?;
        let schema = library.kind.schema();
        let added = |change: &Change| matches!(change, Change::File { .. });
        if !diff(schema, &self.desired, &plan.desired).is_empty()
            || !diff(schema, &plan.desired, &self.desired).is_empty()
            || plan.changes.iter().any(added)
        {
            return Err(Error::Changed(self.input.dir.clone()));
        }
        Ok((apply_held(library, cache, &plan)?, saved))
    }

    /// Replaces copies by what the kind converts them to, once that is known
    /// to hold the same. Returns how many bytes that saves, or 0 if they grew.
    fn convert(
        &self,
        library: &Library,
        staged: &Path,
        unfinished: &Path,
        lock: &mut Lock,
    ) -> Result<u64> {
        let kind = library.kind;
        let io = |e| Error::io(unfinished, e);
        // A new one each time, since a program that an interrupted run started
        // may still be writing.
        let dir = tempfile::tempdir_in(unfinished).map_err(io)?;
        let files = lock.item.files.iter().zip(&self.order);
        let jobs: Vec<_> = files
            .map(|(file, i)| (file, &lock.hashes[&file.key], *i))
            .filter(|(.., i)| {
                kind.conversion(&self.input.files[*i].name).is_some()
            })
            .collect();
        let what = format!("converting {}", self.target.display());
        let converted = in_parallel(&what, jobs.len(), |job| {
            let (file, hash, i) = jobs[job];
            let (input, media) = (&self.input.files[i], &self.input.media[i]);
            let copy = staged.join(copy_name(library, &input.name, &file.name));
            let finished = staged.join(&file.name);
            let to = dir.path().join(&file.name);
            let convert = || {
                let before = Stat::of(&copy)?.size;
                kind.convert(&copy, &to)?;
                kind.check_converted(&copy, hash, &to)?;
                // It can hold less than the input, but anything else hasn't
                // been approved.
                let data = kind.read(&to)?;
                let mut fields = data.fields.iter();
                let mut extra = data.extra.iter();
                if !fields.all(|(name, v)| input.fields.get(name) == Some(v))
                    || !extra.all(|extra| media.extra.contains(extra))
                {
                    return Err(Error::Other(
                        "converting it added metadata".into(),
                    ));
                }
                let hash = kind.hash(&to)?.hash;
                files::flush_path(&to)?;
                crash_point();
                let after = Stat::of(&to)?.size;
                files::publish(&to, &finished)?;
                if copy != finished {
                    fs::remove_file(&copy).map_err(|e| Error::io(&copy, e))?;
                }
                Ok((file.key.clone(), hash, before, after))
            };
            let from = self.input.dir.join(&input.name);
            convert().map_err(|e| Error::invalid(&from, e))
        })?;
        let (mut old, mut new) = (0_u64, 0);
        for (key, hash, before, after) in converted {
            lock.hashes.insert(key, hash);
            old += before;
            new += after;
        }
        Ok(old.saturating_sub(new))
    }
}

/// The name of a file's copy. One that will be converted keeps its extension
/// until then, since that says what it is.
fn copy_name(library: &Library, input: &Path, name: &str) -> PathBuf {
    let ext = input.extension().unwrap_or_default().to_ascii_lowercase();
    match library.kind.conversion(input) {
        Some(_) => Path::new(name).with_extension(ext),
        None => name.into(),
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
pub(super) fn copy(from: &Path, to: &Path) -> Result<()> {
    let mut source = fs::File::open(from).map_err(|e| Error::io(from, e))?;
    let mut hash = Md5::new();
    // Which of the two an error is about.
    let at = Cell::new(to);
    let mut write = || {
        let mut file = fs::File::create_new(to)?;
        at.set(from);
        files::check_bad(from)?;
        each_block(&mut source, |block| {
            at.set(to);
            hash.update(block);
            file.write_all(block)?;
            at.set(from);
            Ok(())
        })?;
        at.set(to);
        files::flush(&file)?;
        let mut copied = Md5::new();
        each_block(&mut fs::File::open(to)?, |block| {
            copied.update(block);
            Ok(())
        })?;
        Ok(copied.finalize())
    };
    let copied = write().map_err(|e| Error::io(at.get(), e))?;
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
