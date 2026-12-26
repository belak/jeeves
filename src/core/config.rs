//! Reads the TOML files in `.jeeves` folders.

use std::collections::{BTreeMap, BTreeSet, HashSet};
use std::fs;
use std::io::{self, ErrorKind};
use std::path::{Path, PathBuf};

use toml_edit::{
    Array, Datetime, Document, DocumentMut, Table, TableLike, value,
};

use super::files::{exists, inside, same, write_small};
use super::names::Names;
use super::{
    ContentHash, Error, Fields, File, FileKey, Item, Kind, Result, Role,
    Schema, Scope, SyncSettings, Type, Value,
};

pub const DIR: &str = ".jeeves";
pub(super) const VERSION: i64 = 1;

/// The fields templates see.
pub(super) const NAME_ROLES: &[Role] =
    &[Role::Stored, Role::Derived, Role::NameOnly];

/// Finds a kind by the name library.toml gives it.
pub type FindKind = fn(&str) -> Option<&'static dyn Kind>;

pub struct Library {
    pub root: PathBuf,
    pub kind: &'static dyn Kind,
    /// What library.toml calls the kind.
    kind_name: String,
    pub normalize: BTreeMap<String, String>,
    pub names: Names,
    /// The library that this one is a copy of, if it is a synced one.
    pub sync_from: Option<PathBuf>,
    /// What its files are converted to. `None` if they are copied as they are.
    pub convert: Option<String>,
    /// The `[sync]` settings of a synced library.
    pub sync: SyncSettings,
}

/// What is below a folder of a library, relative to the root.
#[derive(Debug, Default, PartialEq, Eq)]
pub struct Walked {
    /// All items, even those that hold others.
    pub items: Vec<PathBuf>,
    /// Items that hold another one, which is an error, and the first of those.
    pub nested: BTreeMap<PathBuf, PathBuf>,
    /// Folders with a `.jeeves` folder but no lockfile, which aren't items.
    pub unlocked: BTreeSet<PathBuf>,
    /// Folders with media that aren't items, and aren't in one either. One of
    /// those can be an item that lost its `.jeeves` folder.
    pub stray: BTreeSet<PathBuf>,
    /// Folders that can't be read, so items in them aren't known.
    pub unreadable: Vec<PathBuf>,
}

impl Walked {
    /// Whether an item could be at `path` without being found.
    pub fn is_hidden(&self, path: &Path) -> bool {
        self.unreadable.iter().any(|dir| path.starts_with(dir))
    }
}

impl Library {
    /// Finds the library holding `start`, looking upward from it.
    pub fn find(start: &Path, find_kind: FindKind) -> Result<Self> {
        let start = fs::canonicalize(start).map_err(|e| Error::io(start, e))?;
        let root = start
            .ancestors()
            .find(|dir| library_path(dir).is_file())
            .ok_or_else(|| Error::invalid(&start, "not inside a library"))?;
        Self::load(root, find_kind)
    }

    /// Opens the library whose root is `root`, which must be resolved.
    fn load(root: &Path, find_kind: FindKind) -> Result<Self> {
        let path = library_path(root);
        let doc = parse(&path)?;
        let top = Section::top(&path, &doc)?;
        top.only(&[
            "version",
            "kind",
            "sync_from",
            "convert",
            "sync",
            "normalize",
            "names",
        ])?;

        let name = top.string("kind")?;
        let kind = find_kind(&name)
            .ok_or_else(|| top.error(format!("unknown kind: {name}")))?;
        let schema = kind.schema();
        let (sync_from, convert, sync) = sync_settings(&top, root, kind)?;

        let names = top
            .table("names")?
            .ok_or_else(|| top.error("names is missing"))?;
        names.only(&["path", "file", "ascii"])?;
        let folders = names
            .table
            .get("path")
            .and_then(|v| v.as_array())
            .and_then(|a| {
                a.iter()
                    .map(|v| v.as_str().map(str::to_owned))
                    .collect::<Option<Vec<_>>>()
            })
            .filter(|folders| !folders.is_empty())
            .ok_or_else(|| names.error("path must be a list of templates"))?;
        let file = names.string("file")?;
        let ascii = match names.table.get("ascii") {
            Some(value) => value
                .as_bool()
                .ok_or_else(|| names.error("ascii must be true or false"))?,
            None => false,
        };
        let names = Names::new(&folders, &file, ascii, schema)
            .map_err(|e| names.error(e))?;

        Ok(Library {
            root: root.to_owned(),
            kind,
            kind_name: name,
            normalize: settings(&top, schema)?,
            names,
            sync_from,
            convert,
            sync,
        })
    }

