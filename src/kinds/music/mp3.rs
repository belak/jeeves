use std::fs::{self, File};
use std::io::{self, Cursor, Read, Seek, SeekFrom};
use std::path::Path;
use std::time::Duration;

use lofty::TextEncoding;
use lofty::config::{ParseOptions, ParsingMode, WriteOptions};
use lofty::file::AudioFile;
use lofty::id3::v2::{
    AttachedPictureFrame, CommentFrame, ExtendedTextFrame, Frame, FrameId,
    Id3v2Tag, TextInformationFrame, UniqueFileIdentifierFrame,
    UnsynchronizedTextFrame,
};
use lofty::mpeg::MpegFile;
use lofty::picture::Picture;
use lofty::tag::ItemValue;
use lofty::tag::TagExt;

use super::tags::{Tags, is_replaygain};
use super::{cover, digest, syncsafe, unreadable};
use crate::core::{ContentHash, Error, Result, Value};

/// The text frames that hold tags. Names and frames are matched as TagLib
/// does.
const TEXT: &[(&str, &str)] = &[
    ("ALBUM", "TALB"),
    ("ALBUMARTIST", "TPE2"),
    ("ALBUMARTISTSORT", "TSO2"),
    ("ARTIST", "TPE1"),
    ("COMPILATION", "TCMP"),
    ("COMPOSER", "TCOM"),
    ("COMPOSERSORT", "TSOC"),
    ("DATE", "TDRC"),
    ("DISCNUMBER", "TPOS"),
    ("GENRE", "TCON"),
    ("ORIGINALDATE", "TDOR"),
    ("TITLE", "TIT2"),
    ("TRACKNUMBER", "TRCK"),
];

/// User text frames whose description isn't the tag's name.
const USER_TEXT: &[(&str, &str)] = &[
    ("MUSICBRAINZ_ALBUMID", "MusicBrainz Album Id"),
    ("MUSICBRAINZ_ALBUMARTISTID", "MusicBrainz Album Artist Id"),
    ("MUSICBRAINZ_ARTISTID", "MusicBrainz Artist Id"),
    ("MUSICBRAINZ_RELEASEGROUPID", "MusicBrainz Release Group Id"),
    ("MUSICBRAINZ_RELEASETRACKID", "MusicBrainz Release Track Id"),
];

/// The owner of the frame holding a recording's ID.
const MUSICBRAINZ: &str = "http://musicbrainz.org";
const RECORDING: &str = "MUSICBRAINZ_TRACKID";

/// What a file holds outside the tags that are fields, by name.
type Extra = Vec<(String, Value)>;

/// Reads the ID3v2 tags, what else the file holds that `write` removes, the
/// pictures, and the length.
pub fn read(path: &Path) -> Result<(Tags, Extra, Vec<Picture>, Duration)> {
    let mp3 = open(path)?;
    let mut tags = Tags::new();
    let mut extra = Extra::new();
    let data = || Value::Text("(data)".into());

    if let Some(id3) = mp3.id3v2() {
        for frame in id3 {
            if is_kept(frame) || matches!(frame, Frame::Picture(_)) {
                continue;
            }
            let Some((name, values)) = tag(id3, frame) else {
                extra.push((frame.id_str().to_owned(), data()));
                continue;
            };
            tags.entry(name).or_default().extend(values);
        }
    }
    if let Some(ape) = mp3.ape() {
        for item in ape {
            let value = match item.value() {
                ItemValue::Text(s) | ItemValue::Locator(s) => {
                    Value::Text(s.clone())
                }
                ItemValue::Binary(_) => data(),
            };
            extra.push((format!("APE {}", item.key()), value));
        }
    }
    if let Some(id3) = mp3.id3v1() {
        let number = |n: Option<u16>| n.map(|n| n.to_string());
        let year = File::open(path)
            .and_then(|mut file| id3v1_year(&mut file))
            .map_err(|e| Error::io(path, e))?
            .map(|year| String::from_utf8_lossy(&year).into_owned())
            .map(|year| year.trim_matches(['\0', ' ']).to_owned());
        for (name, value) in [
            ("title", id3.title.clone()),
            ("artist", id3.artist.clone()),
            ("album", id3.album.clone()),
            ("year", year),
            ("comment", id3.comment.clone()),
            ("track", number(id3.track_number.map(u16::from))),
            ("genre", number(id3.genre.map(u16::from))),
        ] {
            if let Some(value) = value.filter(|v| !v.is_empty()) {
                extra.push((format!("ID3v1 {name}"), Value::Text(value)));
            }
        }
    }
    let pictures = attached(&mp3);
    Ok((tags, extra, pictures, mp3.properties().duration()))
}

