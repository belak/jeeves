use std::collections::BTreeMap;

use crate::core::{FieldDef, Fields, Schema, Type, Value};

/// The tags that hold each field. The first is the one to write, and the
/// rest are spellings other programs use.
const TAGS: &[(&str, &[&str])] = &[
    ("album", &["ALBUM"]),
    (
        "albumartist",
        &["ALBUMARTIST", "ALBUM ARTIST", "ALBUM_ARTIST"],
    ),
    ("albumartist_sort", &["ALBUMARTISTSORT"]),
    ("genre", &["GENRE"]),
    ("date", &["DATE", "YEAR"]),
    ("original_date", &["ORIGINALDATE"]),
    ("compilation", &["COMPILATION"]),
    ("discs", &["DISCTOTAL", "TOTALDISCS", "DISCC"]),
    ("mb_albumid", &["MUSICBRAINZ_ALBUMID"]),
    ("mb_albumartistid", &["MUSICBRAINZ_ALBUMARTISTID"]),
    ("mb_releasegroupid", &["MUSICBRAINZ_RELEASEGROUPID"]),
    ("title", &["TITLE"]),
    ("artist", &["ARTIST"]),
    ("composer", &["COMPOSER"]),
    ("composer_sort", &["COMPOSERSORT"]),
    ("disc", &["DISCNUMBER", "DISC"]),
    ("number", &["TRACKNUMBER", "TRACK"]),
    ("disc_tracks", &["TRACKTOTAL", "TOTALTRACKS", "TRACKC"]),
    ("lyrics", &["LYRICS", "UNSYNCEDLYRICS"]),
    ("comment", &["COMMENT", "DESCRIPTION"]),
    ("mb_trackid", &["MUSICBRAINZ_TRACKID"]),
    ("mb_releasetrackid", &["MUSICBRAINZ_RELEASETRACKID"]),
    ("mb_artistid", &["MUSICBRAINZ_ARTISTID"]),
    ("album_gain", &["REPLAYGAIN_ALBUM_GAIN"]),
    ("album_peak", &["REPLAYGAIN_ALBUM_PEAK"]),
    ("track_gain", &["REPLAYGAIN_TRACK_GAIN"]),
    ("track_peak", &["REPLAYGAIN_TRACK_PEAK"]),
];

/// A file's tags, by name in upper case.
pub type Tags = BTreeMap<String, Vec<String>>;

/// The tags that hold these fields.
pub fn join(fields: &Fields) -> Tags {
    let mut tags = Tags::new();
    for (name, spellings) in TAGS {
        let values = match fields.get(*name) {
            None | Some(Value::Data(_)) => continue,
            Some(Value::Text(s)) => vec![s.clone()],
            Some(Value::Int(n)) => vec![n.to_string()],
            Some(Value::Bool(b)) => vec![u8::from(*b).to_string()],
            Some(Value::List(l)) => l.clone(),
        };
        tags.insert(spellings[0].to_owned(), values);
    }
    tags
}

/// The tags with a number, and those with how many there are.
const TOTALS: [(&str, &str); 2] =
    [("TRACKNUMBER", "TRACKTOTAL"), ("DISCNUMBER", "DISCTOTAL")];

/// Puts totals in the same tag as their number, as in "3/12", which is where
/// players look for them in MP3s.
pub fn fold_totals(tags: &mut Tags) {
    for (number, total) in TOTALS {
        if let Some([n]) = tags.get(number).map(Vec::as_slice)
            && let Some([of]) = tags.get(total).map(Vec::as_slice)
        {
            let folded = format!("{n}/{of}");
            tags.remove(total);
            tags.insert(number.into(), vec![folded]);
        }
    }
}

/// Undoes `fold_totals`. A total that isn't with its number is renamed, so that
/// it isn't taken for the field.
pub fn unfold_totals(tags: &mut Tags) {
    let spellings = |tag| {
        let mut all = TAGS.iter().map(|(_, spellings)| *spellings);
        all.find(|spellings| spellings[0] == tag).unwrap_or(&[])
    };
    for (number, total) in TOTALS {
        if !spellings(number).iter().any(|tag| tags.contains_key(*tag)) {
            continue;
        }
        for tag in spellings(total) {
            if let Some(values) = tags.remove(*tag) {
                tags.insert(format!("separate {tag}"), values);
            }
        }
        if let Some([folded]) = tags.get(number).map(Vec::as_slice)
            && let Some((n, of)) = folded.split_once('/')
        {
            let (n, of) = (n.to_owned(), of.to_owned());
            tags.insert(number.into(), vec![n]);
            tags.insert(total.into(), vec![of]);
        }
    }
}

/// Sorts tags into the schema's fields and those that belong to none.
pub fn split(
    mut tags: Tags,
    schema: &Schema,
) -> (Fields, Vec<(String, Value)>) {
    let mut fields = Fields::new();
    for (name, spellings) in TAGS {
        let values = spellings.iter().find_map(|tag| tags.remove(*tag));
        if let (Some(values), Some(def)) = (values, schema.field(name)) {
            fields.insert(name.to_string(), parse(def, values));
        }
    }
    let extra = tags.into_iter().map(|(name, values)| (name, any(values)));
    (fields, extra.collect())
}