    /// Opens the library whose root is `root`.
    fn open(root: &Path, find_kind: FindKind) -> Result<Self> {
        let root = fs::canonicalize(root).map_err(|e| Error::io(root, e))?;
        if !library_path(&root).is_file() {
            return Err(Error::invalid(&root, "not the root of a library"));
        }
        Self::load(&root, find_kind)
    }

    /// Opens the library at `from` for this synced one to read.
    pub fn open_source(
        &self,
        from: &Path,
        find_kind: FindKind,
    ) -> Result<Self> {
        let source = Self::open(from, find_kind)?;
        let (kind, other) = (&self.kind_name, &source.kind_name);
        if other != kind {
            return Err(Error::invalid(
                &source.root,
                format!("is a library of {other}, not {kind}"),
            ));
        }
        check_apart(&self.root, &source.root)?;
        Ok(source)
    }

    /// The path of a folder from the root.
    pub fn relative(&self, dir: &Path) -> Result<PathBuf> {
        let dir = fs::canonicalize(dir).map_err(|e| Error::io(dir, e))?;
        let relative = dir.strip_prefix(&self.root).map_err(|_| {
            let root = self.root.display();
            Error::invalid(&dir, format!("not in the library {root}"))
        })?;
        Ok(relative.to_owned())
    }

    /// Finds the item holding `start`, or else the items below it. Paths
    /// are relative to the root.
    pub fn items(&self, start: &Path) -> Result<Walked> {
        let relative = &self.relative(start)?;
        let mut walked = Walked::default();
        for dir in relative.ancestors() {
            if self.is_item(dir)? {
                walked.items.push(dir.to_owned());
                return Ok(walked);
            }
        }
        self.walk(relative, None, &mut |_| Ok(true), &mut walked)?;
        if let Some((outer, inner)) = walked.nested.first_key_value() {
            let outer = outer.display();
            return Err(Error::invalid(
                inner,
                format!("is an item inside another one, {outer}"),
            ));
        }
        // The root of another library has no lockfile either.
        let is_root =
            |dir: &PathBuf| library_path(&self.root.join(dir)).is_file();
        walked.unlocked.retain(|dir| !is_root(dir));
        Ok(walked)
    }

    /// The item whose folder is `dir`, relative to the root.
    pub fn item(&self, dir: &Path) -> Result<Option<PathBuf>> {
        let dir = fs::canonicalize(dir).map_err(|e| Error::io(dir, e))?;
        let Ok(relative) = dir.strip_prefix(&self.root) else {
            return Ok(None);
        };
        Ok(self.is_item(relative)?.then(|| relative.to_owned()))
    }

    fn is_item(&self, dir: &Path) -> Result<bool> {
        if dir.as_os_str().is_empty() {
            return Ok(false);
        }
        let dir = self.root.join(dir);
        exists(&lock_path(&dir)).map_err(|e| match e {
            // The folder is what the user has to look at.
            Error::Io { source, .. } => Error::io(&dir, source),
            e => e,
        })
    }

