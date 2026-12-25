use std::collections::BTreeMap;
use std::fmt;
use std::path::PathBuf;
use std::sync::Arc;

use md5::{Digest, Md5};

/// One field's value.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Value {
    Text(String),
    Int(i64),
    Bool(bool),
    List(Vec<String>),
    Data(Data),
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
            Value::Data(_) => false,
        }
    }

    pub fn cleared() -> Self {
        Value::List(Vec::new())
    }
}

/// Content that is too long to show, such as an image. Two are the same if
/// their hashes are.
#[derive(Clone)]
pub struct Data {
    pub hash: ContentHash,
    /// Describes it for the review.
    pub label: String,
    /// The content this was converted from, if it was. They look the same.
    pub copy_of: Option<ContentHash>,
    /// The content, when it is needed to write it.
    pub bytes: Option<Arc<[u8]>>,
}

impl Data {
    pub fn new(bytes: Vec<u8>, label: String) -> Self {
        Data {
            hash: Self::hash(&bytes),
            label,
            copy_of: None,
            bytes: Some(bytes.into()),
        }
    }

    pub fn hash(bytes: &[u8]) -> ContentHash {
        ContentHash::digest("md5", &Md5::digest(bytes))
    }
}

impl PartialEq for Data {
    fn eq(&self, other: &Self) -> bool {
        self.hash == other.hash
    }
}

impl Eq for Data {}

impl fmt::Debug for Data {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{} ({})", self.hash, self.label)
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
    /// What the file holds outside the schema. Writing removes it, except for
    /// what the desired state has here too.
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