pub fn pictures(path: &Path) -> Result<Vec<Picture>> {
    Ok(attached(&open(path)?))
}

fn attached(mp3: &MpegFile) -> Vec<Picture> {
    let frames = mp3.id3v2().into_iter().flatten();
    frames
        .filter_map(|frame| match frame {
            Frame::Picture(frame) => Some(frame.picture.clone().into_owned()),
            _ => None,
        })
        .collect()
}

/// Replaces every tag but ReplayGain's, and every picture but the ones to
/// keep.
pub fn write(
    path: &Path,
    tags: Tags,
    cover: Option<&Value>,
    keep: &[(String, Value)],
) -> Result<()> {
    let audio = hash(path)?;
    let mp3 = open(path)?;
    let mut id3 = Id3v2Tag::new();
    let kept = mp3.id3v2().into_iter().flatten().filter(|f| is_kept(f));
    let kept: Vec<Frame<'static>> = kept.cloned().collect();
    for frame in &kept {
        id3.insert(frame.clone());
    }
    for (name, values) in tags {
        id3.insert(frame(name, values));
    }
    let pictures = cover::arrange(attached(&mp3), |p| p, |p| p, cover, keep)?;
    for picture in &pictures {
        let utf8 = TextEncoding::UTF8;
        let frame = AttachedPictureFrame::new(utf8, picture.clone());
        id3.insert(Frame::Picture(frame));
    }
    // The new file is the tag and the audio, with nothing else.
    let mut content = Vec::new();
    id3.dump_to(&mut content, WriteOptions::default())
        .map_err(|e| Error::invalid(path, e))?;
    let copy = || {
        read_audio(path)?.read_to_end(&mut content)?;
        fs::write(path, content)
    };
    copy().map_err(|e| Error::io(path, e))?;

    if hash(path)? != audio {
        return Err(Error::invalid(path, "writing tags changed the audio"));
    }
    let mp3 = open(path)?;
    let after = mp3.id3v2().into_iter().flatten().filter(|f| is_kept(f));
    if !after.eq(&kept) {
        return Err(Error::invalid(path, "writing tags changed ReplayGain"));
    }
    if attached(&mp3) != pictures {
        return Err(Error::invalid(path, "writing tags changed a picture"));
    }
    Ok(())
}

fn open(path: &Path) -> Result<MpegFile> {
    // Strict, since Lofty otherwise drops frames it can't read.
    let options = ParseOptions::new().parsing_mode(ParsingMode::Strict);
    let io = |e| Error::io(path, e);
    let mut file = File::open(path).map_err(io)?;
    let year = id3v1_year(&mut file).map_err(io)?;
    file.rewind().map_err(io)?;
    let parsed = match year {
        // Then it also refuses an ID3v1 tag without a year, which is common.
        Some(year) if !year.iter().all(u8::is_ascii_digit) => {
            let mut content = Vec::new();
            file.read_to_end(&mut content).map_err(io)?;
            let at = content.len() - 128 + ID3V1_YEAR;
            content[at..at + 4].copy_from_slice(b"0000");
            MpegFile::read_from(&mut Cursor::new(content), options)
        }
        _ => MpegFile::read_from(&mut file, options),
    };
    parsed.map_err(|e| Error::invalid(path, e))
}

/// Where the year is in an ID3v1 tag, which is the last 128 bytes of a file.
const ID3V1_YEAR: usize = 93;

