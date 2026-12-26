//! What a synced library knows about each of its items.

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Component, Path, PathBuf};

use toml_edit::{Array, DocumentMut, InlineTable, Table, value};

use super::config::{
    DIR, NAME_ROLES, NameOverrides, Section, VERSION, is_file_name, parse,
    put_fields, toml_value,
};
use super::files::{Stat, exists};
use super::names::fold;
use super::{
    ContentHash, Data, Error, Fields, File, Item, Result, Role, Schema, Type,
    Value,
};

/// How a file was made that is a copy of its source.
pub const COPY: &str = "copy";

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Manifest {
    /// The item's folder in the library it is from.
    pub source: String,
    /// The final values, with the path and names that the item has here.
    pub item: Item,
    pub names: NameOverrides,
    /// How each of the item's files was made, in the same order.
    pub files: Vec<Made>,
    /// The other files in its folder that are from Jeeves, in order of name.
    pub added: Vec<Added>,
}

/// A file beside the item's own, such as a cover.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Added {
    pub name: String,
    pub hash: ContentHash,
    /// What it was when finished, as for the item's files.
    pub size: u64,
    pub modified: (i64, i64),
}

impl Added {
    pub fn matches(&self, stat: &Stat) -> bool {
        (self.size, self.modified) == (stat.size, stat.modified)
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Made {
    /// The content it was made from.
    pub source: ContentHash,
    /// Its own content.
    pub hash: ContentHash,
    /// `COPY`, or what it was converted to.
    pub made: String,
    /// The program that converted it, with its version. Only for information.
    pub encoder: Option<String>,
    /// What it was when finished, to notice an edit without reading it.
    pub size: u64,
    pub modified: (i64, i64),
}

impl Made {
    /// Whether a file is as it was when finished, as far as this can tell.
    pub fn matches(&self, stat: &Stat) -> bool {
        (self.size, self.modified) == (stat.size, stat.modified)
    }
}

/// Where the manifests of a synced library are.
pub fn folder(root: &Path) -> PathBuf {
    root.join(DIR).join("manifest")
}

pub fn path(root: &Path, id: u64) -> PathBuf {
    folder(root).join(format!("{id}.toml"))
}

/// The numbers of the manifests in a synced library, in order.
pub fn list(root: &Path) -> Result<Vec<u64>> {
    let dir = folder(root);
    if !exists(&dir)? {
        return Ok(Vec::new());
    }
    let mut ids = Vec::new();
    for entry in fs::read_dir(&dir).map_err(|e| Error::io(&dir, e))? {
        let name = entry.map_err(|e| Error::io(&dir, e))?.file_name();
        // Anything else isn't ours, such as the "._1.toml" that macOS adds.
        let id = name.to_str().and_then(|name| name.strip_suffix(".toml"));
        ids.extend(id.and_then(|id| id.parse::<u64>().ok()));
    }
    ids.sort();
    Ok(ids)
}

impl Manifest {
    pub fn load(path: &Path, schema: &Schema) -> Result<Self> {
        let doc = parse(path)?;
        let top = Section::top(path, &doc)?;
        top.only(&[
            "version", "source", "path", "item", "names", "file", "added",
        ])?;
        let folder = PathBuf::from(top.string("path")?);
        let mut parts = folder.components();
        if folder.as_os_str().is_empty()
            || !parts.all(|part| matches!(part, Component::Normal(_)))
        {
            return Err(top.error("path must be a folder in the library"));
        }

        let mut names = NameOverrides {
            item: names_in(&top, schema)?,
            files: BTreeMap::new(),
        };
        let (mut files, mut made) = (Vec::new(), Vec::new());
        for (key, section) in top.files()? {
            section.only(&[
                "name", "source", "hash", "made", "encoder", "size",
                "modified", "extra", "fields", "names",
            ])?;
            let name = section.string("name")?;
            if !is_file_name(&name) {
                return Err(section.error("name must be a plain file name"));
            }
            let (size, modified) = finished(&section)?;
            made.push(Made {
                source: hash_in(&section, "source")?,
                hash: hash_in(&section, "hash")?,
                made: section.string("made")?,
                encoder: match section.table.contains_key("encoder") {
                    true => Some(section.string("encoder")?),
                    false => None,
                },
                size,
                modified,
            });
            let extra = match section.table.get("extra") {
                Some(v) => v
                    .as_array()
                    .and_then(|v| v.iter().map(parse_extra).collect())
                    .ok_or_else(|| section.error("extra isn't valid"))?,
                None => Vec::new(),
            };
            if section.table.contains_key("names") {
                let own = names_in(&section, schema)?;
                names.files.insert(key.clone(), own);
            }
            files.push(File {
                key,
                name,
                fields: fields_in(&section, "fields", schema)?,
                extra,
            });
        }
        if files.is_empty() {
            return Err(top.error("no files are listed"));
        }
        let mut taken: BTreeSet<_> =
            files.iter().map(|file| fold(&file.name)).collect();
        let mut added = Vec::new();
        for (name, section) in top.tables("added")? {
            section.only(&["hash", "size", "modified"])?;
            if !is_file_name(&name) {
                return Err(section.error("must be a plain file name"));
            }
            if !taken.insert(fold(&name)) {
                return Err(section.error("is the name of another file"));
            }
            let (size, modified) = finished(&section)?;
            added.push(Added {
                name,
                hash: hash_in(&section, "hash")?,
                size,
                modified,
            });
        }
        Ok(Manifest {
            source: top.string("source")?,
            item: Item {
                path: folder,
                fields: fields_in(&top, "item", schema)?,
                files,
            },
            names,
            files: made,
            added,
        })
    }

    pub fn to_text(&self, schema: &Schema) -> String {
        let mut doc = DocumentMut::new();
        doc["version"] = value(VERSION);
        doc["source"] = value(&self.source);
        doc["path"] = value(self.item.path.to_string_lossy().as_ref());
        put(doc.as_table_mut(), "item", schema, &self.item.fields);
        put(doc.as_table_mut(), "names", schema, &self.names.item);
        let mut files = Table::new();
        files.set_implicit(true);
        for (file, made) in self.item.files.iter().zip(&self.files) {
            let mut table = Table::new();
            table["name"] = value(&file.name);
            table["source"] = value(made.source.to_string());
            table["hash"] = value(made.hash.to_string());
            table["made"] = value(&made.made);
            if let Some(encoder) = &made.encoder {
                table["encoder"] = value(encoder);
            }
            put_finished(&mut table, made.size, made.modified);
            if !file.extra.is_empty() {
                let extra = file.extra.iter().map(|(name, v)| {
                    let mut entry = InlineTable::new();
                    entry.insert("name", name.into());
                    entry.insert("value", to_toml(v));
                    entry
                });
                table["extra"] = value(extra.collect::<Array>());
            }
            put(&mut table, "fields", schema, &file.fields);
            if let Some(names) = self.names.files.get(&file.key) {
                put(&mut table, "names", schema, names);
            }
            files.insert(&file.key.0, toml_edit::Item::Table(table));
        }
        doc["file"] = toml_edit::Item::Table(files);
        if !self.added.is_empty() {
            let mut others = Table::new();
            others.set_implicit(true);
            for added in &self.added {
                let mut table = Table::new();
                table["hash"] = value(added.hash.to_string());
                put_finished(&mut table, added.size, added.modified);
                others.insert(&added.name, toml_edit::Item::Table(table));
            }
            doc["added"] = toml_edit::Item::Table(others);
        }
        doc.to_string()
    }
}

fn hash_in(section: &Section, key: &str) -> Result<ContentHash> {
    ContentHash::parse(&section.string(key)?)
        .ok_or_else(|| section.error(format!("{key} isn't valid")))
}

/// The size and time that a file had when finished.
fn finished(section: &Section) -> Result<(u64, (i64, i64))> {
    let size = section.table.get("size").and_then(|v| v.as_integer());
    let size = size
        .and_then(|size| size.try_into().ok())
        .ok_or_else(|| section.error("size isn't valid"))?;
    let modified = section.table.get("modified").and_then(|v| {
        let v = v.as_array()?;
        Some((v.get(0)?.as_integer()?, v.get(1)?.as_integer()?))
    });
    let modified =
        modified.ok_or_else(|| section.error("modified isn't valid"))?;
    Ok((size, modified))
}

fn put_finished(table: &mut Table, size: u64, modified: (i64, i64)) {
    table["size"] = value(size as i64);
    let (seconds, nanos) = modified;
    table["modified"] = value(Array::from_iter([seconds, nanos]));
}

/// Adds a table of fields, unless there are none.
fn put(parent: &mut Table, name: &str, schema: &Schema, fields: &Fields) {
    if fields.is_empty() {
        return;
    }
    let mut table = Table::new();
    put_fields(&mut table, schema, fields);
    // Unlike in a lockfile, what content is matters, and not only its label.
    for (name, v) in fields {
        if matches!(v, Value::Data(_)) {
            table[name] = value(to_toml(v));
        }
    }
    parent.insert(name, toml_edit::Item::Table(table));
}

/// Reads a table of final values.
fn fields_in(parent: &Section, name: &str, schema: &Schema) -> Result<Fields> {
    let Some(section) = parent.table(name)? else {
        return Ok(Fields::new());
    };
    let content = |name: &&str| {
        schema.field(name).is_some_and(|def| def.ty == Type::Data)
    };
    let names: Vec<_> = section.table.iter().map(|(name, _)| name).collect();
    let names: Vec<_> = names.into_iter().filter(content).collect();
    let roles = [Role::Stored, Role::Derived, Role::Measured, Role::NameOnly];
    let mut out = section.fields(schema, &names, &roles)?;
    for name in names {
        let v = section.table.get(name).and_then(|item| item.as_value());
        let v = v
            .and_then(parse_value)
            .filter(|v| matches!(v, Value::Data(_)) || v.is_empty())
            .ok_or_else(|| section.error(format!("{name} isn't valid")))?;
        out.insert(name.to_owned(), v);
    }
    Ok(out)
}

fn names_in(parent: &Section, schema: &Schema) -> Result<Fields> {
    match parent.table("names")? {
        Some(section) => section.fields(schema, &[], NAME_ROLES),
        None => Ok(Fields::new()),
    }
}

fn to_toml(v: &Value) -> toml_edit::Value {
    let Value::Data(data) = v else {
        return toml_value(v);
    };
    let mut table = InlineTable::new();
    table.insert("hash", data.hash.to_string().into());
    table.insert("label", data.label.as_str().into());
    table.into()
}

/// Reads a value whose type only the file says.
fn parse_value(v: &toml_edit::Value) -> Option<Value> {
    if let Some(table) = v.as_inline_table() {
        return Some(Value::Data(Data {
            hash: ContentHash::parse(table.get("hash")?.as_str()?)?,
            label: table.get("label")?.as_str()?.to_owned(),
            copy_of: None,
            bytes: None,
        }));
    }
    let list = |array: &Array| {
        let all = array.iter().map(|v| v.as_str().map(str::to_owned));
        all.collect::<Option<_>>().map(Value::List)
    };
    v.as_str()
        .map(|s| Value::Text(s.to_owned()))
        .or_else(|| v.as_integer().map(Value::Int))
        .or_else(|| v.as_bool().map(Value::Bool))
        .or_else(|| list(v.as_array()?))
}

fn parse_extra(entry: &toml_edit::Value) -> Option<(String, Value)> {
    let entry = entry.as_inline_table()?;
    let name = entry.get("name")?.as_str()?.to_owned();
    Some((name, parse_value(entry.get("value")?)?))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::{FieldDef, FileKey, Scope};

    const fn field(name: &'static str, ty: Type, role: Role) -> FieldDef {
        FieldDef {
            name,
            ty,
            scope: Scope::Shared,
            role,
            required: false,
            detail: false,
        }
    }

    static SCHEMA: Schema = Schema {
        fields: &[
            field("text", Type::Text, Role::Stored),
            field("list", Type::List, Role::Stored),
            field("flag", Type::Bool, Role::Stored),
            field("name", Type::Int, Role::NameOnly),
            field("image", Type::Data, Role::Measured),
        ],
        settings: &[],
    };

    #[test]
    fn what_is_written_reads_back() {
        let image = Value::Data(Data::new(b"image".into(), "5 B".into()));
        let text = |s: &str| Value::Text(s.into());
        let hash = |s: &[u8]| ContentHash::digest("test", s);
        let fields = |all: Vec<(&str, Value)>| -> Fields {
            all.into_iter().map(|(n, v)| (n.to_owned(), v)).collect()
        };
        let file = |key: &str, own, extra| File {
            key: FileKey(key.into()),
            name: format!("{key} \"x\".flac"),
            fields: own,
            extra,
        };
        let made = |n| Made {
            source: hash(&[n]),
            hash: hash(&[n, n]),
            made: COPY.into(),
            encoder: (n == 2).then(|| "LAME \"4.0\"".into()),
            size: 12,
            modified: (-3, 456),
        };
        let extra = vec![
            ("Back Cover".to_owned(), image.clone()),
            ("odd = [name]".to_owned(), Value::List(vec!["a".into()])),
        ];
        let manifest = Manifest {
            source: "from/\"here\"".into(),
            item: Item {
                path: "to/there".into(),
                fields: fields(vec![
                    ("text", text("line\nother\u{1}")),
                    ("name", Value::Int(1959)),
                    ("image", image.clone()),
                ]),
                files: vec![
                    file("2-01", fields(vec![]), extra),
                    file(
                        "1-01",
                        fields(vec![
                            ("text", Value::cleared()),
                            ("image", Value::cleared()),
                            ("flag", Value::Bool(true)),
                        ]),
                        vec![],
                    ),
                ],
            },
            names: NameOverrides {
                item: fields(vec![("text", text("short"))]),
                files: [(
                    FileKey("1-01".into()),
                    fields(vec![("name", Value::cleared())]),
                )]
                .into(),
            },
            files: vec![made(1), made(2)],
            added: vec![Added {
                name: "a \"b\".jpg".into(),
                hash: hash(&[3]),
                size: 34,
                modified: (5, 6),
            }],
        };
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("1.toml");
        let written = manifest.to_text(&SCHEMA);
        fs::write(&path, &written).unwrap();
        assert_eq!(Manifest::load(&path, &SCHEMA).unwrap(), manifest);

        for (from, to) in [
            ("version = 1", "version = 2"),
            ("path = \"to", "path = \"../to"),
            ("size = 12", "size = -1"),
            ("size = 34", "size = -1"),
            ("'a \"b\".jpg'", "\"../b.jpg\""),
            ("made = ", "other = "),
        ] {
            let text = written.replace(from, to);
            assert_ne!(text, written);
            fs::write(&path, text).unwrap();
            assert!(Manifest::load(&path, &SCHEMA).is_err(), "{to}");
        }

        // Names that a filesystem can take for the same one.
        let (own, other) = ("name = '1-01 \"x\".flac'", "'a \"b\".jpg'");
        assert!(written.contains(own) && written.contains(other));
        let (_, added) = written.split_once(other).unwrap();
        let added = added.strip_prefix(']').unwrap();
        for (file, names, fine) in [
            ("\u{e9}.flac", &["e.flac", "\u{e9}.jpg"][..], true),
            ("\u{e9}.flac", &["\u{e9}.flac"], false),
            ("\u{e9}.flac", &["\u{c9}.FLAC"], false),
            ("\u{e9}.flac", &["e\u{301}.flac"], false),
            ("x.flac", &["\u{e9}.jpg", "\u{c9}.jpg"], false),
            ("x.flac", &["\u{e9}.jpg", "e\u{301}.jpg"], false),
        ] {
            let mut text = written.replace(own, &format!("name = \"{file}\""));
            for name in names {
                text += &format!("\n[added.\"{name}\"]{added}");
            }
            fs::write(&path, text).unwrap();
            match Manifest::load(&path, &SCHEMA) {
                Ok(_) => assert!(fine, "{file:?} {names:?}"),
                Err(e) => {
                    let e = e.to_string();
                    assert!(!fine, "{names:?}: {e}");
                    assert!(e.contains("is the name of another file"), "{e}");
                }
            }
        }
    }
}