    /// Adds the items in `dir` in order of name, leaving out hidden folders.
    /// `inside` is the item `dir` is part of. Folders that `enter` returns false
    /// for are left out with all that is in them, and so are those below `dir`
    /// that the user isn't allowed to read.
    pub(super) fn walk(
        &self,
        dir: &Path,
        inside: Option<&Path>,
        enter: &mut dyn FnMut(&Path) -> Result<bool>,
        walked: &mut Walked,
    ) -> Result<()> {
        let is_item = self.is_item(dir)?;
        if is_item {
            if let Some(outer) = inside {
                let inner = walked.nested.entry(outer.to_owned());
                inner.or_insert_with(|| dir.to_owned());
            }
            walked.items.push(dir.to_owned());
        }

        let path = self.root.join(dir);
        // The library's own root has one too.
        let is_other = !is_item && !dir.as_os_str().is_empty();
        let is_unlocked = is_other && exists(&path.join(DIR))?;
        if is_unlocked {
            walked.unlocked.insert(dir.to_owned());
        }
        let mut has_media = false;
        let mut below = || {
            let mut names = Vec::new();
            for entry in fs::read_dir(&path)? {
                let entry = entry?;
                let name = entry.file_name();
                let hidden = name.as_encoded_bytes().starts_with(b".");
                if hidden {
                    continue;
                }
                let kind = entry.file_type()?;
                if kind.is_dir() {
                    names.push(name);
                } else if kind.is_file() {
                    has_media |= self.kind.is_media(&name.to_string_lossy());
                }
            }
            names.sort();
            Ok(names)
        };
        let names = below().map_err(|e| Error::io(&path, e))?;
        if has_media && is_other && !is_unlocked && inside.is_none() {
            walked.stray.insert(dir.to_owned());
        }
        for name in names {
            let inside = if is_item { Some(dir) } else { inside };
            let below = dir.join(name);
            let result = match enter(&below) {
                Ok(true) => self.walk(&below, inside, enter, walked),
                Ok(false) => Ok(()),
                Err(e) => Err(e),
            };
            match result {
                Err(e) if e.is_denied() => walked.unreadable.push(below),
                result => result?,
            }
        }
        Ok(())
    }
}

/// Makes `dir` the root of a new library.
pub fn init(dir: &Path, kind: &str, find_kind: FindKind) -> Result<PathBuf> {
    let kind = find_kind(kind)
        .ok_or_else(|| Error::Other(format!("unknown kind: {kind}")))?;
    create(&new_root(dir)?, kind.default_config())
}

/// Makes `dir` the root of a new library that is synced from the one whose
/// root is `from`, with the same kind and names.
pub fn init_synced(
    dir: &Path,
    from: &Path,
    find_kind: FindKind,
) -> Result<PathBuf> {
    let source = Library::open(from, find_kind)?;
    let from = source.root;
    let path = library_path(&from);
    let dir = new_root(dir)?;
    check_apart(&dir, &from)?;
    if let Some(below) = library_below(&dir).map_err(|e| Error::io(&dir, e))? {
        let below = below.display();
        return Err(Error::invalid(
            &dir,
            format!("holds another library, {below}"),
        ));
    }
    let from = from
        .to_str()
        .ok_or_else(|| Error::invalid(&from, "path must be UTF-8"))?;

    let doc = parse(&path)?;
    let kind = Section::top(&path, &doc)?.string("kind")?;
    let mut head = DocumentMut::new();
    head["version"] = value(VERSION);
    head["kind"] = value(kind);
    head["sync_from"] = value(from);
    let mut text = head.to_string();
    let offer = offer(source.kind);
    text += &offer;
    // Copied as it is written, to keep its comments.
    let comments = without_offer(&comments_after(&doc, "names"), &offer);
    let mut names = doc.into_mut();
    names.retain(|key, _| key == "names");
    names.set_trailing(match comments.trim_end() {
        "" => String::new(),
        comments => format!("{comments}\n"),
    });
    if let Some(table) = names["names"].as_table_mut() {
        for (mut key, _) in table.iter_mut() {
            let decor = key.leaf_decor_mut();
            if let Some(above) = decor.prefix().and_then(|p| p.as_str()) {
                let above = without_offer(above, &offer);
                decor.set_prefix(above);
            }
        }
    }
    let names = names.to_string();
    let is_above = |line: &&str| {
        let line = line.trim();
        line.is_empty() || line.starts_with('#')
    };
    let above = names.split_inclusive('\n').take_while(is_above);
    let (above, names) = names.split_at(above.map(str::len).sum());
    let names = without_offer(above, &offer) + names;
    text += &format!("\n{}", names.trim_start());
    create(&dir, &text)
}

/// Leaves the lines of an offer out of comments, whatever value they give.
fn without_offer(comments: &str, offer: &str) -> String {
    let bare = |line: &str| -> Option<String> {
        let text = line.trim().strip_prefix('#')?;
        let text = text.trim_start_matches('#').trim();
        let setting = text.split_once('=').map(|(name, _)| name.trim_end());
        Some(setting.unwrap_or(text).to_owned())
    };
    let offered: Vec<_> = offer.lines().filter_map(bare).collect();
    let is_offered =
        |line: &&str| bare(line).is_some_and(|line| offered.contains(&line));
    let lines = comments.split_inclusive('\n');
    lines.filter(|line| !is_offered(line)).collect()
}

