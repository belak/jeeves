use std::fmt::Write;
use std::path::Path;

use super::diff::Change;
use super::{FileKey, Masked, Schema, Value};

/// One change as drawn, for every file that has it.
struct Entry<'a> {
    /// Empty when the change is to the whole item.
    files: Vec<&'a FileKey>,
    name: &'a str,
    before: Vec<String>,
    after: Vec<String>,
}

/// Draws the changes to one item: those to all of it, then those that several
/// files share, then the rest by file. Bookkeeping is only counted, unless
/// `all` is set or a value would be lost.
pub fn render(
    schema: &Schema,
    item: &Path,
    changes: &[Change],
    all: bool,
) -> String {
    let mut entries: Vec<Entry> = Vec::new();
    let mut hidden = 0;
    for change in changes {
        let entry = entry(change);
        let detail = schema.field(entry.name).is_some_and(|f| f.detail);
        if detail && !all && !entry.after.is_empty() {
            hidden += 1;
            continue;
        }
        let shared = entries.iter_mut().find(|e| {
            !e.files.is_empty()
                && !entry.files.is_empty()
                && e.name == entry.name
                && e.before == entry.before
                && e.after == entry.after
        });
        match shared {
            Some(shared) => shared.files.extend(entry.files),
            None => entries.push(entry),
        }
    }
    entries.sort_by_key(|e| match e.files.len() {
        0 => 0,
        1 => 2,
        _ => 1,
    });

    let mut out = format!("{}\n", printable(&item.to_string_lossy()));
    for entry in entries {
        let keys: Vec<_> =
            entry.files.iter().map(|key| printable(&key.0)).collect();
        out.push_str("  ");
        if !keys.is_empty() {
            let _ = write!(out, "{} ", keys.join(", "));
        }
        let _ = writeln!(out, "{}:", printable(entry.name));
        for (sign, values) in [('-', entry.before), ('+', entry.after)] {
            for value in values {
                let _ = writeln!(out, "    {sign} {}", printable(&value));
            }
        }
    }
    let _ = write!(out, "\n{}", count(changes.len(), "change"));
    if hidden > 0 {
        let _ = write!(out, ", {hidden} not shown (use --all)");
    }
    out.push('\n');
    out
}

/// Draws the changes in the metadata source that overrides hide.
pub fn render_masked(masked: &[Masked]) -> String {
    let mut out = String::new();
    for change in masked {
        let file = change.file.iter().map(|key| format!("{key} "));
        let file = printable(&file.collect::<String>());
        let what = match change.removed {
            true => "override removed, since the new metadata says the same",
            false => "override kept, though the metadata changed to",
        };
        let _ = writeln!(out, "  {file}{}: {what}", change.field);
        for value in change.source.iter().filter(|_| !change.removed) {
            let lines = match value {
                Some(value) => value_lines(value),
                None => vec!["(none)".into()],
            };
            for line in lines {
                let _ = writeln!(out, "      {}", printable(&line));
            }
        }
    }
    out
}

/// "1 change", "2 changes".
pub fn count(n: usize, noun: &str) -> String {
    match n {
        1 => format!("1 {noun}"),
        _ => format!("{n} {noun}s"),
    }
}

fn entry(change: &Change) -> Entry<'_> {
    match change {
        Change::Set {
            file,
            field,
            before,
            after,
        } => Entry {
            files: file.iter().collect(),
            name: field,
            before: lines(before),
            after: lines(after),
        },
        Change::Drop { file, name, value } => Entry {
            files: vec![file],
            name,
            before: value_lines(value),
            after: vec![],
        },
        Change::File {
            name,
            before,
            after,
        } => Entry {
            files: vec![],
            name,
            before: before.iter().map(|data| data.label.clone()).collect(),
            after: after.iter().map(|data| data.label.clone()).collect(),
        },
        Change::Rename { file, from, to } => Entry {
            files: file.iter().collect(),
            name: if file.is_some() { "filename" } else { "folder" },
            before: vec![from.to_string_lossy().into_owned()],
            after: vec![to.to_string_lossy().into_owned()],
        },
    }
}

fn lines(value: &Option<Value>) -> Vec<String> {
    value.as_ref().map(value_lines).unwrap_or_default()
}

/// A line for each value.
fn value_lines(value: &Value) -> Vec<String> {
    match value {
        Value::Text(s) => vec![s.clone()],
        Value::Int(n) => vec![n.to_string()],
        Value::Bool(b) => vec![b.to_string()],
        Value::List(l) => l.clone(),
        Value::Data(data) => vec![data.label.clone()],
    }
}

/// Indents text of several lines, and escapes control characters so that a
/// tag can't drive the terminal.
pub fn printable(s: &str) -> String {
    let mut out = String::new();
    for c in s.chars() {
        match c {
            '\n' => out.push_str("\n      "),
            c if c.is_control() => out.extend(c.escape_default()),
            c => out.push(c),
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn control_characters_are_escaped() {
        assert_eq!(printable("a\x1b[31mb"), "a\\u{1b}[31mb");
        assert_eq!(printable("one\ntwo"), "one\n      two");
    }
}
