//! Albums of FLAC files, and MP3s for what was only released that way. WAV and
//! AIFF files are converted to FLAC by an import.

mod album;
mod cover;
mod coverart;
mod flac;
mod gain;
mod lame;
mod matching;
mod mp3;
mod musicbrainz;
mod pcm;
mod program;
mod source;
mod tags;

use std::collections::BTreeMap;
use std::io::{self, Read};
use std::path::Path;

use lofty::picture::Picture;
use md5::{Digest, Md5};

use crate::core::{
    Additions, ContentHash, Conversion, Data, Error, FieldDef, Fields,
    FileData, FileHash, Folder, Hashed, Item, Kind, NewFile, Origin, Result,
    Role, Schema, Scope, Setting, Settings, Source, SyncSetting, SyncSettings,
    Target, Thumbnail, Type, Value,
};
use album::Album;
use cover::{ART, ART_CHOICES, COVER};
use gain::{
    ALBUM_GAIN, ALBUM_PEAK, GAIN, GAIN_CHOICES, TRACK_GAIN, TRACK_PEAK,
};
use tags::Tags;

pub struct Music;

const fn field(name: &'static str, ty: Type, scope: Scope) -> FieldDef {
    FieldDef {
        name,
        ty,
        scope,
        role: Role::Stored,
        required: false,
        detail: false,
    }
}

const fn required(field: FieldDef) -> FieldDef {
    FieldDef {
        required: true,
        ..field
    }
}

const fn detail(field: FieldDef) -> FieldDef {
    FieldDef {
        detail: true,
        ..field
    }
}

const fn role(role: Role, field: FieldDef) -> FieldDef {
    FieldDef { role, ..field }
}

const fn measured(name: &'static str, scope: Scope) -> FieldDef {
    detail(role(Role::Measured, field(name, Type::Text, scope)))
}

const FEATURED: &str = "featured_artists";

static SCHEMA: Schema = Schema {
    fields: &[
        required(field("album", Type::Text, Scope::Item)),
        required(field("albumartist", Type::Text, Scope::Item)),
        detail(field("albumartist_sort", Type::Text, Scope::Item)),
        field("genre", Type::Text, Scope::Item),
        field("date", Type::Date, Scope::Item),
        role(Role::NameOnly, field("year", Type::Int, Scope::Item)),
        field("original_date", Type::Date, Scope::Item),
        role(
            Role::NameOnly,
            field("original_year", Type::Int, Scope::Item),
        ),
        field("compilation", Type::Bool, Scope::Item),
        // The release's disc count, or the highest disc number if that is more
        // and this isn't overridden.
        detail(field("discs", Type::Int, Scope::Item)),
        detail(field("mb_albumid", Type::Text, Scope::Item)),
        detail(field("mb_albumartistid", Type::List, Scope::Item)),
        detail(field("mb_releasegroupid", Type::Text, Scope::Item)),
        required(field("title", Type::Text, Scope::File)),
        field("artist", Type::Text, Scope::Shared),
        // Names and the phrases joining them, alternating, as in
        // ["A", " feat. ", "B"]. Replaces `artist`.
        role(
            Role::Source,
            field("artist_credit", Type::List, Scope::Shared),
        ),
        field("composer", Type::Text, Scope::Shared),
        detail(field("composer_sort", Type::Text, Scope::Shared)),
        field("disc", Type::Int, Scope::Shared),
        field("number", Type::Int, Scope::File),
        detail(role(
            Role::Derived,
            field("disc_tracks", Type::Int, Scope::Shared),
        )),
        field("lyrics", Type::Text, Scope::File),
        field("comment", Type::Text, Scope::Shared),
        detail(field("mb_trackid", Type::Text, Scope::File)),
        detail(field("mb_releasetrackid", Type::Text, Scope::File)),
        detail(field("mb_artistid", Type::List, Scope::Shared)),
        measured(ALBUM_GAIN, Scope::Item),
        measured(ALBUM_PEAK, Scope::Item),
        measured(TRACK_GAIN, Scope::File),
        measured(TRACK_PEAK, Scope::File),
        role(Role::Measured, field(COVER, Type::Data, Scope::Shared)),
    ],
    settings: &[
        Setting {
            name: FEATURED,
            choices: &["artist", "title", "none"],
        },
        Setting {
            name: ART,
            choices: ART_CHOICES,
        },
        Setting {
            name: GAIN,
            choices: GAIN_CHOICES,
        },
    ],
};

