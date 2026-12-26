use std::collections::BTreeMap;
use std::ops::RangeInclusive;
use std::path::{Path, PathBuf};
use std::time::Duration;

use super::files::Stat;
use super::{
    Cache, ContentHash, Data, Error, Fields, FileKey, Item, Result, Thumbnail,
    Value,
};

/// What core needs to know about one kind of media.
pub trait Kind: Sync {
    fn schema(&self) -> &'static Schema;

    /// The library.toml that `init` writes.
    fn default_config(&self) -> &'static str;

    /// What `convert` can be in the library.toml of a synced library. Empty if
    /// files can only be copied.
    fn sync_formats(&self) -> &'static [&'static str] {
        &[]
    }

    /// How to make the files of a synced library for a value that
    /// `sync_formats` lists.
    fn target(&self, _name: &str) -> Option<&'static dyn Target> {
        None
    }

    /// Whether a file looks like this kind's media, from its name.
    fn is_media(&self, name: &str) -> bool;

    /// Reads one file's fields. Core finds the files, since only the lockfile
    /// knows which ones are managed.
    fn read(&self, path: &Path) -> Result<FileData>;

    /// Calculates the content hash that `read` found too slow to return, and
    /// the length if the file doesn't say it.
    fn hash(&self, path: &Path) -> Result<Hashed>;

    /// Whether `write` works yet.
    fn can_write(&self) -> bool;

    /// Makes a file hold exactly these fields, and of what `read` returned in
    /// `extra` only what is in `keep`. `path` is a copy, which is thrown away
    /// on an error. Must fail if anything else would be lost.
    fn write(
        &self,
        path: &Path,
        fields: &Fields,
        keep: &[(String, Value)],
    ) -> Result<()>;

    /// How many bytes of a file are its content, which stays the same whatever
    /// is written about it. Tags and pictures aren't part of that. 0 if it isn't
    /// known.
    fn content_size(&self, _path: &Path) -> Result<u64> {
        Ok(0)
    }

    /// What `[sync]` can hold in the library.toml of a synced library.
    fn sync_settings(&self) -> &'static [SyncSetting] {
        &[]
    }

    /// Changes an item to what `[sync]` asks for in a synced library, and
    /// returns the files to put beside its own. `converts` says whether it has
    /// `convert`, which settings can have other defaults with. Only runs if
    /// that or any setting is set. The same source and settings must always
    /// give the same result.
    fn adapt(
        &self,
        _from: &Origin,
        _settings: &SyncSettings,
        _converts: bool,
        _item: &mut Item,
    ) -> Result<Vec<NewFile>> {
        Ok(Vec::new())
    }

    /// Like `read`, for a file in a synced library. Anything that isn't in the
    /// form that `write_synced` gives it must show up as a difference.
    fn read_synced(&self, path: &Path) -> Result<FileData> {
        self.read(path)
    }

    /// Like `write`, for a file in a synced library, where fields can have
    /// another form. Pictures that `fields` and `keep` only describe are in
    /// `from`, which is what the file was made from, or the file itself if it
    /// is a fresh copy of that.
    fn write_synced(
        &self,
        _from: &Path,
        path: &Path,
        fields: &Fields,
        keep: &[(String, Value)],
    ) -> Result<()> {
        self.write(path, fields, keep)
    }

    /// Applies the tidy-up rules to the metadata source's values.
    fn normalize(&self, item: Item, settings: &Settings) -> Result<Item>;

    /// Fills in the fields calculated from others. Runs after overrides, so
    /// that they count, but can't change an overridden field.
    fn derive(&self, item: Item) -> Item;

    /// Fills in what depends on the files themselves, such as a cover or a
    /// measurement. Runs last, on the item as it will be. Must not use the
    /// network.
    fn complete(
        &self,
        _folder: &Folder,
        _settings: &Settings,
        _item: &mut Item,
    ) -> Result<Additions> {
        Ok(Additions::default())
    }

    /// Whether `complete` could use what the metadata source offers for an
    /// item, given the names of the other files in its folder. The network is
    /// only used if so.
    fn wants_offers(
        &self,
        _others: &[String],
        _importing: bool,
        _settings: &Settings,
    ) -> bool {
        false
    }

    /// Checks a cover that the user chose for a new item, given its content.
    /// Only a kind that has covers accepts one.
    fn check_cover(&self, _bytes: Vec<u8>) -> Result<Data> {
        Err(Error::Other("this kind of library has no covers".into()))
    }

    /// Checks that these settings let the user choose an item's cover.
    fn allows_cover(&self, _settings: &Settings) -> Result<()> {
        Ok(())
    }

    /// Makes a small copy of an image to show, if it is one.
    fn thumbnail(&self, _bytes: &[u8]) -> Option<Thumbnail> {
        None
    }

    /// What an import does to a file with this name besides copying it. `None`
    /// if it stays as it is.
    fn conversion(&self, _name: &Path) -> Option<Conversion> {
        None
    }

    /// Converts a file that `conversion` is for to `to`, a new file. `from` is a
    /// copy with the extension of the input.
    fn convert(&self, _from: &Path, _to: &Path) -> Result<()> {
        Err(Error::Other("there is no way to convert it".into()))
    }

    /// Checks that a converted file has the content of the original, whose
    /// hash is `hash`. Must read the file to find out, rather than trust that
    /// `convert` worked. Fields don't have to be there, since they are
    /// written later.
    fn check_converted(
        &self,
        _from: &Path,
        _hash: &ContentHash,
        _to: &Path,
    ) -> Result<()> {
        Err(Error::Other("there is no way to check it".into()))
    }

    /// Where metadata comes from, if this kind can be imported yet.
    fn source(&self) -> Option<&'static dyn Source>;
}

