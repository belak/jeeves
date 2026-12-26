use std::fs::{self, File, OpenOptions};
use std::io::{self, BufReader, Cursor, Read, Seek, SeekFrom, Write};
use std::path::Path;
use std::process::{Command, Output};
use std::time::Duration;

use lofty::config::{ParseOptions, ParsingMode, WriteOptions};
use lofty::file::AudioFile;
use lofty::flac::FlacFile;
use lofty::ogg::OggPictureStorage;
use lofty::ogg::tag::VorbisComments;
use lofty::picture::{Picture, PictureInformation};
use md5::{Digest, Md5};
use symphonia::core::audio::{Audio, GenericAudioBufferRef};
use symphonia::core::codecs::audio::{AudioDecoder, AudioDecoderOptions};
use symphonia::core::formats::FormatReader;
use symphonia::core::io::ReadOnlySource;
use symphonia::default::codecs::FlacDecoder;
use symphonia::default::formats::FlacReader;

use super::gain::{options, other, stream, unusable};
use super::mp3::{self, Extra};
use super::program::{self, Input};
use super::tags::{self, Tags};
use super::{cover, digest, unreadable};
use crate::core::{ContentHash, Error, Hashed, Result, Value};
use crate::kinds::picture;

/// What a file holds, as read without decoding it.
pub struct Content {
    pub tags: Tags,
    /// An ID3v2 tag, which some programs put in front.
    pub extra: Extra,
    /// Tags that `write` keeps, whatever the file should have.
    pub needed: Vec<(String, String)>,
    pub pictures: Vec<Picture>,
    /// The audio MD5, if the header has it.
    pub hash: Option<ContentHash>,
    pub length: Duration,
}

/// The tag that says which speakers the channels are for, if they aren't the
/// usual ones for their number.
pub const MASK: &str = "WAVEFORMATEXTENSIBLE_CHANNEL_MASK";

/// Whether a file needs a tag to play correctly.
fn is_needed(name: &str) -> bool {
    name.eq_ignore_ascii_case(MASK)
}

pub fn read(path: &Path) -> Result<Content> {
    let flac = open(path, true)?;
    let mut tags = Tags::new();
    let mut needed = Vec::new();
    if let Some(comments) = flac.vorbis_comments() {
        for (name, value) in comments.items() {
            if is_needed(name) {
                needed.push((name.to_owned(), value.to_owned()));
                continue;
            }
            let values = tags.entry(name.to_ascii_uppercase()).or_default();
            values.push(value.to_owned());
        }
    }
    let mut extra = Extra::new();
    if let Some(id3) = flac.id3v2() {
        let (tags, data) = mp3::contents(id3);
        extra.extend(tags.into_iter().map(|(k, v)| (k, tags::any(v))));
        extra.extend(data);
        for picture in mp3::attached(id3) {
            let label = picture::describe(picture.data());
            extra.push(("picture".into(), Value::Text(label)));
        }
        for (name, _) in &mut extra {
            name.insert_str(0, "ID3v2 ");
        }
    }
    Ok(Content {
        tags,
        extra,
        needed,
        pictures: stored(&flac),
        hash: signature(&flac),
        length: flac.properties().duration(),
    })
}

/// The audio MD5 from the header. If the encoder left out that or the length,
/// both are calculated.
pub fn hash(path: &Path) -> Result<Hashed> {
    let signature = signature(&open(path, false)?);
    let (head, _) = read_audio(path).map_err(|e| Error::io(path, e))?;
    let maybe_cut = signature.is_none() && head.samples() == 0;
    if head.samples() > 0
        && let Some(hash) = signature
    {
        return Ok(hash.into());
    }
    let (hash, samples) = count(path).map_err(|e| match e {
        Error::Other(problem) => Error::invalid(path, problem),
        e => e,
    })?;
    let (rate, ..) = head.shape();
    Ok(Hashed {
        hash,
        length: Some(Duration::from_secs_f64(samples as f64 / f64::from(rate))),
        maybe_cut,
    })
}

