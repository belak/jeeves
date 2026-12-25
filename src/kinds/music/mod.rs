//! Albums of FLAC files.

mod album;
mod tags;

use std::collections::BTreeMap;
use std::path::Path;

use crate::core::{
    FieldDef, FileData, Item, Kind, Result, Role, Schema, Scope, Setting,
    Settings, Type, Value,
};
use album::Album;

pub struct Music;

const fn field(name: &'static str, ty: Type, scope: Scope) -> FieldDef {
    FieldDef {
        name,
        ty,
        scope,
        role: Role::Stored,
        required: false,
    }
}

const fn required(field: FieldDef) -> FieldDef {
    FieldDef {
        required: true,
        ..field
    }
}

const fn role(role: Role, field: FieldDef) -> FieldDef {
    FieldDef { role, ..field }
}

const FEATURED: &str = "featured_artists";

static SCHEMA: Schema = Schema {
    fields: &[
        required(field("album", Type::Text, Scope::Item)),
        required(field("albumartist", Type::Text, Scope::Item)),
        field("albumartist_sort", Type::Text, Scope::Item),
        field("genre", Type::Text, Scope::Item),
        field("date", Type::Date, Scope::Item),
        role(Role::NameOnly, field("year", Type::Int, Scope::Item)),
        field("original_date", Type::Date, Scope::Item),
        field("compilation", Type::Bool, Scope::Item),
        // The release's disc count. Without one, the highest disc number.
        field("discs", Type::Int, Scope::Item),
        field("mb_albumid", Type::Text, Scope::Item),
        field("mb_albumartistid", Type::List, Scope::Item),
        field("mb_releasegroupid", Type::Text, Scope::Item),
        required(field("title", Type::Text, Scope::File)),
        field("artist", Type::Text, Scope::Shared),
        // Names and the phrases joining them, alternating, as in
        // ["A", " feat. ", "B"]. Replaces `artist`.
        role(
            Role::Source,
            field("artist_credit", Type::List, Scope::Shared),
        ),
        field("composer", Type::Text, Scope::Shared),
        field("composer_sort", Type::Text, Scope::Shared),
        field("disc", Type::Int, Scope::Shared),
        field("number", Type::Int, Scope::File),
        role(
            Role::Derived,
            field("disc_tracks", Type::Int, Scope::Shared),
        ),
        field("lyrics", Type::Text, Scope::File),
        field("comment", Type::Text, Scope::Shared),
        field("mb_trackid", Type::Text, Scope::File),
        field("mb_releasetrackid", Type::Text, Scope::File),
        field("mb_artistid", Type::List, Scope::Shared),
    ],
    settings: &[Setting {
        name: FEATURED,
        choices: &["artist", "title", "none"],
    }],
};

