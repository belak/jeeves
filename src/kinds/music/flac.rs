use std::fs::File;
use std::io::{self, Cursor, Read, Seek, SeekFrom};
use std::path::Path;
use std::process::Command;
use std::time::Duration;

use lofty::config::{ParseOptions, ParsingMode, WriteOptions};
use lofty::file::AudioFile;
use lofty::flac::FlacFile;
use lofty::ogg::OggPictureStorage;
use lofty::ogg::tag::VorbisComments;
use lofty::picture::{Picture, PictureInformation};
use symphonia::core::io::{MediaSource, ReadOnlySource};

use super::tags::Tags;
use super::{cover, digest, unreadable};
use crate::core::{ContentHash, Error, Result, Value};

/// Reads the tags and pictures, and the audio MD5 and length from the header.
pub fn read(
    path: &Path,
) -> Result<(Tags, Vec<Picture>, ContentHash, Duration)> {
    let flac = open(path, true)?;
    let mut tags = Tags::new();
    if let Some(comments) = flac.vorbis_comments() {
        for (name, value) in comments.items() {
            let values = tags.entry(name.to_ascii_uppercase()).or_default();
            values.push(value.to_owned());
        }
    }
    let length = flac.properties().duration();
    Ok((tags, stored(&flac), signature(&flac), length))
}

/// The audio MD5 from the header.
pub fn hash(path: &Path) -> Result<ContentHash> {
    Ok(signature(&open(path, false)?))
}

pub fn pictures(path: &Path) -> Result<Vec<Picture>> {
    Ok(stored(&open(path, true)?))
}

fn signature(flac: &FlacFile) -> ContentHash {
    let md5 = flac.properties().signature().to_be_bytes();
    ContentHash::digest("flac-md5", &md5)
}

/// Decodes the audio and checks it against the MD5 in the header.
pub fn verify(path: &Path) -> Result<()> {
    if open(path, false)?.properties().signature() == 0 {
        return Err(Error::Other(
            "has no audio MD5, so encode it again with `flac`".into(),
        ));
    }
    let out = Command::new("flac")
        .args(["--test", "--silent"])
        .arg(path)
        .output()
        .map_err(|e| Error::Other(format!("can't run flac: {e}")))?;
    if !out.status.success() {
        return Err(Error::Other("the audio is damaged".into()));
    }
    Ok(())
}

/// Replaces every tag, and every picture but the ones to keep.
pub fn write(
    path: &Path,
    tags: Tags,
    cover: Option<&Value>,
    keep: &[(String, Value)],
) -> Result<()> {
    let audio = frames(path)?;
    let mut flac = open(path, true)?;

    let mut comments = match flac.remove_vorbis_comments() {
        Some(comments) => comments,
        None => VorbisComments::new(),
    };
    comments.take_items().for_each(drop);
    for (name, values) in tags {
        for value in values {
            comments.push(name.clone(), value);
        }
    }
    let mut pictures = flac.remove_pictures();
    pictures.append(&mut comments.remove_pictures());
    let new = |picture: Picture| {
        // Players don't rely on the size, so not knowing it is fine.
        let info = PictureInformation::from_picture(&picture);
        (picture, info.unwrap_or_default())
    };
    let pictures = cover::arrange(pictures, |(p, _)| p, new, cover, keep)?;
    for (picture, info) in &pictures {
        flac.insert_picture(picture.clone(), Some(*info))
            .map_err(|e| Error::invalid(path, e))?;
    }
    flac.set_vorbis_comments(comments);
    flac.save_to_path(path, WriteOptions::default())
        .map_err(|e| Error::invalid(path, e))?;

    if frames(path)? != audio {
        return Err(Error::invalid(path, "writing tags changed the audio"));
    }
    if !self::pictures(path)?
        .iter()
        .eq(pictures.iter().map(|(p, _)| p))
    {
        return Err(Error::invalid(path, "writing tags changed a picture"));
    }
    Ok(())
}

/// Strict, since Lofty otherwise drops comments it can't read, and they have
/// to be shown before they are lost.
fn open(path: &Path, pictures: bool) -> Result<FlacFile> {
    let options = ParseOptions::new()
        .parsing_mode(ParsingMode::Strict)
        .implicit_conversions(false)
        .read_cover_art(pictures);
    let mut file = File::open(path).map_err(|e| Error::io(path, e))?;
    FlacFile::read_from(&mut file, options).map_err(|e| Error::invalid(path, e))
}

/// Every picture, whether in a block of its own or in the comments.
fn stored(flac: &FlacFile) -> Vec<Picture> {
    let comments = flac.vorbis_comments().map(|c| c.pictures());
    let stored = flac.pictures().iter().chain(comments.unwrap_or_default());
    stored.map(|(picture, _)| picture.clone()).collect()
}

/// The MD5 of the encoded audio.
fn frames(path: &Path) -> Result<Vec<u8>> {
    read_audio(path)
        .and_then(|(_, mut audio)| digest(&mut audio))
        .map_err(|e| Error::io(path, e))
}

/// The audio to decode, as a FLAC file without tags or pictures.
pub fn audio(path: &Path) -> Result<impl MediaSource> {
    let io = |e| Error::io(path, e);
    let (info, mut frames) = read_audio(path).map_err(io)?;
    // The number of samples is 36 bits long, and 0 if it isn't known.
    let unknown = info[13] & 15 == 0 && info[14..18] == [0; 4];
    let at = frames.stream_position().map_err(io)?;
    if unknown && at >= frames.metadata().map_err(io)?.len() {
        return Err(Error::Other("it has no audio".into()));
    }
    // Marked as the last block of metadata.
    let mut head = b"fLaC\x80\0\0\x22".to_vec();
    head.extend(info);
    Ok(ReadOnlySource::new(Cursor::new(head).chain(frames)))
}

/// The sample rate, channels, and bits per sample, in a form to compare.
pub fn shape(path: &Path) -> Result<String> {
    let (info, _) = read_audio(path).map_err(|e| Error::io(path, e))?;
    // They are 20, 3, and 5 bits, before the number of samples.
    let bits = u32::from_be_bytes([info[10], info[11], info[12], info[13]]);
    let (rate, channels) = (bits >> 12, (bits >> 9 & 7) + 1);
    let depth = (bits >> 4 & 31) + 1;
    Ok(format!("{rate}/{channels}/{depth}"))
}

/// Opens a file at the encoded audio, which is everything after the metadata.
/// Also returns the content of the first metadata block, which describes it.
fn read_audio(path: &Path) -> io::Result<([u8; 34], File)> {
    let mut file = File::open(path)?;
    let mut start = 0;
    let mut head = [0; 10];
    file.read_exact(&mut head)?;
    if head.starts_with(b"ID3") {
        start = 10 + super::syncsafe(&head[6..]);
    }
    file.seek(SeekFrom::Start(start))?;
    let mut head = [0; 4];
    file.read_exact(&mut head)?;
    if head != *b"fLaC" {
        return Err(unreadable("not a FLAC file"));
    }
    let mut info = None;
    loop {
        file.read_exact(&mut head)?;
        let mut size = u32::from_be_bytes([0, head[1], head[2], head[3]]);
        if info.is_none() {
            if head[0] & 0x7f != 0 || size != 34 {
                return Err(unreadable("the audio isn't described"));
            }
            let mut block = [0; 34];
            file.read_exact(&mut block)?;
            info = Some(block);
            size = 0;
        }
        file.seek(SeekFrom::Current(size.into()))?;
        if let Some(info) = info
            && head[0] & 0x80 != 0
        {
            return Ok((info, file));
        }
    }
}