/// Converts files for a synced library whose `convert` is set.
pub trait Target: Sync {
    /// The extension of what a file with this name is converted to. `None` if
    /// it is copied.
    fn extension(&self, name: &Path) -> Option<&'static str>;

    /// Checks that a file can be converted, without reading all of it. Returns
    /// about how many bytes the result will have.
    fn check_source(&self, path: &Path) -> Result<u64>;

    /// The name and version of the program that converts files. Fails if it
    /// can't be run.
    fn encoder(&self) -> Result<String>;

    /// Converts `from`, whose content has this hash, to `to`, a new file. Must
    /// read the result to find out whether it is whole, rather than trust the
    /// program. `write_synced` comes next, so it doesn't need any fields.
    fn convert(&self, from: &Path, hash: &ContentHash, to: &Path)
    -> Result<()>;
}

/// How an import changes a file.
pub struct Conversion {
    /// What to say in the review after "will be".
    pub what: &'static str,
    /// The extension of the result.
    pub extension: &'static str,
}

/// An item's folder as it is now.
pub struct Folder<'a> {
    pub dir: &'a Path,
    /// The item as read. Its files are in the same order as the desired ones.
    pub item: &'a Item,
    /// The item's files on disk, in the same order.
    pub files: &'a [OnDisk<'a>],
    /// The names of everything else in the folder.
    pub others: &'a [String],
    /// What the metadata source has for the item, which is nothing if it
    /// wasn't asked. `None` if getting it failed, so that asking again later
    /// could find something.
    pub offers: Option<&'a [Offer]>,
    /// The cover that the user chose, which wins over any other.
    pub cover: Option<&'a Offer>,
    /// Whether this is a folder to import. The item is made from a copy, so
    /// it doesn't need to have all of the folder's files.
    pub importing: bool,
    pub cache: &'a Cache,
}

/// An item in the library that a synced one is made from.
pub struct Origin<'a> {
    pub dir: &'a Path,
    /// The item's files, in the same order.
    pub files: &'a [PathBuf],
    /// The names of everything else in the folder.
    pub others: &'a [String],
    /// What `complete` would add to the folder.
    pub new: &'a [NewFile],
    /// The `[normalize]` settings in effect there.
    pub settings: &'a Settings,
    /// Whether new content is about to be written. Without this, its hash is
    /// enough, which can be cached.
    pub writing: bool,
    pub cache: &'a Cache,
}

/// One of an item's files as it was when read.
pub struct OnDisk<'a> {
    pub path: &'a Path,
    /// Stays the same as long as the content does, so what is worked out from
    /// that can be cached by it. `None` if there is no such hash.
    pub hash: Option<&'a ContentHash>,
    pub(super) stat: Stat,
}

impl OnDisk<'_> {
    /// Checks that the file is still the one that `hash` belongs to.
    pub fn check_unchanged(&self) -> Result<()> {
        match Stat::of(self.path)? == self.stat {
            true => Ok(()),
            false => Err(Error::Changed(self.path.to_owned())),
        }
    }
}

/// A file from outside the folder that an item can use, such as a cover from
/// the metadata source.
pub struct Offer {
    /// Where it is from, to show the user.
    pub from: String,
    pub data: Data,
}

/// What an item needs besides changes to its files.
#[derive(Default)]
pub struct Additions {
    /// Files to add to the folder. They never replace one that is there.
    pub files: Vec<NewFile>,
    /// Files that the folder has and the item won't. Only for an import, since
    /// nothing is deleted from an item. One in `files` can have the same name.
    pub left_out: Vec<NewFile>,
    /// What lost to one in `files`, best first.
    pub unused: Vec<Unused>,
    pub warnings: Vec<String>,
}

/// Content that an item could have had, but something else was chosen. The
/// review lists it beside the changes.
pub struct Unused {
    /// What it would have been, such as a cover.
    pub name: &'static str,
    /// Everywhere that has it.
    pub from: String,
    /// Without its content.
    pub data: Data,
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct NewFile {
    pub name: String,
    /// How many bytes it has, since `data` can come without them.
    pub size: u64,
    pub data: Data,
}

/// Finds an item's metadata, and matches files to it.
pub trait Source {
    /// Checks that these media and other files, relative to the folder being
    /// imported, are something this kind can import as one item.
    fn check_input(&self, media: &[PathBuf], others: &[PathBuf]) -> Result<()>;