/// What the library.toml of a new synced library says about the settings that
/// it can have, as comments.
fn offer(kind: &dyn Kind) -> String {
    let mut text = String::new();
    let formats = kind.sync_formats();
    if let Some(first) = formats.first() {
        text += &format!(
            "# Files are copied as they are unless this is set to one of:\n\
             # {}\n\
             # convert = \"{first}\"\n",
            formats.join(", ")
        );
    }
    let settings = kind.sync_settings();
    if !settings.is_empty() {
        text += "\n# [sync]\n";
    }
    for setting in settings {
        let (name, example) = (setting.name, setting.example);
        text += &format!("# {name} = {example}   # {}\n", setting.help);
    }
    text
}

/// The comments that follow the last value of a table. Those directly above
/// what comes next belong to that, if a blank line sets them apart.
fn comments_after(doc: &Document<String>, table: &str) -> String {
    let end = doc
        .get(table)
        .and_then(|item| item.as_table_like())
        .into_iter()
        .flat_map(|table| table.iter())
        .filter_map(|(_, value)| value.span())
        .map(|span| span.end)
        .max();
    // What is left of the value's own line is part of the table.
    let Some((_, rest)) = end.and_then(|end| doc.raw()[end..].split_once('\n'))
    else {
        return String::new();
    };
    let lines: Vec<_> = rest.lines().map(str::trim_end).collect();
    let is_comment = |line: &&str| {
        let line = line.trim_start();
        line.is_empty() || line.starts_with('#')
    };
    let count = lines.iter().take_while(|line| is_comment(line)).count();
    let mut comments = &lines[..count];
    if count < lines.len()
        && let Some(blank) = comments.iter().rposition(|line| line.is_empty())
    {
        comments = &comments[..blank];
    }
    match comments.join("\n").trim_end() {
        "" => String::new(),
        text => format!("{text}\n"),
    }
}

/// Finds a library below `dir`. Folders that can't be read are left out, such as
/// the `lost+found` of a disk, since `sync` can't write to them either.
fn library_below(dir: &Path) -> io::Result<Option<PathBuf>> {
    let entries = match fs::read_dir(dir) {
        Err(e) if e.kind() == ErrorKind::PermissionDenied => return Ok(None),
        entries => entries?,
    };
    for entry in entries {
        let entry = entry?;
        if !entry.file_type()?.is_dir() {
            continue;
        }
        let below = entry.path();
        if fs::symlink_metadata(library_path(&below)).is_ok() {
            return Ok(Some(below));
        }
        if let Some(found) = library_below(&below)? {
            return Ok(Some(found));
        }
    }
    Ok(None)
}

/// Resolves the folder of a new library, which can't be in another one.
fn new_root(dir: &Path) -> Result<PathBuf> {
    let dir = fs::canonicalize(dir).map_err(|e| Error::io(dir, e))?;
    for above in dir.ancestors() {
        if exists(&library_path(above))? {
            let root = above.display();
            return Err(Error::invalid(
                &dir,
                format!("already in the library {root}"),
            ));
        }
    }
    Ok(dir)
}

/// Writes the library.toml of a new library.
fn create(root: &Path, text: &str) -> Result<PathBuf> {
    let folder = root.join(DIR);
    let path = library_path(root);
    fs::create_dir_all(&folder).map_err(|e| Error::io(&folder, e))?;
    fs::write(&path, text).map_err(|e| Error::io(&path, e))?;
    Ok(path)
}

/// Refuses a synced library that shares files with the one it is from, or with
/// any that one is from in turn, as far as they can be reached. `root` must be
/// resolved.
fn check_apart(root: &Path, from: &Path) -> Result<()> {
    let mut seen: Vec<PathBuf> = Vec::new();
    let mut next = Some(from.to_owned());
    // A library that isn't mounted ends the chain.
    while let Some(from) = next.and_then(|from| fs::canonicalize(from).ok()) {
        let through = match seen.first() {
            Some(first) => format!(" (through {})", first.display()),
            None => String::new(),
        };
        let shown = from.display();
        if seen.iter().any(|seen| same(seen, &from))
            || !seen.is_empty() && same(root, &from)
        {
            return Err(Error::invalid(
                root,
                format!("sync_from leads in a circle, to {shown}{through}"),
            ));
        }
        if inside(root, &from) || inside(&from, root) {
            return Err(Error::invalid(
                root,
                format!("overlaps the library it syncs from, {shown}{through}"),
            ));
        }
        next = source_of(&from);
        seen.push(from);
    }
    Ok(())
}