/// The bytes of the year in the ID3v1 tag, if there is a tag.
fn id3v1_year(file: &mut (impl Read + Seek)) -> io::Result<Option<[u8; 4]>> {
    let size = file.seek(SeekFrom::End(0))?;
    let Some(start) = size.checked_sub(128) else {
        return Ok(None);
    };
    if at::<3>(file, start, size)? != Some(*b"TAG") {
        return Ok(None);
    }
    at(file, start + ID3V1_YEAR as u64, size)
}

/// Whether writing leaves a frame alone, as it does ReplayGain.
fn is_kept(frame: &Frame) -> bool {
    match frame {
        Frame::RelativeVolumeAdjustment(_) => true,
        Frame::UserText(text) => is_replaygain(&text.description),
        _ => false,
    }
}

/// The tag a frame holds, unless it holds data.
fn tag(id3: &Id3v2Tag, frame: &Frame) -> Option<(String, Vec<String>)> {
    let id = frame.id_str();
    let named = |table: &[(&str, &str)], key: &str| {
        let found = table.iter().find(|(_, k)| k.eq_ignore_ascii_case(key));
        found.map(|(name, _)| name.to_string())
    };
    let name = || named(TEXT, id).unwrap_or_else(|| id.to_owned());
    let split = |s: &str| {
        let s = s.trim_end_matches('\0');
        s.split('\0').map(str::to_owned).collect::<Vec<_>>()
    };
    // TagLib describes lyrics as "LYRICS".
    let described = |name: &str, description: &str| {
        if description.is_empty() || description.eq_ignore_ascii_case(name) {
            name.to_owned()
        } else {
            format!("{name}:{description}")
        }
    };
    Some(match frame {
        // Old files store genres as numbers.
        Frame::Text(_) if id == "TCON" => {
            let genres = id3.genres().into_iter().flatten();
            (name(), genres.map(str::to_owned).collect())
        }
        Frame::Text(text) => (name(), split(&text.value)),
        Frame::Timestamp(time) => (name(), vec![time.timestamp.to_string()]),
        Frame::UserText(text) => (
            named(USER_TEXT, &text.description)
                .unwrap_or_else(|| text.description.to_uppercase()),
            split(&text.content),
        ),
        Frame::Comment(text) => (
            described("COMMENT", &text.description),
            vec![text.content.to_string()],
        ),
        Frame::UnsynchronizedText(text) => (
            described("LYRICS", &text.description),
            vec![text.content.to_string()],
        ),
        Frame::UniqueFileIdentifier(id) if id.owner == MUSICBRAINZ => (
            RECORDING.to_owned(),
            vec![String::from_utf8(id.identifier.to_vec()).ok()?],
        ),
        Frame::Url(url) => (name(), vec![url.url().to_owned()]),
        _ => return None,
    })
}

/// The frame that holds a tag.
fn frame(name: String, values: Vec<String>) -> Frame<'static> {
    let utf8 = TextEncoding::UTF8;
    let value = values.join("\0");
    let language = lofty::tag::items::UNKNOWN_LANGUAGE;
    if let Some((_, id)) = TEXT.iter().find(|(tag, _)| *tag == name) {
        let id = FrameId::Valid((*id).into());
        return TextInformationFrame::new(id, utf8, value).into();
    }
    match name.as_str() {
        "COMMENT" => CommentFrame::new(utf8, language, "", value).into(),
        "LYRICS" => {
            UnsynchronizedTextFrame::new(utf8, language, "", value).into()
        }
        RECORDING => {
            UniqueFileIdentifierFrame::new(MUSICBRAINZ, value.into_bytes())
                .into()
        }
        _ => {
            let user = USER_TEXT.iter().find(|(tag, _)| *tag == name);
            let description = user.map_or(name.clone(), |(_, d)| (*d).into());
            ExtendedTextFrame::new(utf8, description, value).into()
        }
    }
}

/// The MD5 of the audio frames, which lie between any tags at the start and
/// the end. Includes the first frame, with LAME's header.
pub fn hash(path: &Path) -> Result<ContentHash> {
    let md5 = read_audio(path)
        .and_then(|mut audio| digest(&mut audio))
        .map_err(|e| Error::io(path, e))?;
    Ok(ContentHash::digest("mpeg-md5", &md5))
}