impl Kind for Music {
    fn schema(&self) -> &'static Schema {
        &SCHEMA
    }

    fn default_config(&self) -> &'static str {
        include_str!("library.toml")
    }

    fn sync_formats(&self) -> &'static [&'static str] {
        lame::NAMES
    }

    fn target(&self, name: &str) -> Option<&'static dyn Target> {
        lame::target(name)
    }

    fn is_media(&self, name: &str) -> bool {
        Format::of(Path::new(name)).is_ok()
    }

    fn read(&self, path: &Path) -> Result<FileData> {
        read(path, |_| {})
    }

    fn hash(&self, path: &Path) -> Result<Hashed> {
        match Format::of(path)? {
            Format::Flac => flac::hash(path),
            Format::Mp3 => mp3::hash(path).map(Hashed::from),
            Format::Pcm => pcm::hash(path),
        }
    }

    fn can_write(&self) -> bool {
        true
    }

    fn write(
        &self,
        path: &Path,
        fields: &Fields,
        keep: &[(String, Value)],
    ) -> Result<()> {
        let tags = tags::join(fields);
        let cover = fields.get(COVER);
        match Format::of(path)? {
            Format::Flac => {
                let old = flac::sized_pictures(path)?;
                flac::write(path, tags, old, cover, keep)
            }
            Format::Mp3 => {
                mp3::write(path, tags, mp3::pictures(path)?, cover, keep)
            }
            Format::Pcm => {
                Err(Error::invalid(path, "only an import can convert it"))
            }
        }
    }

    fn content_size(&self, path: &Path) -> Result<u64> {
        match Format::of(path)? {
            Format::Flac => flac::audio_size(path),
            Format::Mp3 => Ok(mp3::audio(path)?.limit()),
            Format::Pcm => Ok(0),
        }
    }

    fn sync_settings(&self) -> &'static [SyncSetting] {
        cover::SYNC
    }

    fn adapt(
        &self,
        from: &Origin,
        settings: &SyncSettings,
        converts: bool,
        item: &mut Item,
    ) -> Result<Vec<NewFile>> {
        cover::adapt(from, settings, converts, item)
    }

    fn read_synced(&self, path: &Path) -> Result<FileData> {
        match Format::of(path)? {
            Format::Mp3 => read(path, tags::unfold_totals),
            _ => self.read(path),
        }
    }

    fn write_synced(
        &self,
        from: &Path,
        path: &Path,
        fields: &Fields,
        keep: &[(String, Value)],
    ) -> Result<()> {
        let mut tags = tags::join(fields);
        let cover = fields.get(COVER);
        let Format::Mp3 = Format::of(path)? else {
            let old = flac::sized_pictures(from)?;
            return flac::write(path, tags, old, cover, keep);
        };
        tags::fold_totals(&mut tags);
        let old = pictures(from)?.into_iter().map(mp3::attachable);
        mp3::write(path, tags, old.collect(), cover, keep)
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
            let discs = item
                .fields
                .entry("discs".into())
                .or_insert(Value::Int(last));
            // An override can move a file to a disc the release doesn't have.
            if let Value::Int(discs) = discs {
                *discs = last.max(*discs);
            }
        }
        for (date, name) in
            [("date", "year"), ("original_date", "original_year")]
        {
            if let Some(year) = item.fields.get(date).and_then(super::year) {
                item.fields.insert(name.into(), year);
            }
        }
        item
    }

    fn complete(
        &self,
        folder: &Folder,
        settings: &Settings,
        item: &mut Item,
    ) -> Result<Additions> {
        let additions = cover::complete(folder, settings, item)?;
        gain::complete(folder, settings, item)?;
        Ok(additions)
    }

    fn wants_offers(
        &self,
        others: &[String],
        importing: bool,
        settings: &Settings,
    ) -> bool {
        cover::wants_offers(others, importing, settings)
    }

    fn check_cover(&self, bytes: Vec<u8>) -> Result<Data> {
        cover::check(bytes)
    }

    fn allows_cover(&self, settings: &Settings) -> Result<()> {
        cover::allowed(settings)
    }

    fn conversion(&self, name: &Path) -> Option<Conversion> {
        let what = match Format::of(name).ok()? {
            Format::Flac => "recompressed",
            Format::Pcm => "converted to FLAC",
            Format::Mp3 => return None,
        };
        let extension = "flac";
        Some(Conversion { what, extension })
    }

    fn convert(&self, from: &Path, to: &Path) -> Result<()> {
        match Format::of(from)? {
            Format::Pcm => pcm::convert(from, to),
            _ => flac::recompress(from, to),
        }
    }

    fn check_converted(
        &self,
        from: &Path,
        hash: &ContentHash,
        to: &Path,
    ) -> Result<()> {
        match Format::of(from)? {
            Format::Pcm => pcm::check_converted(from, hash, to),
            _ => flac::check_same(from, hash, to),
        }
    }

    fn thumbnail(&self, bytes: &[u8]) -> Option<Thumbnail> {
        super::picture::thumbnail(bytes)
    }

    fn source(&self) -> Option<&'static dyn Source> {
        Some(&source::MusicBrainz)
    }
}