/// The `sync_from` of the library whose root is `root`, if it can be read.
fn source_of(root: &Path) -> Option<PathBuf> {
    let doc = parse(&library_path(root)).ok()?;
    let from = PathBuf::from(doc.get("sync_from")?.as_str()?);
    from.is_absolute().then_some(from)
}

/// Refuses `dir` if it is the root of a synced library, even one whose settings
/// aren't valid.
pub fn refuse_synced(dir: &Path) -> Result<()> {
    let path = library_path(dir);
    let text = match fs::read_to_string(&path) {
        Err(e)
            if matches!(
                e.kind(),
                ErrorKind::NotFound | ErrorKind::NotADirectory
            ) =>
        {
            // Nothing is there, or a broken link.
            if fs::symlink_metadata(&path).is_err() {
                return Ok(());
            }
            return Err(Error::invalid(
                &path,
                "is a broken link, so this could be a synced library",
            ));
        }
        text => text.map_err(|e| Error::io(&path, e))?,
    };
    if parse_text(&path, &text)?.contains_key("sync_from") {
        return Err(Error::invalid(
            dir,
            "is a synced library, so its files can't be imported",
        ));
    }
    Ok(())
}

pub(super) fn library_path(root: &Path) -> PathBuf {
    root.join(DIR).join("library.toml")
}

pub fn lock_path(item: &Path) -> PathBuf {
    item.join(DIR).join("lock.toml")
}

pub fn overrides_path(item: &Path) -> PathBuf {
    item.join(DIR).join("overrides.toml")
}

/// The text of the files that say what an item should be.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Texts {
    pub lock: String,
    /// `None` when there is no such file.
    pub overrides: Option<String>,
}

impl Texts {
    /// Reads them from an item's folder.
    pub fn load(dir: &Path) -> Result<Self> {
        let path = overrides_path(dir);
        Ok(Texts {
            lock: read(&lock_path(dir))?,
            overrides: match exists(&path)? {
                true => Some(read(&path)?),
                false => None,
            },
        })
    }

    /// Writes the ones that differ from `before`, which is what `dir` holds.
    /// The lockfile goes first, since the overrides can depend on it.
    pub fn save(&self, dir: &Path, before: &Texts) -> Result<()> {
        if self.lock != before.lock {
            write_small(dir, &lock_path(dir), &self.lock)?;
        }
        if let Some(text) = &self.overrides
            && self.overrides != before.overrides
        {
            write_small(dir, &overrides_path(dir), text)?;
        }
        Ok(())
    }
}

/// The `metadata` of an item that is in no metadata source.
pub const NO_METADATA: &str = "none";

/// An item's lock.toml.
#[derive(Clone)]
pub struct Lock {
    /// The entry's ID in the metadata source, or `NO_METADATA`.
    pub metadata: String,
    pub fetched: Option<Datetime>,
    /// The metadata source's values, before normalizing.
    pub item: Item,
    pub hashes: BTreeMap<FileKey, ContentHash>,
    /// The metadata source's IDs for the files that have one.
    pub ids: BTreeMap<FileKey, String>,
}