    /// Reads all of a file's content, and returns what is wrong with it. It is
    /// an error if that can't be found out.
    fn verify(&self, path: &Path) -> Result<Option<String>>;

    /// Reads the ID of an entry from what a user gives, such as a URL.
    fn parse_id(&self, text: &str) -> Option<String>;

    /// The ID of the entry that the files' own fields name.
    fn identify(&self, files: &[InputFile]) -> Option<String>;

    /// What to type to search for something, for the prompt.
    fn search_help(&self) -> &'static str;

    /// Finds entries the files could be, best first. Without `text`, searches
    /// for what the files' own fields say.
    fn search(
        &self,
        files: &[InputFile],
        text: Option<&str>,
    ) -> Result<Vec<Candidate>>;

    fn fetch(&self, id: &str) -> Result<Entry>;

    /// Downloads the files that the source has for an entry and the kind can
    /// use, such as a cover. It is normal to have none.
    fn offers(&self, _id: &str) -> Result<Vec<Offer>> {
        Ok(Vec::new())
    }

    /// Finds the part of an entry that each file is, as an index. No part is
    /// given to two files.
    fn assign(&self, files: &[InputFile], parts: &[Part])
    -> Vec<Option<usize>>;

    /// Keys and field values for files without an entry, from their own
    /// fields and names.
    fn describe(&self, files: &[InputFile]) -> Result<Vec<(FileKey, Fields)>>;
}

/// A file to find metadata for.
#[derive(Clone)]
pub struct InputFile {
    /// Relative to the folder being imported.
    pub name: PathBuf,
    pub fields: Fields,
    pub length: Option<Duration>,
}

/// An entry that a search found.
pub struct Candidate {
    pub id: String,
    pub description: String,
}

/// What a metadata source says about one item, before normalizing.
pub struct Entry {
    pub id: String,
    pub description: String,
    pub fields: Fields,
    pub parts: Vec<Part>,
}

/// What an entry says about one file.
#[derive(Clone)]
pub struct Part {
    pub key: FileKey,
    /// The part's own ID in the metadata source.
    pub id: String,
    pub fields: Fields,
    pub length: Option<Duration>,
}

/// One file as read.
pub struct FileData {
    pub hash: FileHash,
    pub fields: Fields,
    pub extra: Vec<(String, Value)>,
    /// How long it plays, if it does and says so.
    pub length: Option<Duration>,
    /// What could be wrong with it, for the review of an import.
    pub warnings: Vec<String>,
}

/// What reading a whole file tells.
pub struct Hashed {
    pub hash: ContentHash,
    /// How long it plays, if it doesn't say so itself.
    pub length: Option<Duration>,
    /// Whether the end could be missing without anything showing it.
    pub maybe_cut: bool,
}

impl From<ContentHash> for Hashed {
    fn from(hash: ContentHash) -> Self {
        Hashed {
            hash,
            length: None,
            maybe_cut: false,
        }
    }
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

/// The `[sync]` settings that are set. One that is false is left out.
pub type SyncSettings = BTreeMap<&'static str, Value>;

pub struct SyncSetting {
    pub name: &'static str,
    pub ty: SyncType,
    /// What `init --from` offers, with a comment that says what it does.
    pub example: Value,
    pub help: &'static str,
    /// Whether a source that is a synced library has to have this set too, since
    /// it copies something that such a library lacks otherwise.
    pub needs_source: bool,
}

pub enum SyncType {
    Flag,
    /// A whole number in this range.
    Number(RangeInclusive<i64>),
}

impl SyncSetting {
    pub fn parse(&self, value: &toml_edit::Item) -> Result<Value, String> {
        let name = self.name;
        match &self.ty {
            SyncType::Flag => value
                .as_bool()
                .map(Value::Bool)
                .ok_or_else(|| format!("{name} must be true or false")),
            SyncType::Number(range) => value
                .as_integer()
                .filter(|n| range.contains(n))
                .map(Value::Int)
                .ok_or_else(|| {
                    let (min, max) = (range.start(), range.end());
                    format!("{name} must be a whole number from {min} to {max}")
                }),
        }
    }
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
    /// Only in files, so it can't be set or used in a name.
    Data,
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
    /// Calculated by `Kind::complete` from the files' content, and written to
    /// files. Comes too late to be used in names.
    Measured,
    /// Calculated, and only seen by templates.
    NameOnly,
}

impl FieldDef {
    /// Whether files hold this field, so that it can be compared.
    pub fn in_files(&self) -> bool {
        matches!(self.role, Role::Stored | Role::Derived | Role::Measured)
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
            Type::Data => (None, "left out"),
        };
        parsed.ok_or_else(|| format!("{} must be {wanted}", self.name))
    }
}

/// Whether `s` is `YYYY`, `YYYY-MM`, or `YYYY-MM-DD`.
pub fn is_date(s: &str) -> bool {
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
