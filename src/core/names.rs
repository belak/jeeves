//! Turns field values into folder and file names.

use std::collections::{BTreeMap, HashMap};
use std::path::{Path, PathBuf};
use std::sync::LazyLock;

use minijinja::Environment;
use regex::Regex;
use unicode_normalization::UnicodeNormalization;

use super::config::NameOverrides;
use super::{FieldDef, Fields, File, Item, Role, Schema, Scope, Type, Value};

/// The longest name, in bytes, and the longest path below the library root,
/// in characters. Both count the extension.
const MAX_NAME_BYTES: usize = 200;
const MAX_PATH_CHARS: usize = 240;

const FILE: &str = "file";

/// A library's compiled name templates.
pub struct Names {
    env: Environment<'static>,
    folders: Vec<String>,
    ascii: bool,
}

impl Names {
    pub fn new(
        folders: &[String],
        file: &str,
        ascii: bool,
        schema: &Schema,
    ) -> Result<Self, String> {
        let mut env = Environment::new();
        let mut ids = Vec::new();
        for (i, source) in folders.iter().enumerate() {
            let id = format!("path {}", i + 1);
            add(&mut env, &id, source, schema, true)?;
            ids.push(id);
        }
        add(&mut env, FILE, file, schema, false)?;
        Ok(Names {
            env,
            folders: ids,
            ascii,
        })
    }

    /// Sets the item's folder and its files' names from their fields, with
    /// `overrides` replacing what the templates see.
    pub fn apply(
        &self,
        item: &mut Item,
        overrides: &NameOverrides,
    ) -> Result<(), String> {
        let mut path = PathBuf::new();
        for id in &self.folders {
            let name = self.render(id, &item.fields, &overrides.item)?;
            path.push(checked(&name, "", self.ascii)?);
        }

        let mut names = Vec::new();
        let mut seen = HashMap::new();
        for file in &item.files {
            let mut fields = item.fields.clone();
            fields.extend(file.fields.clone());
            let mut seen_as = overrides.item.clone();
            if let Some(own) = overrides.files.get(&file.key) {
                seen_as.extend(own.clone());
            }
            let name = self
                .render(FILE, &fields, &seen_as)
                .and_then(|name| checked(&name, &extension(file), self.ascii))
                .map_err(|e| format!("{}: {e}", file.key))?;

            if let Some(other) = seen.insert(fold(&name), &file.key) {
                return Err(format!(
                    "{other} and {} would both be named {name}",
                    file.key
                ));
            }
            let full = path.join(&name);
            let chars = full.to_string_lossy().chars().count();
            if chars > MAX_PATH_CHARS {
                return Err(format!(
                    "path is {chars} characters, over the limit of \
                     {MAX_PATH_CHARS}: {}",
                    full.display()
                ));
            }
            names.push(name);
        }

        item.path = path;
        for (file, name) in item.files.iter_mut().zip(names) {
            file.name = name;
        }
        Ok(())
    }

    fn render(
        &self,
        id: &str,
        fields: &Fields,
        overrides: &Fields,
    ) -> Result<String, String> {
        // An empty field is left out, which templates see as undefined.
        let context: BTreeMap<String, minijinja::Value> = fields
            .iter()
            .filter(|(name, _)| !overrides.contains_key(*name))
            .chain(overrides)
            .filter(|(_, value)| !value.is_empty())
            .map(|(name, value)| (name.clone(), template_value(value)))
            .collect();
        self.env
            .get_template(id)
            .and_then(|t| t.render(minijinja::Value::from(context)))
            .map_err(|e| format!("{id} template: {e}"))
    }
}

/// Compiles a template and checks that every field it uses exists.
fn add(
    env: &mut Environment<'static>,
    id: &str,
    source: &str,
    schema: &Schema,
    folder: bool,
) -> Result<(), String> {
    env.add_template_owned(id.to_owned(), source.to_owned())
        .map_err(|e| format!("{id} template: {e}"))?;
    let template = env.get_template(id).map_err(|e| e.to_string())?;
    let mut used: Vec<_> =
        template.undeclared_variables(false).into_iter().collect();
    used.sort();
    for name in used {
        let usable = |d: &&FieldDef| {
            !matches!(d.role, Role::Source | Role::Measured)
                && d.ty != Type::Data
        };
        let def = schema.field(&name).filter(usable);
        match def {
            None => {
                return Err(format!("{id} template: unknown field: {name}"));
            }
            Some(def) if folder && def.scope != Scope::Item => {
                return Err(format!(
                    "{id} template: {name} can differ by file, so it can't \
                     name a folder"
                ));
            }
            Some(_) => {}
        }
    }
    Ok(())
}

