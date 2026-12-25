use std::fmt::Write;
use std::path::Path;

use super::Value;
use super::diff::Change;

/// Draws the changes to one item.
pub fn render(item: &Path, changes: &[Change]) -> String {
    let mut out = format!("{}\n", printable(&item.to_string_lossy()));
    for change in changes {
        let (file, name, before, after) = match change {
            Change::Set {
                file,
                field,
                before,
                after,
            } => (file.as_ref(), *field, lines(before), lines(after)),
            Change::Drop { file, name, value } => {
                (Some(file), name.as_str(), value_lines(value), vec![])
            }
            Change::Rename { file, from, to } => (
                file.as_ref(),
                if file.is_some() { "filename" } else { "folder" },
                vec![from.to_string_lossy().into_owned()],
                vec![to.to_string_lossy().into_owned()],
            ),
        };

        out.push_str("  ");
        if let Some(key) = file {
            let _ = write!(out, "{} ", printable(&key.0));
        }
        let _ = writeln!(out, "{}:", printable(name));
        for (sign, values) in [('-', before), ('+', after)] {
            for value in values {
                let _ = writeln!(out, "    {sign} {}", printable(&value));
            }
        }
    }
    let _ = match changes.len() {
        0 => writeln!(out, "\nno changes"),
        1 => writeln!(out, "\n1 change"),
        n => writeln!(out, "\n{n} changes"),
    };
    out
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
    }
}

/// Indents text of several lines, and escapes control characters so that a
/// tag can't drive the terminal.
fn printable(s: &str) -> String {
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
