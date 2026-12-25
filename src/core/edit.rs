//! Changes the user's overrides.toml, keeping their comments and formatting.
//!
//! The editor shows what every field is now on lines that start with `#=`,
//! below the table that would override it. Tables that aren't there yet are
//! added with a heading that ends in `#=`. Saving takes both out again, except
//! for the headings that were used.

use std::collections::BTreeMap;
use std::ops::Range;
use std::path::{Path, PathBuf};

use toml_edit::{Document, DocumentMut, Item as Node, TableLike};

use super::cache::Cache;
use super::config::{Lock, Overrides, Texts, toml_value};
use super::plan::{Plan, load, normalize, plan_with, read, resolve};
use super::{
    Error, FieldDef, Fields, FileKey, Library, Previews, Result, Role, Scope,
    Value,
};

const MARK: &str = "#=";

const HELP: &str = "\
#= Lines like this one show what each field is now, and are removed when you
#= save. Take the \"#= \" off one to override that field. An empty value, \"\",
#= clears a field, and removing an override goes back to the metadata source.
";

/// An item's overrides while they are being edited.
pub struct Edit {
    item: PathBuf,
    before: Texts,
    /// What to show in the editor.
    pub text: String,
}

impl Edit {
    pub fn new(library: &Library, cache: &Cache, item: &Path) -> Result<Self> {
        let before = load(library, item)?;
        let schema = library.kind.schema();
        let root = &library.root;
        let lock = Lock::parse(root, item, &before.lock, schema)?;
        let text = before.overrides.clone().unwrap_or_default();
        let parsed = Overrides::parse(root, &lock, Some(&text), schema);
        let text = match parsed {
            Ok(overrides) => {
                // Missing or replaced files can't be fixed by editing.
                if let Err(
                    e @ (Error::Mismatch { .. } | Error::WrongContent { .. }),
                ) = read(library, cache, &lock)
                {
                    return Err(e);
                }
                to_edit(library, &lock, &text, &overrides)
                    .map_err(|e| Error::invalid(item, e))?
            }
            // Editing is how to fix them, so they are shown as they are.
            Err(_) => text,
        };
        Ok(Edit {
            item: item.to_owned(),
            before,
            text,
        })
    }

    /// Plans for the overrides to become what the user saved. Returns `None`
    /// if they are what they were.
    pub fn plan(
        &self,
        library: &Library,
        cache: &Cache,
        previews: &mut Previews,
        saved: &str,
    ) -> Result<Option<Plan>> {
        let old = self.before.overrides.as_deref().unwrap_or_default();
        let text =
            edited(old, saved).map_err(|e| Error::invalid(&self.item, e))?;
        let Some(text) = text else {
            return Ok(None);
        };
        let after = Texts {
            lock: self.before.lock.clone(),
            overrides: Some(text),
        };
        let before = self.before.clone();
        let mut plan =
            plan_with(library, cache, &self.item, before, after, Some(&[]))?;
        plan.preview(library, previews);
        Ok(Some(plan))
    }
}

/// What to show in the editor for overrides, which `text` holds.
pub(super) fn to_edit(
    library: &Library,
    lock: &Lock,
    text: &str,
    overrides: &Overrides,
) -> Result<String> {
    let tables = tables(library, lock, overrides)?;
    annotate(text, &tables).map_err(Error::Other)
}

/// The overrides that the user saved, or `None` if they are still the `old`
/// ones.
pub(super) fn edited(old: &str, saved: &str) -> Result<Option<String>, String> {
    let text = strip(saved)?;
    Ok((text.trim_end() != old.trim_end()).then_some(text))
}

/// What the editor shows for one table.
struct Reference {
    /// `None` for the whole item.
    file: Option<FileKey>,
    label: String,
    lines: Vec<String>,
}

impl Reference {
    fn heading(&self) -> String {
        match &self.file {
            None => "[item]".into(),
            Some(key) => format!("[file.{}]", quoted(&key.0)),
        }
    }
}