impl Lock {
    /// Reads the text of the lockfile of `item`, which is relative to `root`.
    pub fn parse(
        root: &Path,
        item: &Path,
        text: &str,
        schema: &Schema,
    ) -> Result<Self> {
        let path = lock_path(&root.join(item));
        let doc = parse_text(&path, text)?;
        let top = Section::top(&path, &doc)?;
        top.only(&["version", "metadata", "fetched", "item", "file"])?;
        let metadata = top.string("metadata")?;
        let fetched = top.table.get("fetched").and_then(|v| v.as_datetime());

        let mut files = Vec::new();
        let mut hashes = BTreeMap::new();
        let mut ids = BTreeMap::new();
        let mut seen = HashSet::new();
        for (key, section) in top.files()? {
            let name = section.string("name")?;
            if !is_file_name(&name) {
                return Err(section.error("name must be a plain file name"));
            }
            if !seen.insert(name.clone()) {
                return Err(section.error("another file has the same name"));
            }
            let hash = ContentHash::parse(&section.string("hash")?)
                .ok_or_else(|| section.error("hash isn't valid"))?;
            hashes.insert(key.clone(), hash);
            if section.table.contains_key("metadata_id") {
                ids.insert(key.clone(), section.string("metadata_id")?);
            }

            let reserved = ["name", "hash", "metadata_id"];
            files.push(File {
                key,
                name,
                fields: section.lock_fields(schema, &reserved)?,
                extra: Vec::new(),
            });
        }
        if files.is_empty() {
            return Err(top.error("no files are listed"));
        }

        let fields = match top.table("item")? {
            Some(section) => {
                let fields = section.lock_fields(schema, &[])?;
                section.no_file_fields(schema, fields.keys())?;
                fields
            }
            None => Fields::new(),
        };
        Ok(Lock {
            metadata,
            fetched: fetched.copied(),
            item: Item {
                path: item.to_owned(),
                fields,
                files,
            },
            hashes,
            ids,
        })
    }

    pub fn to_text(&self, schema: &Schema) -> String {
        let mut doc = DocumentMut::new();
        doc["version"] = value(VERSION);
        doc["metadata"] = value(&self.metadata);
        if let Some(fetched) = self.fetched {
            doc["fetched"] = value(fetched);
        }
        if !self.item.fields.is_empty() {
            let mut table = Table::new();
            put_fields(&mut table, schema, &self.item.fields);
            doc["item"] = toml_edit::Item::Table(table);
        }
        let mut files = Table::new();
        files.set_implicit(true);
        for file in &self.item.files {
            let mut table = Table::new();
            table["name"] = value(&file.name);
            table["hash"] = value(self.hashes[&file.key].to_string());
            if let Some(id) = self.ids.get(&file.key) {
                table["metadata_id"] = value(id);
            }
            put_fields(&mut table, schema, &file.fields);
            files.insert(&file.key.0, toml_edit::Item::Table(table));
        }
        doc["file"] = toml_edit::Item::Table(files);
        doc.to_string()
    }
}

/// An item's overrides.toml. An empty value clears the field.
#[derive(Default)]
pub struct Overrides {
    pub item: Fields,
    pub files: BTreeMap<FileKey, Fields>,
    pub normalize: BTreeMap<String, String>,
    pub names: NameOverrides,
}

/// Values that only the name templates see.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct NameOverrides {
    pub item: Fields,
    /// These win over the item's.
    pub files: BTreeMap<FileKey, Fields>,
}

impl Overrides {
    /// Reads the text of the overrides of the item `lock` belongs to, if it
    /// has any.
    pub fn parse(
        root: &Path,
        lock: &Lock,
        text: Option<&str>,
        schema: &Schema,
    ) -> Result<Self> {
        let path = overrides_path(&root.join(&lock.item.path));
        let Some(text) = text else {
            return Ok(Self::default());
        };
        let doc = parse_text(&path, text)?;
        // The user writes this file, so its version is optional.
        let top = Section {
            path: &path,
            name: String::new(),
            table: doc.as_table(),
        };
        top.only(&["item", "file", "normalize", "names"])?;

        let mut out = Overrides {
            normalize: settings(&top, schema)?,
            ..Self::default()
        };
        if let Some(section) = top.table("item")? {
            out.item = section.fields(schema, &[], &[Role::Stored])?;
            section.no_file_fields(schema, out.item.keys())?;
        }
        if let Some(section) = top.table("names")? {
            out.names.item = section.fields(schema, &[], NAME_ROLES)?;
            section.no_file_fields(schema, out.names.item.keys())?;
        }
        for (key, section) in top.files()? {
            if !lock.hashes.contains_key(&key) {
                return Err(section.error("no such file in the lockfile"));
            }
            if let Some(names) = section.table("names")? {
                let names = names.fields(schema, &[], NAME_ROLES)?;
                out.names.files.insert(key.clone(), names);
            }
            let fields = section.fields(schema, &["names"], &[Role::Stored])?;
            out.files.insert(key, fields);
        }
        Ok(out)
    }

