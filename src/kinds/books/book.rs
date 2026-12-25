use crate::core::{Fields, Value};
use crate::kinds::{put, take_list, take_text};

#[derive(Debug, Default, PartialEq, Eq)]
pub struct Book {
    pub title: Option<String>,
    pub authors: Option<Vec<String>>,
    pub series: Option<String>,
    pub series_index: Option<String>,
    pub date: Option<String>,
    pub publisher: Option<String>,
    pub language: Option<String>,
    pub description: Option<String>,
}

impl From<Fields> for Book {
    fn from(mut fields: Fields) -> Self {
        let mut text = |name| take_text(&mut fields, name);
        Book {
            title: text("title"),
            series: text("series"),
            series_index: text("series_index"),
            date: text("date"),
            publisher: text("publisher"),
            language: text("language"),
            description: text("description"),
            authors: take_list(&mut fields, "author"),
        }
    }
}

impl From<Book> for Fields {
    fn from(book: Book) -> Self {
        let mut fields = Fields::new();
        for (name, value) in [
            ("title", book.title),
            ("series", book.series),
            ("series_index", book.series_index),
            ("date", book.date),
            ("publisher", book.publisher),
            ("language", book.language),
            ("description", book.description),
        ] {
            put(&mut fields, name, value.map(Value::Text));
        }
        put(&mut fields, "author", book.authors.map(Value::List));
        fields
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::{Kind, Type};
    use crate::kinds::books::Books;

    /// Covers every stored field, so one left out of `Book` fails here.
    #[test]
    fn book_round_trips_through_fields() {
        let mut fields = Fields::new();
        for def in Books.schema().fields.iter().filter(|f| f.in_files()) {
            let value = match def.ty {
                Type::List => Value::List(vec!["A".into(), "B".into()]),
                _ => Value::Text(def.name.into()),
            };
            fields.insert(def.name.into(), value);
        }
        assert_eq!(Fields::from(Book::from(fields.clone())), fields);
    }
}