fn tables(
    library: &Library,
    lock: &Lock,
    overrides: &Overrides,
) -> Result<Vec<Reference>> {
    let fields = library.kind.schema().fields;
    let from = lock.metadata.split(':').next().unwrap_or_default();
    let source = normalize(library, lock.item.clone(), overrides)?;
    let now = resolve(library, lock.item.clone(), overrides)?;

    let at_item = |def: &&FieldDef| {
        def.scope == Scope::Item || overrides.item.contains_key(def.name)
    };
    let mut lines = Vec::new();
    for def in fields.iter().filter(at_item) {
        // Files can have a value of their own for a field set for them all.
        let first = &source.files[0];
        let same = source.files.iter().all(|f| {
            source.value(f, def.name) == source.value(first, def.name)
        });
        lines.extend(line(
            def,
            from,
            source.value(first, def.name).filter(|_| same),
            now.fields.get(def.name).filter(|v| !v.is_empty()),
            overrides.item.contains_key(def.name),
            false,
        ));
    }
    let mut out = vec![Reference {
        file: None,
        label: "the whole item".into(),
        lines,
    }];

    let none = Fields::new();
    let files = source.files.iter().zip(&now.files);
    for (source_file, now_file) in files {
        let own = overrides.files.get(&now_file.key).unwrap_or(&none);
        let mut lines = Vec::new();
        for def in fields.iter().filter(|def| def.scope != Scope::Item) {
            lines.extend(line(
                def,
                from,
                source.value(source_file, def.name),
                now.value(now_file, def.name),
                own.contains_key(def.name),
                overrides.item.contains_key(def.name),
            ));
        }
        out.push(Reference {
            file: Some(now_file.key.clone()),
            label: now_file.name.clone(),
            lines,
        });
    }
    Ok(out)
}

/// Shows a field's value and where it is from. `here` is whether this table
/// overrides it, and `above` whether the item's does.
fn line(
    def: &FieldDef,
    from: &str,
    source: Option<&Value>,
    now: Option<&Value>,
    here: bool,
    above: bool,
) -> Option<String> {
    let name = def.name;
    if def.role == Role::Source {
        return None;
    }
    if def.role != Role::Stored {
        let value = shown(now?);
        return Some(format!("{name} is {value}, which is calculated"));
    }
    Some(match (here, source, now) {
        (true, Some(value), _) => {
            format!(
                "{name} is overridden here, and is {} in {from}",
                shown(value)
            )
        }
        (true, None, _) => format!("{name} is only set here"),
        (_, _, None) => format!("{name} = \"\"   # not set"),
        (_, _, Some(value)) => {
            let from = match (above, source) {
                (true, _) => "from [item]".to_owned(),
                (_, Some(source)) if source == value => format!("from {from}"),
                _ => "calculated".to_owned(),
            };
            format!("{name} = {}   # {from}", shown(value))
        }
    })
}

/// A value as TOML on one line.
fn shown(value: &Value) -> String {
    match value {
        Value::Text(s) => quoted(s),
        Value::List(l) => {
            let l: Vec<_> = l.iter().map(|s| quoted(s)).collect();
            format!("[{}]", l.join(", "))
        }
        other => toml_value(other).to_string(),
    }
}

/// Quotes text on one line. JSON's escapes all work in TOML.
fn quoted(s: &str) -> String {
    serde_json::Value::from(s)
        .to_string()
        .replace('\x7f', "\\u007f")
}

/// Adds the references below the tables they belong to.
fn annotate(text: &str, references: &[Reference]) -> Result<String, String> {
    let doc = Document::parse(text).map_err(|e| e.to_string())?;
    // The end of the line each table's heading is on.
    let mut headings = BTreeMap::new();
    let mut loose = Vec::new();
    let mut missing = Vec::new();
    for reference in references {
        let node = find(doc.as_table(), reference.file.as_ref());
        match node {
            None => missing.push(reference),
            Some(node) => match heading(text, node) {
                Some(line) => {
                    headings.insert(line.end, reference);
                }
                None => loose.push(reference),
            },
        }
    }

    let mut out = String::from(HELP);
    let mut done = 0;
    for (end, reference) in headings {
        out.push_str(&text[done..end]);
        if !out.ends_with('\n') {
            out.push('\n');
        }
        push_lines(&mut out, reference);
        done = end;
    }
    out.push_str(&text[done..]);
    if !out.ends_with('\n') {
        out.push('\n');
    }
    // These have no heading to go below, as in `item.genre = "Jazz"`.
    for reference in loose {
        let heading = reference.heading();
        out.push_str(&format!("{MARK}\n{MARK} {heading}, set above:\n"));
        push_lines(&mut out, reference);
    }
    for reference in missing {
        let (heading, label) = (reference.heading(), &reference.label);
        let label = label.replace(char::is_control, " ");
        out.push_str(&format!("{MARK}\n{heading}   {MARK} {label}\n"));
        push_lines(&mut out, reference);
    }
    Ok(out)
}