    /// An overrides.toml that sets these fields.
    pub fn to_text(
        schema: &Schema,
        item: &Fields,
        files: &[(FileKey, Fields)],
    ) -> String {
        let mut doc = DocumentMut::new();
        if !item.is_empty() {
            let mut table = Table::new();
            put_fields(&mut table, schema, item);
            doc["item"] = toml_edit::Item::Table(table);
        }
        let mut tables = Table::new();
        tables.set_implicit(true);
        for (key, fields) in files.iter().filter(|(_, f)| !f.is_empty()) {
            let mut table = Table::new();
            put_fields(&mut table, schema, fields);
            tables.insert(&key.0, toml_edit::Item::Table(table));
        }
        doc["file"] = toml_edit::Item::Table(tables);
        doc.to_string()
    }
}

/// Adds fields to a table, in the schema's order.
pub(super) fn put_fields(table: &mut Table, schema: &Schema, fields: &Fields) {
    for def in schema.fields {
        if let Some(v) = fields.get(def.name) {
            table[def.name] = value(toml_value(v));
        }
    }
}

pub fn toml_value(v: &Value) -> toml_edit::Value {
    match v {
        Value::Text(s) => s.as_str().into(),
        Value::Int(n) => (*n).into(),
        Value::Bool(b) => (*b).into(),
        Value::List(l) => l.iter().collect::<Array>().into(),
        Value::Data(data) => data.label.as_str().into(),
    }
}

pub fn parse(path: &Path) -> Result<Document<String>> {
    parse_text(path, &read(path)?)
}

/// Parses the text of the file at `path`.
fn parse_text(path: &Path, text: &str) -> Result<Document<String>> {
    Document::parse(text.to_owned()).map_err(|e| Error::invalid(path, e))
}

fn read(path: &Path) -> Result<String> {
    fs::read_to_string(path).map_err(|e| Error::io(path, e))
}

/// Whether a name stays inside the folder it is joined to.
pub fn is_file_name(name: &str) -> bool {
    !matches!(name, "" | "." | ".." | DIR) && !name.contains(['/', '\\', '\0'])
}

fn settings(
    top: &Section,
    schema: &Schema,
) -> Result<BTreeMap<String, String>> {
    let mut out = BTreeMap::new();
    let Some(section) = top.table("normalize")? else {
        return Ok(out);
    };
    for (name, _) in section.table.iter() {
        let value = section.string(name)?;
        schema
            .check_setting(name, &value)
            .map_err(|e| section.error(e))?;
        out.insert(name.to_owned(), value);
    }
    Ok(out)
}

/// Reads and checks the settings that only a synced library has.
fn sync_settings(
    top: &Section,
    root: &Path,
    kind: &dyn Kind,
) -> Result<(Option<PathBuf>, Option<String>, SyncSettings)> {
    if !top.table.contains_key("sync_from") {
        for (key, shown) in [("convert", "convert"), ("sync", "[sync]")] {
            if top.table.contains_key(key) {
                return Err(top.error(format!("{shown} needs sync_from")));
            }
        }
        return Ok((None, None, SyncSettings::new()));
    }
    let from = PathBuf::from(top.string("sync_from")?);
    if !from.is_absolute() {
        return Err(top.error("sync_from must be an absolute path"));
    }
    if top.table.contains_key("normalize") {
        return Err(top.error(
            "[normalize] can't be used with sync_from, since the values are \
             already normalized",
        ));
    }
    let mut convert = None;
    if top.table.contains_key("convert") {
        let format = top.string("convert")?;
        let formats = kind.sync_formats();
        if formats.is_empty() {
            return Err(top.error("this kind of library can't use convert"));
        }
        if !formats.contains(&format.as_str()) {
            let formats = formats.join(", ");
            return Err(top.error(format!("convert must be one of: {formats}")));
        }
        convert = Some(format);
    }
    let mut sync = SyncSettings::new();
    if let Some(section) = top.table("sync")? {
        for (name, value) in section.table.iter() {
            let setting = kind
                .sync_settings()
                .iter()
                .find(|setting| setting.name == name)
                .ok_or_else(|| {
                    section.error(format!("unknown setting: {name}"))
                })?;
            let value = setting.parse(value).map_err(|e| section.error(e))?;
            if !value.is_empty() {
                sync.insert(setting.name, value);
            }
        }
    }
    check_apart(root, &from)?;
    Ok((Some(from), convert, sync))
}