/// Decodes the audio to get its hash and the number of samples.
fn count(path: &Path) -> Result<(ContentHash, u64)> {
    let mut count = 0;
    let hash = decode(path, |audio| {
        count += audio.frames() as u64;
        Ok(())
    })?;
    Ok((hash, count))
}

pub fn pictures(path: &Path) -> Result<Vec<Picture>> {
    Ok(stored(&open(path, true)?))
}

/// Pictures with what a FLAC says about their size.
pub type Pictures = Vec<(Picture, PictureInformation)>;

/// Like `pictures`, for `write`.
pub fn sized_pictures(path: &Path) -> Result<Pictures> {
    let mut flac = open(path, true)?;
    let mut pictures = flac.remove_pictures();
    if let Some(mut comments) = flac.remove_vorbis_comments() {
        pictures.append(&mut comments.remove_pictures());
    }
    Ok(pictures)
}

fn signature(flac: &FlacFile) -> Option<ContentHash> {
    let md5 = flac.properties().signature();
    (md5 != 0).then(|| ContentHash::digest(MD5, &md5.to_be_bytes()))
}

/// What the hash of audio is called.
pub const MD5: &str = "flac-md5";

/// Decodes the audio and checks it against the MD5 in the header, if any.
/// Returns what is wrong with the audio, if anything is.
pub fn verify(path: &Path) -> Result<Option<String>> {
    let mut flac = Command::new("flac");
    let out = run(flac.args(["--test", "--silent", "--"]).arg(path))?;
    let damaged = !out.status.success();
    Ok(damaged.then(|| "the audio is damaged".into()))
}

/// Runs `flac`, and fails if it didn't get to the end.
fn run(flac: &mut Command) -> Result<Output> {
    let out = flac.output();
    let out = out.map_err(|e| program::cannot_run("flac", e))?;
    match out.status.code() {
        Some(_) => Ok(out),
        None => Err(program::killed("flac", out.status)),
    }
}

/// Encodes the audio again at the best standard level.
pub fn recompress(from: &Path, to: &Path) -> Result<()> {
    let io = |e| Error::io(from, e);
    let (head, mut file) = read_audio(from).map_err(io)?;
    // `flac` only takes files that say how long they are.
    if head.samples() == 0 {
        state_length(from, &head)?;
    }
    // It doesn't take one with an ID3v2 tag in front, so it gets what comes
    // after that.
    file.seek(SeekFrom::Start(head.start)).map_err(io)?;
    let (.., depth) = head.shape();
    let mut flac = encoder(to, depth);
    let out = run(flac.args(["--", "-"]).stdin(file))?;
    match out.status.success() {
        true => Ok(()),
        false => {
            let problem = String::from_utf8_lossy(&out.stderr);
            Err(program::failed("flac", &problem))
        }
    }
}

/// `flac` at the best standard level, for samples of `depth` bits. The input
/// is still missing.
pub fn encoder(to: &Path, depth: u32) -> Command {
    let mut flac = Command::new("flac");
    // The level keeps to the FLAC Subset by itself. `--lax` allows a sample
    // rate that is outside of it.
    flac.args(["--silent", "-8", "--lax", "-o"]).arg(to);
    if depth == 32 {
        // `decode` can't read joined channels then.
        flac.arg("--no-mid-side");
    }
    flac
}

/// Runs `flac` on what `write` gives it.
pub fn encode(
    flac: &mut Command,
    write: impl FnOnce(&mut Input) -> Result<()> + Send,
) -> Result<()> {
    program::feed("flac", flac.args(["--", "-"]), write)?;
    Ok(())
}

/// Counts the samples of a file that doesn't say how many it has, and puts
/// that in its header.
fn state_length(path: &Path, head: &Head) -> Result<()> {
    let (_, count) = count(path)?;
    // It shares its first byte with the bit depth.
    let mut bytes = count.to_be_bytes();
    bytes[3] |= head.info[13];
    let write = || {
        let mut file = OpenOptions::new().write(true).open(path)?;
        // After the marker, the block's own header, and 13 bytes of it.
        file.seek(SeekFrom::Start(head.start + 4 + 4 + 13))?;
        file.write_all(&bytes[3..])
    };
    write().map_err(|e| Error::io(path, e))
}

