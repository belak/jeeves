mod books;
mod music;
mod picture;

use crate::core::{Fields, Kind, Value};

/// Finds a kind by the name library.toml gives it.
pub fn find(name: &str) -> Option<&'static dyn Kind> {
    match name {
        "books" => Some(&books::Books),
        "music" => Some(&music::Music),
        _ => None,
    }
}

/// Takes a text field out of `fields`. Anything else is left there.
fn take_text(fields: &mut Fields, name: &str) -> Option<String> {
    match fields.remove(name)? {
        Value::Text(s) => Some(s),
        other => {
            fields.insert(name.to_owned(), other);
            None
        }
    }
}

/// Takes a list field out of `fields`. Anything else is left there.
fn take_list(fields: &mut Fields, name: &str) -> Option<Vec<String>> {
    match fields.remove(name)? {
        Value::List(l) => Some(l),
        other => {
            fields.insert(name.to_owned(), other);
            None
        }
    }
}

fn put(fields: &mut Fields, name: &str, value: Option<Value>) {
    if let Some(value) = value {
        fields.insert(name.to_owned(), value);
    }
}

/// The year a date starts with.
fn year(date: &Value) -> Option<Value> {
    let Value::Text(date) = date else {
        return None;
    };
    date.get(..4)?.parse().ok().map(Value::Int)
}
