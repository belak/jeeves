//! Reads the TOML files in `.jeeves` folders.

use std::collections::{BTreeMap, HashSet};
use std::fs;
use std::path::{Path, PathBuf};

use toml_edit::{
    Array, Datetime, Document, DocumentMut, Table, TableLike, value,
};

use super::files::{exists, write_small};
use super::names::Names;
use super::{
    ContentHash, Error, Fields, File, FileKey, Item, Kind, Result, Role,
    Schema, Scope, Type, Value,
};

pub const DIR: &str = ".jeeves";
const VERSION: i64 = 1;

/// The fields templates see.
const NAME_ROLES: &[Role] = &[Role::Stored, Role::Derived, Role::NameOnly];

/// Finds a kind by the name library.toml gives it.
pub type FindKind = fn(&str) -> Option<&'static dyn Kind>;

pub struct Library {
    pub root: PathBuf,
    pub kind: &'static dyn Kind,
    pub normalize: BTreeMap<String, String>,
    pub names: Names,
}

impl Library {
    /// Finds the library holding `start`, looking upward from it.
    pub fn find(start: &Path, find_kind: FindKind) -> Result<Self> {
        let start = fs::canonicalize(start).map_err(|e| Error::io(start, e))?;
        let root = start
            .ancestors()
            .find(|dir| dir.join(DIR).join("library.toml").is_file())
            .ok_or_else(|| Error::invalid(&start, "not inside a library"))?;
        Self::load(root, find_kind)
    }

    fn load(root: &Path, find_kind: FindKind) -> Result<Self> {
        let path = root.join(DIR).join("library.toml");
        let doc = parse(&path)?;
        let top = Section::top(&path, &doc)?;
        top.only(&["version", "kind", "normalize", "names"])?;

        let name = top.string("kind")?;
        let kind = find_kind(&name)
            .ok_or_else(|| top.error(format!("unknown kind: {name}")))?;
        let schema = kind.schema();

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
            normalize: settings(&top, schema)?,
            names,
        })
    }

    /// Finds the item holding `start`, or else the items below it. Paths
    /// are relative to the root.
    pub fn items(&self, start: &Path) -> Result<Vec<PathBuf>> {
        let start = fs::canonicalize(start).map_err(|e| Error::io(start, e))?;
        let relative = start.strip_prefix(&self.root).map_err(|_| {
            let root = self.root.display();
            Error::invalid(&start, format!("not in the library {root}"))
        })?;
        for dir in relative.ancestors() {
            if self.is_item(dir)? {
                return Ok(vec![dir.to_owned()]);
            }
        }
        let mut items = Vec::new();
        self.walk(relative, None, &mut items)?;
        Ok(items)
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
        Ok(!dir.as_os_str().is_empty()
            && exists(&lock_path(&self.root.join(dir)))?)
    }

    /// Adds the items in `dir` in order of name, leaving out hidden folders.
    /// `inside` is the item `dir` is part of.
    fn walk(
        &self,
        dir: &Path,
        inside: Option<&Path>,
        items: &mut Vec<PathBuf>,
    ) -> Result<()> {
        let is_item = self.is_item(dir)?;
        if let Some(outer) = inside.filter(|_| is_item) {
            let outer = outer.display();
            return Err(Error::invalid(
                dir,
                format!("is an item inside another one, {outer}"),
            ));
        }
        if is_item {
            items.push(dir.to_owned());
        }

        let path = self.root.join(dir);
        let below = || {
            let mut names = Vec::new();
            for entry in fs::read_dir(&path)? {
                let entry = entry?;
                let name = entry.file_name();
                let hidden = name.as_encoded_bytes().starts_with(b".");
                if !hidden && entry.file_type()?.is_dir() {
                    names.push(name);
                }
            }
            names.sort();
            Ok(names)
        };
        for name in below().map_err(|e| Error::io(&path, e))? {
            let inside = if is_item { Some(dir) } else { inside };
            self.walk(&dir.join(name), inside, items)?;
        }
        Ok(())
    }
}

/// Makes `dir` the root of a new library.
pub fn init(dir: &Path, kind: &str, find_kind: FindKind) -> Result<PathBuf> {
    let kind = find_kind(kind)
        .ok_or_else(|| Error::Other(format!("unknown kind: {kind}")))?;
    let dir = fs::canonicalize(dir).map_err(|e| Error::io(dir, e))?;
    for above in dir.ancestors() {
        if exists(&above.join(DIR).join("library.toml"))? {
            let root = above.display();
            return Err(Error::invalid(
                &dir,
                format!("already in the library {root}"),
            ));
        }
    }
    let folder = dir.join(DIR);
    let path = folder.join("library.toml");
    fs::create_dir_all(&folder).map_err(|e| Error::io(&folder, e))?;
    fs::write(&path, kind.default_config()).map_err(|e| Error::io(&path, e))?;
    Ok(path)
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
#[derive(Default)]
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
fn put_fields(table: &mut Table, schema: &Schema, fields: &Fields) {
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

/// A TOML table, with where it is for errors.
struct Section<'a> {
    path: &'a Path,
    /// The table's heading, empty for the top level.
    name: String,
    table: &'a dyn TableLike,
}

impl<'a> Section<'a> {
    /// The top level of a file, once its version is known to be supported.
    fn top(path: &'a Path, doc: &'a Document<String>) -> Result<Self> {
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

    fn error(&self, problem: impl std::fmt::Display) -> Error {
        if self.name.is_empty() {
            Error::invalid(self.path, problem)
        } else {
            Error::invalid(self.path, format!("[{}] {problem}", self.name))
        }
    }

    fn only(&self, known: &[&str]) -> Result<()> {
        match self.table.iter().find(|(k, _)| !known.contains(k)) {
            Some((key, _)) => Err(self.error(format!("unknown key: {key}"))),
            None => Ok(()),
        }
    }

    fn string(&self, key: &str) -> Result<String> {
        self.table
            .get(key)
            .and_then(|v| v.as_str())
            .map(str::to_owned)
            .ok_or_else(|| self.error(format!("{key} must be a string")))
    }

    fn table(&self, key: &str) -> Result<Option<Section<'a>>> {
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

    /// The `[file."KEY"]` tables, in the order written.
    fn files(&self) -> Result<Vec<(FileKey, Section<'a>)>> {
        let Some(files) = self.table("file")? else {
            return Ok(Vec::new());
        };
        let mut out = Vec::new();
        for (key, _) in files.table.iter() {
            if let Some(mut section) = files.table(key)? {
                section.name = format!("file.\"{key}\"");
                out.push((FileKey(key.to_owned()), section));
            }
        }
        Ok(out)
    }

    fn lock_fields(&self, schema: &Schema, skip: &[&str]) -> Result<Fields> {
        let mut fields =
            self.fields(schema, skip, &[Role::Stored, Role::Source])?;
        fields.retain(|_, value: &mut Value| !value.is_empty());
        Ok(fields)
    }

    /// Reads the table's keys as fields, leaving out those in `skip`.
    fn fields(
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
