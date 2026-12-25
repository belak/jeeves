//! Books as EPUB files.

mod book;
mod epub;

use std::path::Path;

use crate::core::{
    Error, FieldDef, Fields, FileData, FileHash, Hashed, Item, Kind, Result,
    Role, Schema, Scope, Settings, Source, Type, Value,
};
use book::Book;

pub struct Books;

const fn field(name: &'static str, ty: Type) -> FieldDef {
    FieldDef {
        name,
        ty,
        scope: Scope::Item,
        role: Role::Stored,
        required: false,
        detail: false,
    }
}

static SCHEMA: Schema = Schema {
    fields: &[
        FieldDef {
            required: true,
            ..field("title", Type::Text)
        },
        field("author", Type::List),
        field("series", Type::Text),
        field("series_index", Type::Text),
        field("date", Type::Date),
        FieldDef {
            role: Role::NameOnly,
            ..field("year", Type::Int)
        },
        field("publisher", Type::Text),
        field("language", Type::Text),
        field("description", Type::Text),
    ],
    settings: &[],
};

impl Kind for Books {
    fn schema(&self) -> &'static Schema {
        &SCHEMA
    }

    fn default_config(&self) -> &'static str {
        include_str!("library.toml")
    }

    fn is_media(&self, name: &str) -> bool {
        let ext = Path::new(name).extension().unwrap_or_default();
        ext.eq_ignore_ascii_case("epub")
    }

    fn read(&self, path: &Path) -> Result<FileData> {
        let book = epub::read(path)?;
        Ok(FileData {
            hash: FileHash::Unstable,
            fields: book.into(),
            extra: Vec::new(),
            length: None,
            warnings: Vec::new(),
        })
    }

    fn hash(&self, path: &Path) -> Result<Hashed> {
        Err(Error::invalid(path, "books can't be hashed yet"))
    }

    fn can_write(&self) -> bool {
        false
    }

    fn write(
        &self,
        path: &Path,
        _: &Fields,
        _: &[(String, Value)],
    ) -> Result<()> {
        Err(Error::invalid(path, "books can't be written yet"))
    }

    /// Books have no tidy-up rules yet.
    fn normalize(&self, mut item: Item, _: &Settings) -> Result<Item> {
        item.fields = Book::from(item.fields).into();
        Ok(item)
    }

    fn derive(&self, mut item: Item) -> Item {
        if let Some(year) = item.fields.get("date").and_then(super::year) {
            item.fields.insert("year".into(), year);
        }
        item
    }

    fn source(&self) -> Option<&'static dyn Source> {
        None
    }
}
