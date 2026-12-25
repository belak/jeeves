use std::collections::BTreeMap;
use std::path::Path;

use super::{ContentHash, Error, Fields, Item, Result, Value};

/// What core needs to know about one kind of media.
pub trait Kind {
    fn schema(&self) -> &'static Schema;

    /// The library.toml that `init` writes.
    fn default_config(&self) -> &'static str;

    /// Whether a file looks like this kind's media, from its name.
    fn is_media(&self, name: &str) -> bool;

    /// Reads one file's fields. Core finds the files, since only the lockfile
    /// knows which ones are managed.
    fn read(&self, path: &Path) -> Result<FileData>;

    /// Calculates the content hash that `read` found too slow to return.
    fn hash(&self, path: &Path) -> Result<ContentHash>;

    /// Whether `write` works yet.
    fn can_write(&self) -> bool;

    /// Makes a file hold exactly these fields. `path` is a copy, which is
    /// thrown away on an error. Must fail if anything else would be lost
    /// without `read` having returned it in `extra`.
    fn write(&self, path: &Path, fields: &Fields) -> Result<()>;

    /// Applies the tidy-up rules to the metadata source's values.
    fn normalize(&self, item: Item, settings: &Settings) -> Result<Item>;

    /// Fills in the fields calculated from others. Runs after overrides, so
    /// that they count.
    fn derive(&self, item: Item) -> Item;
}

/// One file as read.
pub struct FileData {
    pub hash: FileHash,
    pub fields: Fields,
    pub extra: Vec<(String, Value)>,
}

/// What is known of a file's content hash after reading its fields.
pub enum FileHash {
    Quick(ContentHash),
    /// `Kind::hash` has to read the whole file for it.
    Slow,
    /// It changes with the fields, so it says nothing about swapped files.
    Unstable,
}

/// The `[normalize]` settings in effect for an item. Holds every setting the
/// kind has.
pub type Settings = BTreeMap<&'static str, String>;

pub struct Schema {
    /// In display order.
    pub fields: &'static [FieldDef],
    pub settings: &'static [Setting],
}

pub struct Setting {
    pub name: &'static str,
    /// The first one is the default.
    pub choices: &'static [&'static str],
}

pub struct FieldDef {
    pub name: &'static str,
    pub ty: Type,
    pub scope: Scope,
    pub role: Role,
    pub required: bool,
    /// Bookkeeping, such as IDs, that the review only counts.
    pub detail: bool,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Type {
    Text,
    /// `YYYY`, `YYYY-MM`, or `YYYY-MM-DD`.
    Date,
    Int,
    Bool,
    List,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Scope {
    /// Describes the item. Only these can name its folders.
    Item,
    /// Usually differs by file, but can be set for a whole item.
    Shared,
    /// Always belongs to one file.
    File,
}

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Role {
    /// Stored in the lockfile and in files, and can be overridden.
    Stored,
    /// Only in the lockfile, for `normalize` to use.
    Source,
    /// Calculated, and written to files.
    Derived,
    /// Calculated, and only seen by templates.
    NameOnly,
}

impl FieldDef {
    /// Whether files hold this field, so that it can be compared.
    pub fn in_files(&self) -> bool {
        matches!(self.role, Role::Stored | Role::Derived)
    }

    /// Converts a TOML value. An empty one is returned as empty, whatever
    /// the field's type.
    pub fn parse(&self, value: &toml_edit::Item) -> Result<Value, String> {
        if value.as_str() == Some("")
            || value.as_array().is_some_and(|a| a.is_empty())
        {
            return Ok(Value::cleared());
        }

        let text = || value.as_str().map(str::to_owned);
        let (parsed, wanted) = match self.ty {
            Type::Text => (text().map(Value::Text), "a string"),
            Type::Date => (
                text().filter(|s| is_date(s)).map(Value::Text),
                "a quoted date such as \"1959\" or \"1959-08-17\"",
            ),
            Type::Int => (
                value.as_integer().filter(|n| *n >= 0).map(Value::Int),
                "a whole number, 0 or more",
            ),
            Type::Bool => (value.as_bool().map(Value::Bool), "true or false"),
            Type::List => (
                value.as_array().and_then(|array| {
                    let strings = array.iter().map(|v| v.as_str());
                    strings
                        .map(|s| s.map(str::to_owned))
                        .collect::<Option<_>>()
                        .map(Value::List)
                }),
                "a list of strings",
            ),
        };
        parsed.ok_or_else(|| format!("{} must be {wanted}", self.name))
    }
}

/// Whether `s` is `YYYY`, `YYYY-MM`, or `YYYY-MM-DD`.
fn is_date(s: &str) -> bool {
    let parts: Vec<&str> = s.split('-').collect();
    let digits =
        |s: &str, len| s.len() == len && s.bytes().all(|b| b.is_ascii_digit());
    parts.len() <= 3
        && digits(parts[0], 4)
        && parts[1..].iter().all(|p| digits(p, 2))
}

impl Schema {
    pub fn field(&self, name: &str) -> Option<&'static FieldDef> {
        self.fields.iter().find(|f| f.name == name)
    }

    /// The settings in effect, from layers of which later ones win.
    pub fn settings(&self, layers: &[&BTreeMap<String, String>]) -> Settings {
        self.settings
            .iter()
            .map(|s| {
                let set = layers.iter().rev().find_map(|l| l.get(s.name));
                let value = set.map_or(s.choices[0], String::as_str);
                (s.name, value.to_owned())
            })
            .collect()
    }

    pub fn check_setting(&self, name: &str, value: &str) -> Result<()> {
        let Some(s) = self.settings.iter().find(|s| s.name == name) else {
            return Err(Error::Other(format!("unknown setting: {name}")));
        };
        if !s.choices.contains(&value) {
            let choices = s.choices.join(", ");
            return Err(Error::Other(format!(
                "{name} must be one of: {choices}"
            )));
        }
        Ok(())
    }
}