/// Checks that a recompressed file holds the same audio, whose hash is `hash`,
/// and everything else that the original does.
pub fn check_same(from: &Path, hash: &ContentHash, to: &Path) -> Result<()> {
    let (old, old_head) = (read(from)?, head(from)?);
    let new = check_audio(to, old_head.shape(), old_head.samples(), hash)?;
    let new_head = head(to)?;
    for (what, same) in [
        ("tags", old.tags == new.tags && old.needed == new.needed),
        ("pictures", old.pictures == new.pictures),
        ("other metadata", old_head.blocks == new_head.blocks),
    ] {
        if !same {
            return Err(changed(what));
        }
    }
    Ok(())
}

/// Checks that a file that `flac` made holds this audio, and returns what else
/// it holds.
pub fn check_audio(
    path: &Path,
    shape: Shape,
    samples: u64,
    hash: &ContentHash,
) -> Result<Content> {
    let decoded = decode(path, |_| Ok(())).map_err(unusable_result)?;
    let made = read(path).map_err(unusable_result)?;
    let head = head(path)?;
    for (what, same) in [
        ("format of the audio", head.shape() == shape),
        ("length", head.samples() == samples),
        (
            "audio",
            decoded == *hash && made.hash.as_ref() == Some(hash),
        ),
    ] {
        if !same {
            return Err(changed(what));
        }
    }
    Ok(made)
}

pub fn changed(what: &str) -> Error {
    other(format!("`flac` changed the {what}"))
}

fn unusable_result(e: impl ToString) -> Error {
    let e = e.to_string();
    other(format!("what `flac` made can't be used: {e}"))
}

/// The highest sample rate that `symphonia` takes. FLAC allows 1,048,575 Hz.
pub const MAX_RATE: u32 = 655_350;

/// Decodes the audio, and returns the hash of its samples. Any damage is an
/// error, since FLAC has checksums to find it.
pub fn decode(
    path: &Path,
    mut each: impl FnMut(&GenericAudioBufferRef) -> Result<()>,
) -> Result<ContentHash> {
    let io = |e| Error::io(path, e);
    let (head, mut frames) = read_audio(path).map_err(io)?;
    let (rate, _, depth) = head.shape();
    if rate > MAX_RATE {
        return Err(other(format!(
            "its sample rate is {rate} Hz, but only {MAX_RATE} Hz or less can \
             be read"
        )));
    }
    let expected = head.samples();
    let size = rest(&mut frames).map_err(io)?;
    if expected == 0 && size == 0 {
        return Err(other("it has no audio"));
    }
    // Leaves out the other metadata. This block is marked as the last one.
    let mut start = b"fLaC\x80\0\0\x22".to_vec();
    start.extend(head.info);
    let audio = ReadOnlySource::new(Cursor::new(start).chain(frames));

    let damaged = |e| unusable(e, "the audio is damaged");
    let mut reader =
        FlacReader::try_new(stream(audio), options()).map_err(damaged)?;
    let track = &reader.tracks()[0];
    let params = track.codec_params.as_ref().and_then(|p| p.audio());
    let params = params.ok_or_else(|| other("not audio"))?;
    let mut decoder =
        FlacDecoder::try_new(params, &AudioDecoderOptions::default())
            .map_err(other)?;

    let stated = &head.info[18..];
    let unchecked = expected == 0 && stated == [0; 16];
    let mut md5 = Md5::new();
    let mut samples = Vec::new();
    let (mut count, mut used) = (0, 0);
    while let Some(packet) = reader.next_packet().map_err(damaged)? {
        // The difference between two channels has 33 bits then, which the
        // decoder gets wrong. The frame's header says whether it is there.
        if depth == 32 && packet.data.get(3).is_some_and(|b| b >> 4 >= 8) {
            return Err(other(
                "32-bit audio with joined channels can't be read yet, so \
                 encode it again with `flac --no-mid-side`",
            ));
        }
        // Then only the numbers of the frames show that one is missing, or
        // that another stream follows.
        if unchecked && packet.pts.get() != count as i64 {
            return Err(other("the audio is damaged"));
        }
        used += packet.data.len() as u64;
        let audio = decoder.decode(&packet).map_err(damaged)?;
        count += audio.frames() as u64;
        let GenericAudioBufferRef::S32(buffer) = &audio else {
            return Err(other("unexpected type of samples"));
        };
        // The decoder scales samples to 32 bits. The MD5 is of whole bytes,
        // with the channels taking turns.
        let size = depth.div_ceil(8) as usize;
        let channels = buffer.num_planes();
        samples.resize(audio.frames() * channels * size, 0);
        for (i, plane) in buffer.iter_planes().enumerate() {
            let to = samples.chunks_exact_mut(size).skip(i).step_by(channels);
            for (to, sample) in to.zip(plane) {
                to.copy_from_slice(&packed(*sample, depth)[..size]);
            }
        }
        md5.update(&samples);
        each(&audio)?;
    }
    let md5 = md5.finalize();
    // The reader leaves out a last frame that is cut.
    if unchecked && used != size
        || expected != 0 && expected != count
        || stated != [0; 16] && *stated != md5[..]
    {
        return Err(other("the audio is damaged"));
    }
    Ok(ContentHash::digest(MD5, &md5))
}