fn read_audio(path: &Path) -> io::Result<impl Read> {
    let mut file = File::open(path)?;
    let size = file.metadata()?.len();
    let (start, end) = frames(&mut file, size)?;
    file.seek(SeekFrom::Start(start))?;
    Ok(file.take(end - start))
}

/// Where the audio frames of a file start and end.
fn frames(file: &mut (impl Read + Seek), size: u64) -> io::Result<(u64, u64)> {
    let (mut start, mut end) = (0, size);
    while let Some(tag) = at::<10>(file, start, end)?
        && tag.starts_with(b"ID3")
    {
        let footer = if tag[5] & 0x10 != 0 { 10 } else { 0 };
        start += 10 + syncsafe(&tag[6..]) + footer;
        if start > end {
            return Err(unreadable("the ID3v2 tag is cut short"));
        }
    }
    while let Some(size) = tag_before(file, start, end)? {
        end = end
            .checked_sub(size)
            .filter(|end| *end >= start)
            .ok_or_else(|| unreadable("a tag at the end is cut short"))?;
    }
    match at::<2>(file, start, end)? {
        Some([0xff, second]) if second & 0xe0 == 0xe0 => Ok((start, end)),
        _ => Err(unreadable("the audio doesn't start with an MPEG frame")),
    }
}

/// The size of the tag that ends at `end`, if there is one.
fn tag_before(
    file: &mut (impl Read + Seek),
    start: u64,
    end: u64,
) -> io::Result<Option<u64>> {
    let before = |size: u64| end.checked_sub(size).filter(|at| *at >= start);
    if let Some(at_) = before(128)
        && at::<3>(file, at_, end)? == Some(*b"TAG")
    {
        return Ok(Some(128));
    }
    if let Some(at_) = before(32)
        && let Some(footer) = at::<32>(file, at_, end)?
        && footer.starts_with(b"APETAGEX")
    {
        let word =
            |i: usize| u32::from_le_bytes(footer[i..i + 4].try_into().unwrap());
        // The size counts the items and footer, but not the header.
        let header = if word(20) & (1 << 31) != 0 { 32 } else { 0 };
        return Ok(Some(u64::from(word(12)).max(32) + header));
    }
    if let Some(at_) = before(10)
        && let Some(footer) = at::<10>(file, at_, end)?
        && footer.starts_with(b"3DI")
    {
        return Ok(Some(20 + syncsafe(&footer[6..])));
    }
    Ok(None)
}

/// Reads `N` bytes at an offset, if there are that many before `end`.
fn at<const N: usize>(
    file: &mut (impl Read + Seek),
    offset: u64,
    end: u64,
) -> io::Result<Option<[u8; N]>> {
    if offset + N as u64 > end {
        return Ok(None);
    }
    let mut bytes = [0; N];
    file.seek(SeekFrom::Start(offset))?;
    file.read_exact(&mut bytes)?;
    Ok(Some(bytes))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn frames_lie_between_the_tags() {
        let audio = [0xff, 0xfb, 1, 2, 3, 4, 5, 6];
        let mut id3v2 = b"ID3\x04\0\0\0\0\0\x05".to_vec();
        id3v2.extend([0; 5]);
        let mut ape = b"APETAGEX\xd0\x07\0\0\x24\0\0\0\x01\0\0\0\0\0\0\x80\
            \0\0\0\0\0\0\0\0"
            .to_vec();
        ape.splice(0..0, [7; 32 + 4]);
        let mut id3v1 = b"TAG".to_vec();
        id3v1.resize(128, 0);

        for (before, after) in [
            (vec![], vec![]),
            (id3v2.clone(), vec![]),
            ([id3v2.clone(), id3v2.clone()].concat(), id3v1.clone()),
            (id3v2, [ape, id3v1].concat()),
        ] {
            let file = [&before[..], &audio, &after].concat();
            let size = file.len() as u64;
            let got = frames(&mut Cursor::new(file), size).unwrap();
            let start = before.len() as u64;
            assert_eq!(got, (start, start + audio.len() as u64));
        }
        assert!(frames(&mut Cursor::new(b"not audio"), 9).is_err());
    }
}