/// Reads a tag as its field's type. A value that doesn't fit is kept as text,
/// and several values as a list, so that they show up as a change.
fn parse(def: &FieldDef, values: Vec<String>) -> Value {
    if def.ty == Type::List {
        return Value::List(values);
    }
    if let [value] = values.as_slice() {
        let parsed = match def.ty {
            Type::Int => number(value).map(Value::Int),
            Type::Bool => flag(value).map(Value::Bool),
            _ => None,
        };
        if let Some(parsed) = parsed {
            return parsed;
        }
    }
    any(values)
}

/// Reduces fields that hold one value, but were read with several, to the
/// first.
pub fn keep_first(fields: &mut Fields, schema: &Schema) {
    for (name, value) in fields {
        if let Some(def) = schema.field(name)
            && def.ty != Type::List
            && let Value::List(values) = value
        {
            values.truncate(1);
            *value = parse(def, std::mem::take(values));
        }
    }
}

pub fn any(mut values: Vec<String>) -> Value {
    if values.len() == 1 {
        Value::Text(values.remove(0))
    } else {
        Value::List(values)
    }
}

/// Reads "N" or "N/TOTAL" as N.
fn number(s: &str) -> Option<i64> {
    let n = s.split('/').next()?.trim();
    n.parse().ok().filter(|n| *n >= 0)
}

fn flag(s: &str) -> Option<bool> {
    match s.trim().to_lowercase().as_str() {
        "1" | "true" | "yes" => Some(true),
        "0" | "false" | "no" | "" => Some(false),
        _ => None,
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::Kind;
    use crate::kinds::music::Music;

    #[test]
    fn every_field_in_files_has_a_tag() {
        let fields = Music.schema().fields.iter();
        let want: Vec<_> = fields
            .filter(|f| f.in_files() && f.ty != Type::Data)
            .map(|f| f.name)
            .collect();
        let got: Vec<_> = TAGS.iter().map(|(name, _)| *name).collect();
        assert_eq!(got, want);
    }

    #[test]
    fn totals_fold_and_unfold() {
        let tags = |pairs: &[(&str, &str)]| -> Tags {
            let pairs = pairs.iter();
            pairs
                .map(|(k, v)| (k.to_string(), vec![v.to_string()]))
                .collect()
        };
        for (apart, folded) in [
            (
                vec![
                    ("TRACKNUMBER", "0"),
                    ("TRACKTOTAL", "12"),
                    ("DISCNUMBER", "1"),
                    ("DISCTOTAL", "2"),
                ],
                vec![("TRACKNUMBER", "0/12"), ("DISCNUMBER", "1/2")],
            ),
            (vec![("TRACKNUMBER", "3")], vec![("TRACKNUMBER", "3")]),
            // A total has nothing to be with.
            (vec![("DISCTOTAL", "2")], vec![("DISCTOTAL", "2")]),
        ] {
            let mut got = tags(&apart);
            fold_totals(&mut got);
            assert_eq!(got, tags(&folded));
            unfold_totals(&mut got);
            assert_eq!(got, tags(&apart));
        }
        for (number, total) in
            [("TRACKNUMBER", "TRACKTOTAL"), ("DISC", "DISCC")]
        {
            let mut got = tags(&[(number, "3"), (total, "12")]);
            unfold_totals(&mut got);
            let renamed = format!("separate {total}");
            assert_eq!(got, tags(&[(number, "3"), (&renamed, "12")]));
        }
    }

    #[test]
    fn splits_tags_into_fields_and_extra() {
        let tags = [
            ("TRACKNUMBER", vec!["1/5"]),
            ("DISCNUMBER", vec!["A"]),
            ("GENRE", vec!["Jazz", "Modal"]),
            ("COMPILATION", vec!["0"]),
            ("DATE", vec!["1959"]),
            ("YEAR", vec!["1997"]),
            ("ENCODER", vec!["X"]),
            ("REPLAYGAIN_TRACK_GAIN", vec!["-1 dB"]),
        ];
        let tags = tags.map(|(name, values)| {
            (name.into(), values.into_iter().map(String::from).collect())
        });
        let (fields, extra) = split(tags.into(), Music.schema());

        let text = |s: &str| Value::Text(s.into());
        let genres = Value::List(vec!["Jazz".into(), "Modal".into()]);
        let want = [
            ("number", Value::Int(1)),
            ("disc", text("A")),
            ("genre", genres),
            ("compilation", Value::Bool(false)),
            ("date", text("1959")),
            ("track_gain", text("-1 dB")),
        ];
        assert_eq!(fields, want.map(|(k, v)| (k.to_owned(), v)).into());
        assert_eq!(
            extra,
            [("ENCODER".into(), text("X")), ("YEAR".into(), text("1997"))]
        );
    }
}