/// Reads a file, whose tags are first passed to `change`.
fn read(path: &Path, change: impl FnOnce(&mut Tags)) -> Result<FileData> {
    let mut warnings = Vec::new();
    let (mut tags, mut more, pictures, hash, length) = match Format::of(path)? {
        Format::Flac => {
            let flac = flac::read(path)?;
            let hash = flac.hash.map_or(FileHash::Slow, FileHash::Quick);
            (flac.tags, flac.extra, flac.pictures, hash, flac.length)
        }
        Format::Mp3 => {
            let (tags, more, pictures, length) = mp3::read(path)?;
            (tags, more, pictures, FileHash::Slow, length)
        }
        Format::Pcm => {
            let pcm = pcm::read(path)?;
            let slow = FileHash::Slow;
            warnings = pcm.warnings;
            (pcm.tags, pcm.extra, pcm.pictures, slow, pcm.length)
        }
    };
    change(&mut tags);
    let (mut fields, mut extra) = tags::split(tags, &SCHEMA);
    extra.append(&mut more);
    let (cover, mut others) = cover::split(&pictures);
    if let Some(cover) = cover {
        fields.insert(COVER.into(), Value::Data(cover));
    }
    extra.append(&mut others);
    Ok(FileData {
        hash,
        fields,
        extra,
        // Lofty says 0 when it can't tell.
        length: Some(length).filter(|length| !length.is_zero()),
        warnings,
    })
}

/// The content of a file's cover, which `read` only described.
fn front(path: &Path, described: &Data) -> Result<Vec<u8>> {
    pictures(path)?
        .into_iter()
        .find(cover::is_front)
        .map(|picture| picture.into_data())
        .filter(|bytes| Data::hash(bytes) == described.hash)
        .ok_or_else(|| Error::Changed(path.to_owned()))
}

fn pictures(path: &Path) -> Result<Vec<Picture>> {
    match Format::of(path)? {
        Format::Flac => flac::pictures(path),
        Format::Mp3 => mp3::pictures(path),
        Format::Pcm => pcm::pictures(path),
    }
}

enum Format {
    Flac,
    Mp3,
    /// WAV and AIFF, which only an import takes.
    Pcm,
}