/// A sample that was scaled to 32 bits, as the MD5 needs it. Only the bytes that
/// `depth` bits take count.
fn packed(sample: i32, depth: u32) -> [u8; 4] {
    (sample >> (32 - depth)).to_le_bytes()
}

/// Adds a sample that was scaled to 32 bits to what the MD5 is of.
pub fn pack(sample: i32, depth: u32, out: &mut Vec<u8>) {
    let size = depth.div_ceil(8) as usize;
    out.extend_from_slice(&packed(sample, depth)[..size]);
}

/// The pictures that a FLAC has room for.
pub fn fitting(mut pictures: Vec<Picture>) -> Vec<Picture> {
    pictures.retain(|picture| size(picture) <= picture::MAX_SIZE);
    pictures
}

/// How many bytes a picture takes, with its description.
pub fn size(picture: &Picture) -> usize {
    picture.data().len() + picture.description().unwrap_or_default().len()
}

/// Adds pictures to a file that `encode` made.
pub fn embed(path: &Path, pictures: Vec<Picture>) -> Result<()> {
    let mut flac = open(path, true)?;
    for picture in pictures {
        let info = PictureInformation::from_picture(&picture);
        flac.insert_picture(picture, Some(info.unwrap_or_default()))
            .map_err(other)?;
    }
    flac.save_to_path(path, WriteOptions::default())
        .map_err(other)
}

