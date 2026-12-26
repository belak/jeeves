//! Finds albums on MusicBrainz.

use std::cmp::Reverse;
use std::collections::BTreeSet;
use std::path::{Path, PathBuf};

use super::matching::{self, Fit, position, text};
use super::musicbrainz::{self as mb, Id};
use super::{Format, Music, coverart, flac, mp3, pcm, tags};
use crate::core::{
    Candidate, Data, Entry, Error, Fields, FileKey, InputFile, Kind, Offer,
    Part, Result, Source, Value,
};
use crate::kinds::picture;

/// How many releases to offer. Each one is a request.
const MAX_CANDIDATES: usize = 9;

/// Audio that can't be imported. Other files are copied beside the album,
/// where these would be missing from it. W64 is Wave64, which isn't a WAV
/// inside.
const UNSUPPORTED: &[&str] = &[
    "aac", "alac", "ape", "caf", "dff", "dsf", "m4a", "mka", "mp2", "mpc",
    "oga", "ogg", "opus", "shn", "tak", "tta", "w64", "wma", "wv",
];

pub struct MusicBrainz;

impl Source for MusicBrainz {
    fn check_input(&self, media: &[PathBuf], others: &[PathBuf]) -> Result<()> {
        let refused = others.iter().find(|name| {
            let ext = name.extension().unwrap_or_default();
            UNSUPPORTED.iter().any(|bad| ext.eq_ignore_ascii_case(bad))
        });
        if let Some(name) = refused {
            let name = name.display();
            return Err(Error::Other(format!(
                "only FLAC, MP3, WAV, and AIFF can be imported: {name}"
            )));
        }
        let nested = media.iter().find(|name| {
            name.parent() != Some(Path::new(""))
                && matching::folder_disc(name).is_none()
        });
        if let Some(name) = nested {
            let name = name.display();
            return Err(Error::Other(format!(
                "audio must be in the folder itself, or in disc folders such \
                 as CD1: {name}"
            )));
        }
        Ok(())
    }

    fn verify(&self, path: &Path) -> Result<Option<String>> {
        let hashed = match Format::of(path)? {
            Format::Flac => return flac::verify(path),
            Format::Mp3 => mp3::hash(path).map(|_| ()),
            Format::Pcm => pcm::hash(path).map(|_| ()),
        };
        match hashed {
            Err(e @ Error::Io { .. }) => Err(e),
            hashed => Ok(hashed.err().map(|e| e.to_string())),
        }
    }

    fn parse_id(&self, text: &str) -> Option<String> {
        match mb::parse_id(text)? {
            Id::Release(id) => Some(format!("musicbrainz:{id}")),
            Id::Group(_) => None,
        }
    }

    fn identify(&self, files: &[InputFile]) -> Option<String> {
        self.parse_id(common(&first_values(files), "mb_albumid")?)
    }

    fn search_help(&self) -> &'static str {
        "a MusicBrainz URL, or ALBUM / ARTIST to search"
    }

    fn search(
        &self,
        files: &[InputFile],
        text: Option<&str>,
    ) -> Result<Vec<Candidate>> {
        let files = &first_values(files);
        let found = match text.map(|text| (text, mb::parse_id(text))) {
            Some((_, Some(Id::Group(id)))) => mb::search_group(&id)?,
            Some((text, _)) => {
                let (album, artist) =
                    text.rsplit_once(" / ").unwrap_or((text, ""));
                mb::search(album.trim(), artist.trim())?
            }
            None => {
                let artist = common(files, "albumartist")
                    .or_else(|| common(files, "artist"));
                let album = common(files, "album").unwrap_or_default();
                mb::search(album, artist.unwrap_or_default())?
            }
        };

        // The most likely ones are looked up, to compare their lengths.
        let mut ranked: Vec<_> = found
            .into_iter()
            .map(|r| (Fit::of(&r, false, files), Reverse(r.score), r))
            .collect();
        ranked.sort_by(|a, b| (&a.0, a.1).cmp(&(&b.0, b.1)));
        let close = ranked.iter_mut().filter(|r| Fit::is_close(&r.2, files));
        for (fit, _, release) in close.take(MAX_CANDIDATES) {
            *release = mb::release(&release.id)?;
            *fit = Fit::of(release, true, files);
        }
        ranked.sort_by(|a, b| (&a.0, a.1).cmp(&(&b.0, b.1)));

        let best = ranked.into_iter().take(MAX_CANDIDATES);
        let candidate = |(fit, _, release): (Fit, _, mb::Release)| Candidate {
            id: format!("musicbrainz:{}", release.id),
            description: format!(
                "{} | {}",
                release.describe(),
                fit.describe(files.len())
            ),
        };
        Ok(best.map(candidate).collect())
    }

    fn fetch(&self, id: &str) -> Result<Entry> {
        let Some(Id::Release(id)) = mb::parse_id(id) else {
            return Err(Error::Other(format!(
                "not a MusicBrainz release: {id}"
            )));
        };
        let release = mb::release(&id)?;
        Ok(Entry {
            // A release that was merged into another has that one's ID.
            id: format!("musicbrainz:{}", release.id),
            description: release.describe(),
            fields: release.fields(),
            parts: release.parts(),
        })
    }

    fn offers(&self, id: &str) -> Result<Vec<Offer>> {
        let Some(Id::Release(id)) = mb::parse_id(id) else {
            return Ok(Vec::new());
        };
        let front = coverart::front(&id)?.map(|bytes| {
            let label = picture::describe(&bytes);
            Offer {
                from: "the Cover Art Archive".into(),
                data: Data::new(bytes, label),
            }
        });
        Ok(front.into_iter().collect())
    }

    fn assign(
        &self,
        files: &[InputFile],
        parts: &[Part],
    ) -> Vec<Option<usize>> {
        matching::assign(&first_values(files), parts)
    }

    fn describe(&self, files: &[InputFile]) -> Result<Vec<(FileKey, Fields)>> {
        let mut seen = BTreeSet::new();
        let describe = |file: InputFile| {
            let name = file.name.display();
            let place = position(&file);
            let Some(number) = place.number else {
                return Err(Error::Other(format!(
                    "no track number in the tags or name: {name}"
                )));
            };
            let disc = place.disc;
            let key = FileKey(format!("{disc}-{number:02}"));
            if !seen.insert(key.clone()) {
                return Err(Error::Other(format!(
                    "another file is disc {disc}, track {number} too: {name}"
                )));
            }
            let mut fields = file.fields;
            fields.insert("disc".into(), Value::Int(disc));
            fields.insert("number".into(), Value::Int(number));
            if let Some(title) = place.title {
                fields.insert("title".into(), Value::Text(title));
            }
            // These are about a release, and the count is calculated.
            fields
                .retain(|name, _| !name.starts_with("mb_") && name != "discs");
            Ok((key, fields))
        };
        first_values(files).into_iter().map(describe).collect()
    }
}

/// The files with only the first value of each field that holds one.
fn first_values(files: &[InputFile]) -> Vec<InputFile> {
    let mut files = files.to_vec();
    for file in &mut files {
        tags::keep_first(&mut file.fields, Music.schema());
    }
    files
}

/// The text that every file has in a field.
fn common<'a>(files: &'a [InputFile], field: &str) -> Option<&'a str> {
    let first = text(files.first()?, field)?;
    let same = files.iter().all(|file| text(file, field) == Some(first));
    same.then_some(first)
}