impl Format {
    fn of(path: &Path) -> Result<Self> {
        let ext = path.extension().unwrap_or_default();
        if ext.eq_ignore_ascii_case("flac") {
            Ok(Format::Flac)
        } else if ext.eq_ignore_ascii_case("mp3") {
            Ok(Format::Mp3)
        } else if ["wav", "wave", "bwf", "rf64", "aif", "aiff", "aifc"]
            .iter()
            .any(|known| ext.eq_ignore_ascii_case(known))
        {
            Ok(Format::Pcm)
        } else {
            Err(Error::invalid(path, "not a FLAC, MP3, WAV, or AIFF file"))
        }
    }
}

fn unreadable(problem: &'static str) -> io::Error {
    io::Error::new(io::ErrorKind::InvalidData, problem)
}

/// The MD5 of the rest of a file.
fn digest(file: &mut impl Read) -> io::Result<Vec<u8>> {
    let mut hash = Md5::new();
    let mut buffer = vec![0; 1 << 16];
    loop {
        match file.read(&mut buffer)? {
            0 => return Ok(hash.finalize().to_vec()),
            n => hash.update(&buffer[..n]),
        }
    }
}

/// The size in an ID3v2 header, which uses seven bits of each byte.
fn syncsafe(bytes: &[u8]) -> u64 {
    let bytes = bytes[..4].iter();
    bytes.fold(0, |n, b| n << 7 | u64::from(b & 0x7f))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::{File, FileKey};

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

    /// Runs a program that writes the file at `to`.
    fn encode(program: &str, args: &[&str], from: &Path, to: &Path) {
        let mut command = std::process::Command::new(program);
        let out = command.args(args).arg(from).arg(to).output().unwrap();
        assert!(out.status.success(), "{out:?}");
    }

    /// A copy without the pictures gets them from the file that has them, even
    /// if the cover and the others are only described.
    #[test]
    fn copies_get_pictures_from_their_source() {
        let dir = tempfile::tempdir().unwrap();
        let (raw, wav) = (dir.path().join("raw"), dir.path().join("a.wav"));
        std::fs::write(&raw, [0; 8000]).unwrap();
        let lame = ["--silent", "-r", "-s", "44.1", "-m", "m"];
        let mp3 = dir.path().join("a.mp3");
        encode("lame", &lame, &raw, &mp3);
        encode("lame", &["--silent", "--decode"], &mp3, &wav);
        let flac = dir.path().join("a.flac");
        encode("flac", &["--silent", "-o"], &flac, &wav);

        let image = Data::new(b"image".to_vec(), String::new());
        let title = ("title", text("A"));
        let with =
            |data: Data| fields([title.clone(), (COVER, Value::Data(data))]);
        for path in [flac, mp3] {
            let copy = path
                .with_file_name("copy")
                .with_extension(path.extension().unwrap());
            std::fs::copy(&path, &copy).unwrap();
            Music.write(&path, &with(image.clone()), &[]).unwrap();
            let described = Data {
                bytes: None,
                ..image.clone()
            };
            let wanted = with(described);
            assert!(Music.write(&copy, &wanted, &[]).is_err());
            Music.write_synced(&path, &copy, &wanted, &[]).unwrap();
            assert_eq!(Music.read_synced(&copy).unwrap().fields, wanted);
            // It can also be its own source.
            Music.write_synced(&copy, &copy, &wanted, &[]).unwrap();
            assert_eq!(Music.read_synced(&copy).unwrap().fields, wanted);
        }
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

        // Discs 1 and 3 of a release with two. Track totals are counts, so
        // a gap in the numbers doesn't matter.
        let tracks = [track(1, 1), track(1, 4), track(3, 1)];
        let gap = item(fields([("discs", Value::Int(2))]), tracks);
        let got = Music.derive(gap);
        assert_eq!(got.fields["discs"], Value::Int(3));
        let counts = got.files.iter().map(|f| &f.fields["disc_tracks"]);
        assert!(counts.eq(&[2, 2, 1].map(Value::Int)));
    }
}