fn push_lines(out: &mut String, reference: &Reference) {
    for line in &reference.lines {
        out.push_str(&format!("{MARK} {line}\n"));
    }
}

/// The table that overrides fields of the item or of a file.
fn find<'a>(
    top: &'a dyn TableLike,
    file: Option<&FileKey>,
) -> Option<&'a Node> {
    match file {
        None => top.get("item"),
        Some(key) => top.get("file")?.as_table_like()?.get(&key.0),
    }
}

/// The line that holds a table's heading, if it has one.
fn heading(text: &str, node: &Node) -> Option<Range<usize>> {
    let table = node.as_table()?;
    if table.is_dotted() || table.is_implicit() {
        return None;
    }
    let start = table.span()?.start;
    let line = line_at(text, start);
    text[line.clone()]
        .trim_start()
        .starts_with('[')
        .then_some(line)
}

/// The line around an offset, with its line break.
fn line_at(text: &str, at: usize) -> Range<usize> {
    let start = text[..at].rfind('\n').map_or(0, |i| i + 1);
    let end = text[at..].find('\n').map_or(text.len(), |i| at + i + 1);
    start..end
}

/// Takes out what `annotate` added.
fn strip(text: &str) -> Result<String, String> {
    let doc = Document::parse(text).map_err(|e| e.to_string())?;
    let mut values = Vec::new();
    spans(doc.as_table(), &mut values);

    let mut lines: Vec<(&str, bool)> = Vec::new();
    let mut at = 0;
    for line in text.split_inclusive('\n') {
        let start = at;
        at += line.len();
        // A long string can hold anything.
        let quoted = values.iter().any(|v| v.start < start && start < v.end);
        if quoted || !line.trim_start().starts_with(MARK) {
            lines.push((line, quoted));
        }
    }

    let mut out = String::new();
    for (i, (line, quoted)) in lines.iter().enumerate() {
        let added = line
            .split_once(&format!("]   {MARK} "))
            .filter(|_| !quoted && line.starts_with('['));
        let Some((heading, label)) = added else {
            out.push_str(line);
            continue;
        };
        let next = lines[i + 1..].iter().find(|(l, _)| !l.trim().is_empty());
        if next.is_none_or(|(l, _)| l.trim_start().starts_with('[')) {
            continue;
        }
        if !out.is_empty() && !out.ends_with("\n\n") {
            out.push('\n');
        }
        out.push_str(&format!("{heading}]   # {label}"));
    }
    Ok(out)
}

/// Collects where the values below a table are.
fn spans(table: &dyn TableLike, out: &mut Vec<Range<usize>>) {
    for (_, node) in table.iter() {
        match node.as_value() {
            Some(value) => out.extend(value.span()),
            None => {
                if let Some(table) = node.as_table_like() {
                    spans(table, out);
                }
            }
        }
    }
}

/// Removes one override.
pub fn remove_field(
    text: &str,
    file: Option<&FileKey>,
    field: &str,
) -> Result<String, String> {
    let mut doc: DocumentMut = text.parse().map_err(|e| format!("{e}"))?;
    let node = match file {
        None => doc.get_mut("item"),
        Some(key) => doc.get_mut("file").and_then(|f| f.get_mut(&key.0)),
    };
    if let Some(table) = node.and_then(Node::as_table_like_mut) {
        table.remove(field);
    }
    Ok(doc.to_string())
}

