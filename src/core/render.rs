use std::fmt::Write;
use std::path::Path;

use super::diff::Change;
use super::preview::INDENT;
use super::{FileKey, Masked, Preview, Schema, Type, Unused, Value};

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
    unused: &[Unused],
    all: bool,
) -> String {
    let (changed, hidden) = render_changes(schema, changes, all);
    let mut out = format!("{}\n{changed}", printable(&item.to_string_lossy()));
    out.push_str(&render_unused(unused, all));
    let _ = write!(out, "\n{}", count(changes.len(), "change"));
    if hidden > 0 {
        let _ = write!(out, ", {hidden} not shown (use --all)");
    }
    out.push('\n');
    out
}

/// Draws only the changes themselves. Also returns how many aren't shown.
pub fn render_changes(
    schema: &Schema,
    changes: &[Change],
    all: bool,
) -> (String, usize) {
    let mut entries: Vec<Entry> = Vec::new();
    let mut hidden = 0;
    for change in changes {
        let entry = entry(change);
        let def = schema.field(entry.name);
        let detail = def.is_some_and(|f| f.detail);
        // A field that holds one value loses the others of several, but not
        // copies of the same one.
        let loses = entry.after.is_empty()
            || entry.before.windows(2).any(|pair| pair[0] != pair[1])
                && def.is_some_and(|f| f.ty != Type::List);
        if detail && !all && !loses {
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

    let mut out = String::new();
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
    (out, hidden)
}

/// How many things that aren't used are listed without `all`.
const UNUSED: usize = 5;

/// Lists what the item could have had instead.
fn render_unused(unused: &[Unused], all: bool) -> String {
    let mut out = String::new();
    let shown = if all { unused.len() } else { UNUSED };
    let mut name = None;
    for Unused {
        name: is,
        from,
        data,
    } in unused.iter().take(shown)
    {
        if name.replace(is) != Some(is) {
            let _ = writeln!(out, "  {is} not used:");
        }
        let label = printable(&data.label);
        let _ = writeln!(out, "    {label}, from {}", printable(from));
    }
    if unused.len() > shown {
        let more = unused.len() - shown;
        let _ = writeln!(out, "    {more} more (use --all)");
    }
    out
}

/// Draws images with the Kitty graphics protocol, below the review they are
/// from: https://sw.kovidgoyal.net/kitty/graphics-protocol/
pub fn render_previews(previews: &[Preview]) -> String {
    let mut out = String::new();
    for preview in previews {
        let rows = preview.rows;
        let keys: Vec<_> =
            preview.files.iter().map(|key| printable(&key.0)).collect();
        let keys = match keys.is_empty() {
            true => String::new(),
            false => format!("{} ", keys.join(", ")),
        };
        let _ = writeln!(out, "  {keys}{}:", printable(&preview.name));
        // Terminals differ in where an image leaves the cursor. This makes
        // room for it first, so that the cursor doesn't have to move.
        for _ in 0..rows {
            out.push('\n');
        }
        let _ = write!(out, "\x1b[{rows}A{}", " ".repeat(INDENT.into()));
        out.push_str(&graphics(&preview.png, rows));
        let _ = write!(out, "\r\x1b[{rows}B\n");
    }
    out
}

/// The most of an image that one escape sequence can hold.
const CHUNK: usize = 4096;

/// The escape sequences that draw a PNG at the cursor. The terminal doesn't
/// answer, not even with an error, since that would look like typing.
fn graphics(png: &[u8], rows: u16) -> String {
    let data = base64(png);
    let chunks = data.len().div_ceil(CHUNK);
    let mut out = String::new();
    for i in 0..chunks {
        let chunk = &data[i * CHUNK..data.len().min((i + 1) * CHUNK)];
        let first = match i {
            0 => format!("a=T,f=100,C=1,r={rows},"),
            _ => String::new(),
        };
        let more = u8::from(i + 1 < chunks);
        let _ = write!(out, "\x1b_G{first}q=2,m={more};{chunk}\x1b\\");
    }
    out
}

fn base64(data: &[u8]) -> String {
    const DIGITS: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZ\
                                abcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::new();
    for three in data.chunks(3) {
        let byte = |i| u32::from(three.get(i).copied().unwrap_or(0));
        let bits = byte(0) << 16 | byte(1) << 8 | byte(2);
        for i in 0..4 {
            let digit = DIGITS[(bits >> (18 - 6 * i)) as usize & 63];
            out.push(if i > three.len() { '=' } else { digit.into() });
        }
    }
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

/// A size as in "3.4 MB".
pub fn size(bytes: u64) -> String {
    let mut n = bytes as f64;
    let mut units = ["B", "kB", "MB", "GB", "TB"].into_iter().peekable();
    while let Some(unit) = units.next() {
        // What would be rounded to 1000 gets the next unit too.
        if n < 999.95 || units.peek().is_none() {
            return match unit {
                "B" => format!("{bytes} B"),
                _ => format!("{n:.1} {unit}"),
            };
        }
        n /= 1000.0;
    }
    unreachable!("the last unit takes everything")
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
    use crate::core::{FieldDef, Role, Scope};

    #[test]
    fn images_are_sent_in_chunks() {
        for (text, want) in
            [("f", "Zg=="), ("fo", "Zm8="), ("foo", "Zm9v"), ("", "")]
        {
            assert_eq!(base64(text.as_bytes()), want);
        }
        assert_eq!(base64(&[0xfb, 0xff, 0xbf]), "+/+/");

        // 3072 bytes fill a chunk exactly.
        let (full, end) = ("A".repeat(4096), "\x1b\\");
        let first = "\x1b_Ga=T,f=100,C=1,r=7,q=2";
        assert_eq!(graphics(&[0; 3072], 7), format!("{first},m=0;{full}{end}"));
        assert_eq!(
            graphics(&[0; 6145], 7),
            format!(
                "{first},m=1;{full}{end}\x1b_Gq=2,m=1;{full}{end}\
                 \x1b_Gq=2,m=0;AA=={end}"
            )
        );
    }

    /// Bookkeeping is only shown if a value would be lost, which a copy of
    /// the same one isn't.
    #[test]
    fn copies_of_a_value_are_not_lost() {
        let def = |name, role| FieldDef {
            name,
            ty: Type::Text,
            scope: Scope::File,
            role,
            required: false,
            detail: true,
        };
        let schema = Schema {
            fields: Box::leak(Box::new([
                def("id", Role::Stored),
                def("gain", Role::Measured),
            ])),
            settings: &[],
        };
        for (field, before, after, shown) in [
            ("id", &["A", "A"][..], "A", false),
            ("id", &["A", "A"], "B", false),
            ("id", &["A", "B"], "A", true),
            ("id", &["A", "A", "B"], "A", true),
            ("gain", &["-1 dB", "-1 dB"], "-2 dB", false),
            ("gain", &["-1 dB", "-3 dB"], "-2 dB", true),
        ] {
            let list = before.iter().map(|s| s.to_string()).collect();
            let change = Change::Set {
                file: Some(FileKey("1".into())),
                field,
                before: Some(Value::List(list)),
                after: Some(Value::Text(after.into())),
            };
            let path = Path::new("item");
            let out = render(&schema, path, &[change], &[], false);
            assert_eq!(!out.contains("not shown"), shown, "{before:?}: {out}");
            assert_eq!(out.contains(field), shown, "{before:?}: {out}");
        }
    }

    #[test]
    fn previews_leave_the_cursor_below() {
        let preview = Preview {
            files: vec![FileKey("a\x1b".into()), FileKey("b".into())],
            name: "cover".into(),
            png: vec![0; 3],
            rows: 2,
        };
        assert_eq!(
            render_previews(&[preview]),
            "  a\\u{1b}, b cover:\n\n\n\x1b[2A    \
             \x1b_Ga=T,f=100,C=1,r=2,q=2,m=0;AAAA\x1b\\\r\x1b[2B\n"
        );
    }

    #[test]
    fn sizes() {
        for (bytes, want) in [
            (0, "0 B"),
            (999, "999 B"),
            (1000, "1.0 kB"),
            (999_949, "999.9 kB"),
            (999_950, "1.0 MB"),
            (12_345_678, "12.3 MB"),
            (2_000_000_000_000_000, "2000.0 TB"),
        ] {
            assert_eq!(size(bytes), want);
        }
    }

    #[test]
    fn control_characters_are_escaped() {
        assert_eq!(printable("a\x1b[31mb"), "a\\u{1b}[31mb");
        assert_eq!(printable("one\ntwo"), "one\n      two");
    }
}
