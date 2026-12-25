use std::path::PathBuf;

use crate::core::{Error, Fields, File, Item, Result, Value};
use crate::kinds::{put, take_list, take_text};

pub const VARIOUS_ARTISTS: &str = "Various Artists";

/// Join phrases that introduce featured artists. Plain "with" isn't one,
/// since it also joins equal billings.
const FEATURED_JOINS: [&str; 6] =
    ["feat.", "feat", "ft.", "ft", "featuring", "duet with"];

/// An album, with the fields normalizing uses pulled out of the rest.
pub struct Album {
    path: PathBuf,
    album_artist: Option<String>,
    compilation: Option<Value>,
    tracks: Vec<Track>,
    rest: Fields,
}

struct Track {
    title: Option<String>,
    artist: Option<String>,
    /// Names and join phrases, alternating.
    credit: Option<Vec<String>>,
    /// The file, holding the other fields.
    file: File,
}

impl From<Item> for Album {
    fn from(item: Item) -> Self {
        let mut rest = item.fields;
        Album {
            path: item.path,
            album_artist: take_text(&mut rest, "albumartist"),
            compilation: rest.remove("compilation"),
            tracks: item.files.into_iter().map(Track::from).collect(),
            rest,
        }
    }
}

impl From<File> for Track {
    fn from(mut file: File) -> Self {
        let fields = &mut file.fields;
        Track {
            title: take_text(fields, "title"),
            artist: take_text(fields, "artist"),
            credit: take_list(fields, "artist_credit"),
            file,
        }
    }
}

impl From<Album> for Item {
    fn from(album: Album) -> Self {
        let mut fields = album.rest;
        let artist = album.album_artist.map(Value::Text);
        put(&mut fields, "albumartist", artist);
        put(&mut fields, "compilation", album.compilation);
        Item {
            path: album.path,
            fields,
            files: album.tracks.into_iter().map(File::from).collect(),
        }
    }
}

impl From<Track> for File {
    fn from(track: Track) -> Self {
        let mut file = track.file;
        let fields = &mut file.fields;
        put(fields, "title", track.title.map(Value::Text));
        put(fields, "artist", track.artist.map(Value::Text));
        put(fields, "artist_credit", track.credit.map(Value::List));
        file
    }
}

impl Album {
    /// `featured` says where featured artists go: "artist", "title", or
    /// "none".
    pub fn normalize(&mut self, featured: &str) -> Result<()> {
        if self.album_artist.as_deref() == Some(VARIOUS_ARTISTS) {
            self.compilation = Some(Value::Bool(true));
        }
        for track in &mut self.tracks {
            track.place_featured(featured)?;
        }
        Ok(())
    }
}

impl Track {
    /// Turns the credit into an artist, and moves or drops the featured ones.
    fn place_featured(&mut self, featured: &str) -> Result<()> {
        let Some(credit) = self.credit.take() else {
            return Ok(());
        };
        if credit.len() % 2 == 0 {
            return Err(Error::Other(format!(
                "{}: artist_credit must alternate names and join phrases",
                self.file.key
            )));
        }

        let join = (1..credit.len()).step_by(2).find(|&i| {
            let phrase = credit[i].trim().to_lowercase();
            FEATURED_JOINS.contains(&phrase.as_str())
        });
        self.artist = Some(match join {
            Some(i) if featured != "artist" => {
                if featured == "title"
                    && let Some(title) = &mut self.title
                {
                    let guests = credit[i + 1..].concat();
                    title.push_str(&format!(" (feat. {guests})"));
                }
                credit[..i].concat()
            }
            _ => credit.concat(),
        });
        Ok(())
    }
}