/// Removes every override for a file. Comments at the top of the text stay.
pub fn remove_file(text: &str, key: &FileKey) -> Result<String, String> {
    let mut doc: DocumentMut = text.parse().map_err(|e| format!("{e}"))?;
    let files = doc.get_mut("file").and_then(Node::as_table_like_mut);
    let Some(removed) = files.and_then(|files| files.remove(&key.0)) else {
        return Ok(text.to_owned());
    };
    let above = removed
        .as_table()
        .and_then(|t| t.decor().prefix()?.as_str())
        .filter(|above| !above.trim().is_empty() && text.starts_with(above));
    Ok(above.unwrap_or_default().to_owned() + &doc.to_string())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn reference(key: Option<&str>, lines: &[&str]) -> Reference {
        Reference {
            file: key.map(|key| FileKey(key.into())),
            label: "Label".into(),
            lines: lines.iter().map(|s| s.to_string()).collect(),
        }
    }

    fn references() -> [Reference; 3] {
        [
            reference(None, &["genre = \"\""]),
            reference(Some("1-01"), &["title = \"One\""]),
            reference(Some("1-02"), &["title = \"Two\""]),
        ]
    }

    #[test]
    fn saving_without_changes_gives_the_same_text() {
        for text in [
            "",
            "# mine\n",
            "# mine\n[item]   # album\ngenre = \"Jazz\"\n\n# why\n\
             [file.\"1-02\"]\ntitle = \"2\"\n",
            "item.genre = \"Jazz\"\nfile.\"1-01\".title = \"1\"\n",
            "[file.\"1-01\".names]\ntitle = \"1\"\n",
            "[file]\n\"1-01\" = { title = \"1\" }\n",
            "[file.\"1-01\"]\nlyrics = \"\"\"\n[item]\n#= not ours\n\
             [a]   #= b\n\"\"\"\n",
        ] {
            let shown = annotate(text, &references()).unwrap();
            assert!(shown.contains("#= title = \"Two\"\n"), "{shown}");
            assert_eq!(strip(&shown).unwrap(), text, "{shown}");
        }
    }

    #[test]
    fn references_go_below_their_table() {
        let text = "[file.\"1-01\"]\ncomposer = \"X\"\n";
        let shown = annotate(text, &references()).unwrap();
        assert_eq!(
            shown.strip_prefix(HELP).unwrap(),
            "[file.\"1-01\"]\n#= title = \"One\"\ncomposer = \"X\"\n\
             #=\n[item]   #= Label\n#= genre = \"\"\n\
             #=\n[file.\"1-02\"]   #= Label\n#= title = \"Two\"\n"
        );
    }

    #[test]
    fn a_used_table_is_kept() {
        let shown = annotate("", &references()).unwrap();
        let edited = shown
            .replace("#= genre = \"\"", "genre = \"Jazz\"")
            .replace("#= title = \"Two\"", "title = \"2\"");
        assert_eq!(
            strip(&edited).unwrap(),
            "[item]   # Label\ngenre = \"Jazz\"\n\n\
             [file.\"1-02\"]   # Label\ntitle = \"2\"\n"
        );
    }

    #[test]
    fn removing_keeps_the_rest() {
        let text = "# mine\n[file.\"1-01\"]\ntitle = \"1\"\n\n\
                    [file.\"1-01\".names]\ntitle = \"x\"\n\n\
                    # two\n[file.\"1-02\"]   # Two\n# why\ntitle = \"2\"\n\
                    composer = \"C\"  # sure\n";
        assert_eq!(
            remove_file(text, &FileKey("1-01".into())).unwrap(),
            "# mine\n\n# two\n[file.\"1-02\"]   # Two\n# why\n\
             title = \"2\"\ncomposer = \"C\"  # sure\n"
        );
        let key = FileKey("1-02".into());
        let got = remove_field(text, Some(&key), "title").unwrap();
        assert!(got.ends_with("# Two\ncomposer = \"C\"  # sure\n"), "{got}");
        assert!(got.starts_with("# mine\n[file.\"1-01\"]\ntitle"), "{got}");
    }
}
