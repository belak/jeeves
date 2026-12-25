//! Books as EPUB files.

mod book;
mod epub;

use std::path::Path;

use crate::core::{
    FieldDef, FileData, Item, Kind, Result, Role, Schema, Scope, Settings, Type,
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

    fn read(&self, path: &Path) -> Result<FileData> {
        let book = epub::read(path)?;
        Ok(FileData {
            hash: None,
            fields: book.into(),
            extra: Vec::new(),
        })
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
}