fn template_value(value: &Value) -> minijinja::Value {
    match value {
        Value::Text(s) => s.as_str().into(),
        Value::Int(n) => (*n).into(),
        Value::Bool(b) => (*b).into(),
        Value::List(l) => l.clone().into(),
        Value::Data(data) => data.label.as_str().into(),
    }
}

/// A file's extension with its dot, in lower case.
fn extension(file: &File) -> String {
    Path::new(&file.name)
        .extension()
        .map(|ext| format!(".{}", ext.to_string_lossy().to_lowercase()))
        .unwrap_or_default()
}

/// Makes one rendered name safe, adds the extension, and checks the length.
fn checked(rendered: &str, ext: &str, ascii: bool) -> Result<String, String> {
    if rendered.is_empty() {
        return Err("name is empty".into());
    }
    let name = match ascii {
        true => safe(&to_ascii(rendered)),
        false => safe(rendered),
    } + ext;
    if name.len() > MAX_NAME_BYTES {
        return Err(format!(
            "name is {} bytes, over the limit of {MAX_NAME_BYTES}: {name}",
            name.len()
        ));
    }
    Ok(name)
}

/// Turnip's replacements, in order. They drop or soften what Windows and SMB
/// refuse, and avoid hidden files and leading dashes. Go's `\s` is only
/// `[\t\n\f\r ]`, so other spaces stay as they are.
static REPLACE: LazyLock<Vec<(Regex, &str)>> = LazyLock::new(|| {
    [
        (r"[\x{2018}\x{2019}]", "'"),
        (r#"[\x{201c}\x{201d}"]"#, "'"),
        (r"[\t\n\f\r ]+", " "),
        (r"[\t\n\f\r ]*::?[\t\n\f\r ]*", " - "),
        (r"[\t\n\f\r ]+[\\/][\t\n\f\r ]+", " - "),
        (r"[\\/]", "-"),
        (r"[<>?*|\x00-\x1f]", ""),
        (r" {2,}", " "),
        (r"^[\t\n\f\r .]+", ""),
        (r"[\t\n\f\r .]+$", ""),
        (r"^-", "_"),
    ]
    .map(|(pattern, with)| (Regex::new(pattern).unwrap(), with))
    .into()
});

/// Spells a name in ASCII, as in "Agaetis" for "Ágætis". A symbol becomes its
/// name, set apart from the letters beside it: "I❤NY" is "I Heart NY".
fn to_ascii(name: &str) -> String {
    // Not `is_alphanumeric`, which has more than turnip's, such as "½".
    static ALPHANUMERIC: LazyLock<Regex> =
        LazyLock::new(|| Regex::new(r"^[\p{L}\p{Nd}]").unwrap());
    let mut out = String::new();
    let mut chars = name.chars();
    while let Some(c) = chars.next() {
        let ascii = any_ascii::any_ascii_char(c);
        let symbol = ascii
            .strip_prefix(':')
            .and_then(|s| s.strip_suffix(':'))
            .filter(|s| !s.is_empty() && !s.contains([':', ' ']));
        let Some(symbol) = symbol else {
            out.push_str(ascii);
            continue;
        };
        if out.ends_with(|c: char| c.is_ascii_alphanumeric()) {
            out.push(' ');
        }
        for (i, word) in symbol.split('_').enumerate() {
            if i > 0 {
                out.push(' ');
            }
            let (first, rest) = word.split_at(word.len().min(1));
            out.push_str(&first.to_ascii_uppercase());
            out.push_str(rest);
        }
        if ALPHANUMERIC.is_match(chars.as_str()) {
            out.push(' ');
        }
    }
    out
}

fn safe(name: &str) -> String {
    let mut out = name.to_owned();
    for (pattern, with) in REPLACE.iter() {
        out = pattern.replace_all(&out, *with).into_owned();
    }
    if out.is_empty() {
        return "_".into();
    }
    out.nfc().collect()
}

/// A form in which names that some filesystems treat as the same are equal.
/// Going through upper case makes "ß" match "SS".
pub fn fold(name: &str) -> String {
    name.nfc().collect::<String>().to_uppercase().to_lowercase()
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Cases from turnip's `paths/testdata/render.golden`.
    #[test]
    fn safe_matches_turnip() {
        for (name, want) in [
            ("Don\u{2019}t \u{2018}Quote\u{2019} Me", "Don't 'Quote' Me"),
            ("Say \u{201c}Hello\u{201d}", "Say 'Hello'"),
            ("The Fed Hop :: Extras", "The Fed Hop - Extras"),
            ("Op. 67: I. Allegro", "Op. 67 - I. Allegro"),
            ("Op. 67 : II. Andante", "Op. 67 - II. Andante"),
            ("Time:Out", "Time - Out"),
            ("What? <Why> *Who* |Pipe|", "What Why Who Pipe"),
            ("A \"Straight\" Quote", "A 'Straight' Quote"),
            ("AC/DC \\ Back", "AC-DC - Back"),
            (".Hidden", "Hidden"),
            ("Trailing.", "Trailing"),
            ("Tab\there\u{1}", "Tab here"),
            ("Trailing Space   ", "Trailing Space"),
            ("   Leading Space", "Leading Space"),
            ("-Dash", "_Dash"),
            ("...And Justice for All", "And Justice for All"),
            ("*NSYNC", "NSYNC"),
            ("Harry Connick, Jr.", "Harry Connick, Jr"),
            ("Love / Hate", "Love - Hate"),
            ("A * B", "A B"),
            ("Cafe\u{301}", "Caf\u{e9}"),
            ("???", "_"),
            ("..", "_"),
        ] {
            assert_eq!(safe(name), want, "{name:?}");
        }
    }

    /// Turnip's patterns only match ASCII spaces.
    #[test]
    fn unicode_spaces_are_kept() {
        for (name, want, ascii) in [
            ("Wide\u{3000}Space", "Wide\u{3000}Space", "Wide Space"),
            ("\u{3000}Lead", "\u{3000}Lead", "Lead"),
            ("Trail\u{3000}", "Trail\u{3000}", "Trail"),
            ("Trail.\u{a0}", "Trail.\u{a0}", "Trail"),
            ("A\u{a0}: B", "A\u{a0} - B", "A - B"),
            ("A\u{2009}/\u{2009}B", "A\u{2009}-\u{2009}B", "A - B"),
            (
                "Two\u{3000}\u{3000}Wide",
                "Two\u{3000}\u{3000}Wide",
                "Two Wide",
            ),
            ("Tab\t\u{b}\u{c}\r\nEnd", "Tab End", "Tab End"),
            ("A\u{b}B", "AB", "AB"),
        ] {
            assert_eq!(checked(name, "", false).unwrap(), want, "{name:?}");
            assert_eq!(checked(name, "", true).unwrap(), ascii, "{name:?}");
        }
    }

    /// Cases from turnip's `TestASCII`.
    #[test]
    fn ascii_matches_turnip() {
        for (name, want) in [
            ("Sigur Rós", "Sigur Ros"),
            ("Ágætis byrjun", "Agaetis byrjun"),
            ("Straße ½", "Strasse 1-2"),
            ("\u{271d}", "Cross"),
            ("\u{271d} (2007)", "Cross (2007)"),
            ("I \u{2764} NY", "I Heart NY"),
            ("I\u{2764}NY", "I Heart NY"),
            ("I \u{2764}\u{fe0f} NY", "I Heart NY"),
            ("(\u{271d})", "(Cross)"),
            ("\u{2764}\u{e9}", "Heart e"),
            ("\u{2764}\u{b2}", "Heart2"),
            ("\u{2605}", "_"),
            ("?", "_"),
        ] {
            assert_eq!(checked(name, "", true).unwrap(), want, "{name:?}");
        }
    }

    #[test]
    fn length_limit_counts_the_extension() {
        assert!(checked(&"a".repeat(195), ".flac", false).is_ok());
        assert!(checked(&"a".repeat(196), ".flac", false).is_err());
        assert!(checked(&"\u{e9}".repeat(98), ".flac", false).is_err());
    }

    #[test]
    fn fold_matches_what_filesystems_confuse() {
        assert_eq!(fold("Intro"), fold("INTRO"));
        assert_eq!(fold("Stra\u{df}e"), fold("STRASSE"));
        assert_eq!(fold("Cafe\u{301}"), fold("CAF\u{c9}"));
        assert_ne!(fold("Intro"), fold("Outro"));
    }
}