/// A TOML table, with where it is for errors.
pub(super) struct Section<'a> {
    path: &'a Path,
    /// The table's heading, empty for the top level.
    name: String,
    pub table: &'a dyn TableLike,
}

impl<'a> Section<'a> {
    /// The top level of a file, once its version is known to be supported.
    pub(super) fn top(
        path: &'a Path,
        doc: &'a Document<String>,
    ) -> Result<Self> {
        let top = Section {
            path,
            name: String::new(),
            table: doc.as_table(),
        };
        match top.table.get("version").and_then(|v| v.as_integer()) {
            Some(VERSION) => Ok(top),
            Some(v) => Err(top.error(format!("unsupported version: {v}"))),
            None => Err(top.error("version is missing")),
        }
    }

    pub(super) fn error(&self, problem: impl std::fmt::Display) -> Error {
        if self.name.is_empty() {
            Error::invalid(self.path, problem)
        } else {
            Error::invalid(self.path, format!("[{}] {problem}", self.name))
        }
    }

    pub(super) fn only(&self, known: &[&str]) -> Result<()> {
        match self.table.iter().find(|(k, _)| !known.contains(k)) {
            Some((key, _)) => Err(self.error(format!("unknown key: {key}"))),
            None => Ok(()),
        }
    }

    pub(super) fn string(&self, key: &str) -> Result<String> {
        self.table
            .get(key)
            .and_then(|v| v.as_str())
            .map(str::to_owned)
            .ok_or_else(|| self.error(format!("{key} must be a string")))
    }

    pub(super) fn table(&self, key: &str) -> Result<Option<Section<'a>>> {
        let Some(value) = self.table.get(key) else {
            return Ok(None);
        };
        let table = value
            .as_table_like()
            .ok_or_else(|| self.error(format!("{key} must be a table")))?;
        let name = match self.name.as_str() {
            "" => key.to_owned(),
            parent => format!("{parent}.{key}"),
        };
        Ok(Some(Section {
            path: self.path,
            name,
            table,
        }))
    }

    /// The tables in the one called `name`, in the order written.
    pub(super) fn tables(
        &self,
        name: &str,
    ) -> Result<Vec<(String, Section<'a>)>> {
        let Some(tables) = self.table(name)? else {
            return Ok(Vec::new());
        };
        let mut out = Vec::new();
        for (key, _) in tables.table.iter() {
            if let Some(mut section) = tables.table(key)? {
                section.name = format!("{name}.\"{key}\"");
                out.push((key.to_owned(), section));
            }
        }
        Ok(out)
    }

    /// The `[file."KEY"]` tables, in the order written.
    pub(super) fn files(&self) -> Result<Vec<(FileKey, Section<'a>)>> {
        let files = self.tables("file")?.into_iter();
        Ok(files.map(|(key, table)| (FileKey(key), table)).collect())
    }

    fn lock_fields(&self, schema: &Schema, skip: &[&str]) -> Result<Fields> {
        let mut fields =
            self.fields(schema, skip, &[Role::Stored, Role::Source])?;
        fields.retain(|_, value: &mut Value| !value.is_empty());
        Ok(fields)
    }

    /// Reads the table's keys as fields, leaving out those in `skip`.
    pub(super) fn fields(
        &self,
        schema: &Schema,
        skip: &[&str],
        roles: &[Role],
    ) -> Result<Fields> {
        let mut out = Fields::new();
        for (name, value) in self.table.iter() {
            if skip.contains(&name) {
                continue;
            }
            let def = schema
                .field(name)
                .ok_or_else(|| self.error(format!("unknown field: {name}")))?;
            if !roles.contains(&def.role) || def.ty == Type::Data {
                return Err(self.error(format!("{name} can't be set here")));
            }
            let value = def.parse(value).map_err(|e| self.error(e))?;
            out.insert(name.to_owned(), value);
        }
        Ok(out)
    }

    /// Refuses fields that only make sense for a single file.
    fn no_file_fields<'n>(
        &self,
        schema: &Schema,
        names: impl IntoIterator<Item = &'n String>,
    ) -> Result<()> {
        for name in names {
            let def = schema.field(name);
            if def.is_some_and(|def| def.scope == Scope::File) {
                return Err(
                    self.error(format!("{name} must be set for each file"))
                );
            }
        }
        Ok(())
    }
}
