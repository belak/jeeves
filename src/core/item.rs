use std::collections::BTreeMap;
use std::fmt;
use std::path::PathBuf;

/// One field's value.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Value {
    Text(String),
    Int(i64),
    Bool(bool),
    List(Vec<String>),
}

impl Value {
    /// Whether this is the same as having no value. A false flag counts,
    /// since files leave it out.
    pub fn is_empty(&self) -> bool {
        match self {
            Value::Text(s) => s.is_empty(),
            Value::Int(_) => false,
            Value::Bool(b) => !b,
            Value::List(l) => l.is_empty(),
        }
    }

    pub fn cleared() -> Self {
        Value::List(Vec::new())
    }
}

/// Field values by name.
pub type Fields = BTreeMap<String, Value>;

/// The label the lockfile and overrides use for a file.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct FileKey(pub String);

impl fmt::Display for FileKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

/// A hash with a prefix saying how it was made, as in `flac-md5:60303a...`.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ContentHash(String);

impl ContentHash {
    pub fn parse(s: &str) -> Option<Self> {
        let (method, digest) = s.split_once(':')?;
        let hex = |b: u8| matches!(b, b'0'..=b'9' | b'a'..=b'f');
        let ok =
            !method.is_empty() && !digest.is_empty() && digest.bytes().all(hex);
        ok.then(|| ContentHash(s.to_owned()))
    }

    pub fn digest(method: &str, digest: &[u8]) -> Self {
        let hex: String = digest.iter().map(|b| format!("{b:02x}")).collect();
        ContentHash(format!("{method}:{hex}"))
    }

    /// The digest, without the prefix.
    pub fn hex(&self) -> &str {
        self.0.split_once(':').map_or("", |(_, digest)| digest)
    }
}

impl fmt::Display for ContentHash {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str(&self.0)
    }
}

/// One folder with one metadata entry.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Item {
    /// The folder, relative to the library root.
    pub path: PathBuf,
    pub fields: Fields,
    pub files: Vec<File>,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct File {
    pub key: FileKey,
    pub name: String,
    /// Values for this file alone. They win over the item's, and an empty
    /// one hides the item's.
    pub fields: Fields,
    /// What the file holds outside the schema that writing would remove.
    pub extra: Vec<(String, Value)>,
}

impl Item {
    /// The value that applies to a file: its own, or else the item's.
    pub fn value<'a>(
        &'a self,
        file: &'a File,
        name: &str,
    ) -> Option<&'a Value> {
        file.fields
            .get(name)
            .or_else(|| self.fields.get(name))
            .filter(|v| !v.is_empty())
    }
}