/// Replaces every tag that isn't needed to play the file, and every picture but
/// the ones of `old` to keep.
pub fn write(
    path: &Path,
    tags: Tags,
    old: Pictures,
    cover: Option<&Value>,
    keep: &[(String, Value)],
) -> Result<()> {
    let audio = frames(path)?;
    remove_id3v2(path).map_err(|e| Error::io(path, e))?;
    let mut flac = open(path, true)?;

    let mut comments = match flac.remove_vorbis_comments() {
        Some(comments) => comments,
        None => VorbisComments::new(),
    };
    let items: Vec<_> = comments.take_items().collect();
    for (name, value) in items.into_iter().filter(|(name, _)| is_needed(name)) {
        comments.push(name, value);
    }
    for (name, values) in tags {
        for value in values {
            comments.push(name.clone(), value);
        }
    }
    flac.remove_pictures();
    comments.remove_pictures();
    let new = |picture: Picture| {
        // Players don't rely on the size, so not knowing it is fine.
        let info = PictureInformation::from_picture(&picture);
        (picture, info.unwrap_or_default())
    };
    let pictures = cover::arrange(old, |(p, _)| p, new, cover, keep)?;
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

/// Lofty would leave it in front.
fn remove_id3v2(path: &Path) -> io::Result<()> {
    let (head, mut file) = read_audio(path)?;
    if head.start > 0 {
        file.seek(SeekFrom::Start(head.start))?;
        let mut content = Vec::new();
        file.read_to_end(&mut content)?;
        fs::write(path, content)?;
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
    let file = File::open(path).map_err(|e| Error::io(path, e))?;
    // Lofty looks for an ID3v2 tag byte by byte.
    let mut file = BufReader::new(file);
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

/// The sample rate, channels, and bits per sample.
pub type Shape = (u32, u32, u32);

pub fn shape(path: &Path) -> Result<Shape> {
    Ok(head(path)?.shape())
}

/// The same, with the number of samples in each channel, which is 0 if it isn't
/// known.
pub fn length(path: &Path) -> Result<(Shape, u64)> {
    let head = head(path)?;
    Ok((head.shape(), head.samples()))
}

/// How many bytes the encoded audio has.
pub fn audio_size(path: &Path) -> Result<u64> {
    let size = || rest(&mut read_audio(path)?.1);
    size().map_err(|e| Error::io(path, e))
}

fn head(path: &Path) -> Result<Head> {
    let (head, _) = read_audio(path).map_err(|e| Error::io(path, e))?;
    Ok(head)
}

/// The metadata in front of the audio.
struct Head {
    /// Where the FLAC starts, which is after any ID3v2 tag.
    start: u64,
    /// The block that describes the audio.
    info: [u8; 34],
    /// The type and content of the blocks that nothing else here reads, such
    /// as cue sheets. Padding and seek tables are left out.
    blocks: Vec<(u8, Vec<u8>)>,
}

impl Head {
    fn shape(&self) -> Shape {
        let bits = self.info[10..14].try_into().expect("it is 4 bytes");
        // They are 20, 3, and 5 bits, before the number of samples.
        let bits = u32::from_be_bytes(bits);
        (bits >> 12, (bits >> 9 & 7) + 1, (bits >> 4 & 31) + 1)
    }

    /// The number of samples in each channel, which is 0 if it isn't known.
    fn samples(&self) -> u64 {
        let bytes = self.info[13..18].iter();
        bytes.fold(0, |n, b| n << 8 | u64::from(*b)) & 0xf_ffff_ffff
    }
}

/// Opens a file at the encoded audio, which is everything after the metadata.
fn read_audio(path: &Path) -> io::Result<(Head, File)> {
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
    let mut blocks = Vec::new();
    loop {
        file.read_exact(&mut head)?;
        let size = u32::from_be_bytes([0, head[1], head[2], head[3]]);
        let ty = head[0] & 0x7f;
        if info.is_none() {
            if ty != 0 || size != 34 {
                return Err(unreadable("the audio isn't described"));
            }
            let mut block = [0; 34];
            file.read_exact(&mut block)?;
            info = Some(block);
        } else if matches!(ty, PADDING | SEEK_TABLE | COMMENTS | PICTURE) {
            file.seek(SeekFrom::Current(size.into()))?;
        } else {
            let mut block = vec![0; size as usize];
            file.read_exact(&mut block)?;
            blocks.push((ty, block));
        }
        if let Some(info) = info
            && head[0] & 0x80 != 0
        {
            let head = Head {
                start,
                info,
                blocks,
            };
            return Ok((head, file));
        }
    }
}

const PADDING: u8 = 1;
const SEEK_TABLE: u8 = 3;
const COMMENTS: u8 = 4;
const PICTURE: u8 = 6;

/// How much of a file is left to read.
fn rest(file: &mut File) -> io::Result<u64> {
    let at = file.stream_position()?;
    Ok(file.metadata()?.len().saturating_sub(at))
}