impl Kind for Music {
    fn schema(&self) -> &'static Schema {
        &SCHEMA
    }

    fn read(&self, path: &Path) -> Result<FileData> {
        tags::read(path, &SCHEMA)
    }

    fn normalize(&self, item: Item, settings: &Settings) -> Result<Item> {
        let mut album = Album::from(item);
        album.normalize(&settings[FEATURED])?;
        Ok(album.into())
    }

    fn derive(&self, mut item: Item) -> Item {
        let int = |file, name| match item.value(file, name) {
            Some(Value::Int(n)) => Some(*n),
            _ => None,
        };
        let discs: Vec<_> = item.files.iter().map(|f| int(f, "disc")).collect();
        let numbers: Vec<_> =
            item.files.iter().map(|f| int(f, "number")).collect();

        // A pregap track, number 0, isn't counted, as in MusicBrainz.
        let mut counts = BTreeMap::new();
        for (disc, number) in discs.iter().zip(&numbers) {
            if number.is_some_and(|n| n > 0) {
                *counts.entry(*disc).or_insert(0) += 1;
            }
        }
        for (i, file) in item.files.iter_mut().enumerate() {
            if let Some(count) = counts.get(&discs[i])
                && numbers[i].is_some()
            {
                let count = Value::Int(*count);
                file.fields.insert("disc_tracks".into(), count);
            }
        }

        if let Some(last) = discs.into_iter().flatten().max() {
            item.fields
                .entry("discs".into())
                .or_insert(Value::Int(last));
        }
        if let Some(year) = item.fields.get("date").and_then(super::year) {
            item.fields.insert("year".into(), year);
        }
        item
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::{Fields, File, FileKey};

    fn text(s: &str) -> Value {
        Value::Text(s.into())
    }

    fn list(l: &[&str]) -> Value {
        Value::List(l.iter().map(|s| s.to_string()).collect())
    }

    fn fields<const N: usize>(pairs: [(&str, Value); N]) -> Fields {
        pairs.map(|(name, value)| (name.to_owned(), value)).into()
    }

    fn item<const N: usize>(album: Fields, tracks: [Fields; N]) -> Item {
        let files = tracks.into_iter().enumerate().map(|(i, fields)| File {
            key: FileKey(format!("1-{:02}", i + 1)),
            name: format!("{i}.flac"),
            fields,
            extra: vec![],
        });
        Item {
            path: "Artist/Album".into(),
            fields: album,
            files: files.collect(),
        }
    }

    fn normalize(item: Item, featured: &str) -> Item {
        let settings = Settings::from([(FEATURED, featured.to_owned())]);
        Music.normalize(item, &settings).unwrap()
    }

    #[test]
    fn album_round_trips_through_item() {
        let item = item(
            fields([
                ("album", text("Album")),
                ("albumartist", text("A")),
                ("compilation", Value::Bool(false)),
                ("discs", Value::Int(2)),
            ]),
            [
                fields([
                    ("title", text("One")),
                    ("artist_credit", list(&["A", " feat. ", "B"])),
                    ("number", Value::Int(1)),
                    ("mb_artistid", list(&["a", "b"])),
                ]),
                // A cleared field and one of the wrong type survive too.
                fields([
                    ("genre", Value::cleared()),
                    ("title", list(&["Two", "Zwei"])),
                    ("artist", text("A")),
                ]),
            ],
        );
        assert_eq!(Item::from(Album::from(item.clone())), item);
    }

    #[test]
    fn featured_artists() {
        let credit = list(&["A", " & ", "B", " Ft. ", "C", " & ", "D"]);
        let track =
            fields([("title", text("Song")), ("artist_credit", credit)]);
        for (setting, title, artist) in [
            ("artist", "Song", "A & B Ft. C & D"),
            ("title", "Song (feat. C & D)", "A & B"),
            ("none", "Song", "A & B"),
        ] {
            let got = normalize(item(fields([]), [track.clone()]), setting);
            let want =
                fields([("title", text(title)), ("artist", text(artist))]);
            assert_eq!(got.files[0].fields, want, "{setting}");
        }
    }

    /// Splitting the joined text at "feat" would break this name.
    #[test]
    fn a_name_that_looks_like_a_join_phrase() {
        let track = fields([
            ("title", text("Dixie Chicken")),
            ("artist_credit", list(&["Little Feat", " & ", "Friends"])),
        ]);
        let got = normalize(item(fields([]), [track]), "none");
        let artist = &got.files[0].fields["artist"];
        assert_eq!(*artist, text("Little Feat & Friends"));
    }

    #[test]
    fn various_artists_is_a_compilation() {
        let various = fields([("albumartist", text("Various Artists"))]);
        let got = normalize(item(various, []), "artist");
        assert_eq!(got.fields["compilation"], Value::Bool(true));
    }

    #[test]
    fn derives_counts_from_discs_and_numbers() {
        let track = |disc, number| {
            fields([("disc", Value::Int(disc)), ("number", Value::Int(number))])
        };
        let album = fields([("date", text("1959-08-17"))]);
        let tracks = [track(1, 0), track(1, 1), track(1, 2), track(2, 1)];
        let got = Music.derive(item(album, tracks));

        assert_eq!(got.fields["year"], Value::Int(1959));
        assert_eq!(got.fields["discs"], Value::Int(2));
        let counts: Vec<_> = got
            .files
            .iter()
            .map(|f| f.fields["disc_tracks"].clone())
            .collect();
        assert_eq!(counts, [2, 2, 2, 1].map(Value::Int));

        // One disc of a set of three.
        let set = item(fields([("discs", Value::Int(3))]), [track(1, 1)]);
        assert_eq!(Music.derive(set).fields["discs"], Value::Int(3));
    }
}
