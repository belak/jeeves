//! WAV and AIFF files, which an import converts to FLAC.

use std::collections::{BTreeMap, BTreeSet};
use std::fs::File;
use std::io::{self, Cursor, ErrorKind, Read, Seek, SeekFrom, Write};
use std::path::Path;
use std::time::Duration;

use lofty::config::{
    GlobalOptions, ParseOptions, ParsingMode, apply_global_options,
};
use lofty::file::AudioFile;
use lofty::iff::wav::WavFile;
use lofty::picture::Picture;
use md5::{Digest, Md5};

use super::flac::{self, MAX_RATE, Shape};
use super::gain::other;
use super::mp3::{self, DATA, Extra, at};
use super::syncsafe;
use super::tags::{self, Tags};
use crate::core::{ContentHash, Error, Hashed, Result, Value};

/// The tags that the texts in a file hold, by the names of their chunks. Those
/// of a WAV are in a list of their own.
const WAV_TEXT: &[(&[u8; 4], &str)] = &[
    (b"IART", "ARTIST"),
    (b"ICMT", "COMMENT"),
    (b"ICRD", "DATE"),
    (b"IGNR", "GENRE"),
    (b"IMUS", "COMPOSER"),
    (b"INAM", "TITLE"),
    (b"IPRD", "ALBUM"),
    (b"IPRT", "TRACKNUMBER"),
    (b"ITRK", "TRACKNUMBER"),
];
const AIFF_TEXT: &[(&[u8; 4], &str)] = &[
    (b"ANNO", "COMMENT"),
    (b"AUTH", "ARTIST"),
    (b"NAME", "TITLE"),
    (b"(c) ", "COPYRIGHT"),
];

/// Chunks that hold nothing to keep: they describe the audio or are padding.
const IGNORED: &[&[u8; 4]] = &[
    b"fmt ", b"data", b"fact", b"ds64", b"COMM", b"SSND", b"FVER", b"JUNK",
    b"junk", b"PAD ", b"FLLR", b"filr",
];

/// Other chunks that often follow the audio.
const OTHERS: &[&[u8; 4]] = &[
    b"LIST", b"ID3 ", b"id3 ", b"bext", b"cue ", b"smpl", b"inst", b"iXML",
    b"axml", b"chna", b"cart", b"acid", b"DISP", b"PEAK", b"LGWV", b"umid",
    b"_PMX", b"afsp", b"MARK", b"INST", b"COMT", b"MIDI", b"AESD", b"APPL",
];

/// The largest part that is read into memory. An ID3v2 tag can hold several
/// pictures.
const MAX_PART: u64 = 64 << 20;

/// What a file holds besides audio.
pub struct Content {
    pub tags: Tags,
    /// Everything that isn't a tag or a picture, by name.
    pub extra: Extra,
    pub pictures: Vec<Picture>,
    pub length: Duration,
    /// What could be wrong with the audio.
    pub warnings: Vec<String>,
}

pub fn read(path: &Path) -> Result<Content> {
    Pcm::open(path).and_then(Pcm::content).map_err(named(path))
}

pub fn pictures(path: &Path) -> Result<Vec<Picture>> {
    Ok(read(path)?.pictures)
}

/// Reads all of the audio, and returns the hash that it has as a FLAC.
pub fn hash(path: &Path) -> Result<Hashed> {
    let hash = |mut pcm: Pcm| {
        let mut md5 = Md5::new();
        let mut bytes = Vec::new();
        let depth = pcm.depth;
        pcm.samples(|samples| {
            bytes.clear();
            for sample in samples {
                flac::pack(*sample, depth, &mut bytes);
            }
            md5.update(&bytes);
            Ok(())
        })?;
        Ok(Hashed {
            hash: ContentHash::digest(flac::MD5, &md5.finalize()),
            length: Some(pcm.length()),
            maybe_cut: pcm.open_ended,
        })
    };
    Pcm::open(path).and_then(hash).map_err(named(path))
}

/// Encodes the audio as a FLAC that holds no tags, except for one that is
/// needed to play it. The pictures are kept, since they can't be written from
/// what is known of them later.
pub fn convert(from: &Path, to: &Path) -> Result<()> {
    let mut pcm = Pcm::open(from)?;
    let mut encoder = flac::encoder(to, pcm.depth);
    if let Some(mask) = pcm.mask_tag() {
        encoder.arg(format!("--tag={}={mask}", flac::MASK));
    }
    flac::encode(&mut encoder, |out| {
        out.write_all(&pcm.header()).map_err(stopped)?;
        let size = pcm.depth.div_ceil(8) as usize;
        let mut bytes = Vec::new();
        pcm.samples(|samples| {
            bytes.clear();
            for sample in samples {
                // Samples of one byte have no sign in a WAV.
                let sign = if size == 1 { i32::MIN } else { 0 };
                let sample = (sample ^ sign).to_le_bytes();
                bytes.extend_from_slice(&sample[4 - size..]);
            }
            out.write_all(&bytes).map_err(stopped)
        })
    })?;
    let pictures = flac::fitting(pictures(from)?);
    match pictures.is_empty() {
        true => Ok(()),
        false => flac::embed(to, pictures),
    }
}

fn stopped(e: io::Error) -> Error {
    match e.kind() {
        ErrorKind::BrokenPipe => {
            other("`flac` stopped before the end of the audio")
        }
        _ => other(e),
    }
}

/// Checks that a FLAC holds the audio of a file, whose hash is `hash`, and its
/// pictures.
pub fn check_converted(
    from: &Path,
    hash: &ContentHash,
    to: &Path,
) -> Result<()> {
    let pcm = Pcm::open(from)?;
    let mask = pcm.mask_tag().map(|mask| (flac::MASK.to_owned(), mask));
    let made = flac::check_audio(to, pcm.shape(), pcm.frames, hash)?;
    let described = |pictures: Vec<Picture>| -> Vec<_> {
        let all = pictures.into_iter();
        all.map(|p| (p.pic_type(), p.into_data())).collect()
    };
    let pictures = flac::fitting(pictures(from)?);
    for (what, same) in [
        ("speakers", made.needed == Vec::from_iter(mask)),
        ("pictures", described(made.pictures) == described(pictures)),
    ] {
        if !same {
            return Err(flac::changed(what));
        }
    }
    Ok(())
}

/// Puts the name of the file in an error that doesn't have it.
fn named(path: &Path) -> impl Fn(Error) -> Error {
    move |e| match e {
        Error::Other(problem) => Error::invalid(path, problem),
        e => e,
    }
}

/// An open file, and what its header says about the audio.
pub struct Pcm {
    file: File,
    rate: u32,
    channels: u32,
    /// How many bits of each sample count. They are the highest ones.
    depth: u32,
    /// How many bytes each sample takes.
    size: usize,
    big_endian: bool,
    unsigned: bool,
    /// Which speakers the channels are for, if the file says so.
    mask: Option<u32>,
    /// Where the audio starts.
    start: u64,
    /// The number of samples in each channel.
    frames: u64,
    /// Whether the header leaves out how much audio there is, as programs do
    /// that can't go back to fill it in. Then it is all that follows.
    open_ended: bool,
    layout: Layout,
}

impl Pcm {
    pub fn open(path: &Path) -> Result<Self> {
        let io = |e| Error::io(path, e);
        let mut file = File::open(path).map_err(io)?;
        let layout = Layout::read(&mut file)?;
        let format = match layout.aiff {
            true => Format::of_aiff(&mut file, &layout)?,
            false => Format::of_wav(&mut file, &layout)?,
        };
        let (depth, size) = (format.depth, format.size);
        if !(4..=32).contains(&depth) || size > 4 {
            return Err(other(format!(
                "its samples have {depth} bits, but FLAC can only hold 4 to 32"
            )));
        }
        if !(1..=8).contains(&format.channels) {
            return Err(other(format!(
                "it has {} channels, but FLAC can only hold 1 to 8",
                format.channels
            )));
        }
        if !(1..=MAX_RATE).contains(&format.rate) {
            return Err(other(format!(
                "its sample rate is {} Hz, but only 1 to {MAX_RATE} Hz can be \
                 converted",
                format.rate
            )));
        }

        let Chunk {
            mut start,
            size: mut length,
            ..
        } = layout.audio;
        if layout.aiff {
            // It starts with how much to skip, and the size of its blocks.
            let skip = at::<4>(&mut file, start, start + length);
            let skip = skip.map_err(io)?.map_or(0, u32::from_be_bytes);
            let skip = u64::from(skip) + 8;
            start += skip;
            length = length.checked_sub(skip).ok_or_else(|| {
                other("it is cut short, or its header is damaged")
            })?;
        }
        let frame = u64::from(format.channels) * size as u64;
        let mut open_ended = layout.open_ended;
        let stated = format.frames.or(layout.frames);
        let stated = stated.filter(|stated| !(open_ended && *stated == 0));
        // Some programs count the padding after the audio as part of it.
        if let Some(audio) = stated.and_then(|n| n.checked_mul(frame))
            && audio % 2 == 1
            && length == audio + 1
            && at(&mut file, start + audio, start + length).map_err(io)?
                == Some([0])
        {
            length = audio;
        }
        let frames = length / frame;
        if let Some(stated) = stated {
            if stated > frames {
                return Err(other(format!(
                    "it is cut short: its header says that it has {stated} \
                     samples, but there are only {frames}"
                )));
            }
            if stated < frames {
                return Err(other(format!(
                    "its header says that it has {stated} samples, but there \
                     are {frames}"
                )));
            }
            open_ended = false;
        }
        if open_ended
            && ends_in_chunks(&mut file, start, start + length, layout.aiff)?
        {
            return Err(other(
                "its header doesn't say where the audio ends, and other data \
                 follows it",
            ));
        }
        if length % frame != 0 {
            return Err(other("its audio ends inside a sample"));
        }
        if frames == 0 {
            return Err(other("it has no audio"));
        }
        Ok(Pcm {
            file,
            rate: format.rate,
            channels: format.channels,
            depth,
            size,
            big_endian: format.big_endian,
            unsigned: format.unsigned,
            mask: format.mask,
            start,
            frames,
            open_ended,
            layout,
        })
    }

    /// The sample rate, channels, and bits per sample.
    pub fn shape(&self) -> Shape {
        (self.rate, self.channels, self.depth)
    }

    fn length(&self) -> Duration {
        Duration::from_secs_f64(self.frames as f64 / f64::from(self.rate))
    }

    /// The tag that says which speakers the channels are for. It is left out
    /// for ordinary mono and stereo, and if the file doesn't say.
    fn mask_tag(&self) -> Option<String> {
        let mask = self.mask?;
        match (self.channels, mask) {
            (1, 0 | 0x4) | (2, 0 | 0x3) => None,
            _ => Some(format!("0x{mask:04X}")),
        }
    }

    /// Reads the audio in blocks, with the channels taking turns. Samples are
    /// scaled to 32 bits.
    pub fn samples(
        &mut self,
        mut each: impl FnMut(&[i32]) -> Result<()>,
    ) -> Result<()> {
        self.file.seek(SeekFrom::Start(self.start)).map_err(other)?;
        let frame = self.channels as usize * self.size;
        let mut left = self.frames;
        let mut bytes = Vec::new();
        let mut samples = Vec::new();
        let unused = u32::MAX.checked_shr(self.depth).unwrap_or(0) as i32;
        while left > 0 {
            let frames = left.min(1 << 14);
            left -= frames;
            bytes.resize(frames as usize * frame, 0);
            self.file.read_exact(&mut bytes).map_err(other)?;
            samples.clear();
            samples.extend(bytes.chunks_exact(self.size).map(|bytes| {
                let mut whole = [0; 4];
                let sample = if self.big_endian {
                    whole[..self.size].copy_from_slice(bytes);
                    i32::from_be_bytes(whole)
                } else {
                    whole[4 - self.size..].copy_from_slice(bytes);
                    i32::from_le_bytes(whole)
                };
                if self.unsigned {
                    sample ^ i32::MIN
                } else {
                    sample
                }
            }));
            if samples.iter().any(|sample| sample & unused != 0) {
                return Err(other(format!(
                    "its samples use more than the {} bits that its header \
                     says",
                    self.depth
                )));
            }
            each(&samples)?;
        }
        Ok(())
    }

    /// The start of a WAV with the same audio, for `flac`. It has 64-bit
    /// sizes, so the length doesn't matter. It doesn't say which speakers the
    /// channels are for, since `flac` would add a tag even for stereo.
    fn header(&self) -> Vec<u8> {
        let size = self.depth.div_ceil(8);
        let frame = self.channels * size;
        let audio = self.frames * u64::from(frame);
        let mut out = b"RF64\xff\xff\xff\xffWAVEds64\x1c\0\0\0".to_vec();
        // Everything after the first 8 bytes.
        out.extend((audio + 4 + 36 + 48 + 8).to_le_bytes());
        out.extend(audio.to_le_bytes());
        out.extend(self.frames.to_le_bytes());
        out.extend([0; 4]);
        out.extend(b"fmt \x28\0\0\0\xfe\xff");
        out.extend((self.channels as u16).to_le_bytes());
        out.extend(self.rate.to_le_bytes());
        out.extend(self.rate.saturating_mul(frame).to_le_bytes());
        out.extend((frame as u16).to_le_bytes());
        out.extend((size as u16 * 8).to_le_bytes());
        out.extend(22_u16.to_le_bytes());
        out.extend((self.depth as u16).to_le_bytes());
        out.extend([0; 4]);
        out.extend(1_u16.to_le_bytes());
        out.extend(GUID);
        out.extend(b"data\xff\xff\xff\xff");
        out
    }

    fn content(mut self) -> Result<Content> {
        let mut out = Content {
            tags: Tags::new(),
            extra: Extra::new(),
            pictures: Vec::new(),
            length: self.length(),
            warnings: Vec::new(),
        };
        let frame = u64::from(self.channels) * self.size as u64;
        let (file, layout) = (&mut self.file, &self.layout);
        let (format, text) = match layout.aiff {
            true => ("AIFF", AIFF_TEXT),
            false => ("WAV", WAV_TEXT),
        };
        let mut texts = Texts::default();
        let mut id3s = Vec::new();
        for chunk in &layout.chunks {
            let id = &chunk.id;
            let label = id.escape_ascii().to_string();
            let mut name = format!("{format} {}", label.trim_end());
            if IGNORED.contains(&id) {
                continue;
            }
            if id.eq_ignore_ascii_case(b"ID3 ") {
                id3s.push(chunk.content(file)?);
                continue;
            }
            if layout.aiff && text.iter().any(|(known, _)| *known == id) {
                texts.add(text, "AIFF", id, &chunk.content(file)?);
                continue;
            }
            if layout.aiff
                && id == b"COMT"
                && let Some(comments) = comments(&chunk.content(file)?)
            {
                for comment in comments {
                    texts.add(text, "AIFF", b"ANNO", comment);
                }
                continue;
            }
            if id == b"LIST"
                && let Some(ty) = chunk.head::<4>(file)?
            {
                if ty == *b"INFO" {
                    let end = chunk.start + chunk.size;
                    let mut at = chunk.start + 4;
                    while let Some((item, next)) =
                        Chunk::next(file, at, end, false)?
                    {
                        let content = item.content(file)?;
                        texts.add(text, "INFO", &item.id, &content);
                        at = next;
                    }
                    if at == end {
                        continue;
                    }
                }
                name = format!("{name} {}", ty.escape_ascii());
            }
            out.extra.push((name, Value::Text(DATA.into())));
        }
        if layout.rest > 0 {
            let size = Value::Text(format!("({} bytes)", layout.rest));
            out.extra.push((format!("{format} data at the end"), size));
            let last = layout.chunks.last();
            let after_audio = last.is_some_and(|c| c.id == layout.audio.id);
            if after_audio && layout.rest >= frame {
                out.warnings.push(
                    "it may hold more audio than its header says, which would \
                     be lost"
                        .into(),
                );
            }
        }

        // ID3v2 tags hold more, so they come first.
        for id3 in id3s {
            let id3 = wrapped(&id3)?;
            let Some(id3) = id3.id3v2() else {
                continue;
            };
            let (tags, mut extra) = mp3::contents(id3);
            for (name, values) in tags {
                let label = format!("ID3v2 {name}");
                add(&mut out, label, name, values);
            }
            out.extra.append(&mut extra);
            out.pictures.append(&mut mp3::attached(id3));
        }
        for (name, (label, values)) in texts.tags {
            add(&mut out, label, name, values);
        }
        out.extra.append(&mut texts.extra);
        Ok(out)
    }
}

/// Adds a tag, or what is lost of it if the file has another one of the same
/// name.
fn add(out: &mut Content, label: String, name: String, values: Vec<String>) {
    match out.tags.get(&name) {
        None => {
            out.tags.insert(name, values);
        }
        Some(have) if *have == values => {}
        Some(_) => out.extra.push((label, tags::any(values))),
    }
}

/// The texts outside of an ID3v2 tag.
#[derive(Default)]
struct Texts {
    /// By name, with what to call each if it is lost.
    tags: BTreeMap<String, (String, Vec<String>)>,
    extra: Extra,
}

impl Texts {
    fn add(
        &mut self,
        known: &[(&[u8; 4], &str)],
        from: &str,
        id: &[u8; 4],
        text: &[u8],
    ) {
        // A NUL ends it, and what follows can be anything.
        let text = text.split(|b| *b == 0).next().unwrap_or_default();
        // There is no rule for the encoding.
        let text = match std::str::from_utf8(text) {
            Ok(text) => text.to_owned(),
            Err(_) => text.iter().map(|b| char::from(*b)).collect(),
        };
        let text = text.trim_end_matches(' ').to_owned();
        if text.is_empty() {
            return;
        }
        let label = format!("{from} {}", id.escape_ascii());
        let label = label.trim_end().to_owned();
        match known.iter().find(|(known, _)| *known == id) {
            Some((_, name)) => {
                let new = || (label, Vec::new());
                let entry = self.tags.entry((*name).into());
                let (_, values) = entry.or_insert_with(new);
                if !values.contains(&text) {
                    values.push(text);
                }
            }
            None => self.extra.push((label, Value::Text(text))),
        }
    }
}

/// The texts in the comments of an AIFF, if they can be read.
fn comments(mut content: &[u8]) -> Option<Vec<&[u8]>> {
    let count = *content.split_off(..2)?.first_chunk()?;
    let count = usize::from(u16::from_be_bytes(count));
    let mut out = Vec::new();
    while out.len() < count {
        // The time and a marker come before the size.
        let head = content.split_off(..8)?;
        let size = usize::from(u16::from_be_bytes([head[6], head[7]]));
        out.push(content.split_off(..size)?);
        // The last one can lack the padding.
        if size % 2 != 0 && content.split_off(..1).is_none() {
            return (out.len() == count).then_some(out);
        }
    }
    Some(out)
}

/// Reads an ID3v2 tag by putting it in a file of its own, since Lofty is too
/// strict about the rest of real ones.
fn wrapped(id3: &[u8]) -> Result<WavFile> {
    // Lofty would leave out what is missing.
    let stated = id3.get(6..10).map(syncsafe);
    if stated.is_none_or(|size| size + 10 > id3.len() as u64) {
        return Err(other("its ID3v2 tag is cut short"));
    }
    let size = |size: usize| (size as u32).to_le_bytes();
    let padding = id3.len() % 2;
    let mut wav = b"RIFF".to_vec();
    wav.extend(size(id3.len() + padding + 12));
    wav.extend(b"WAVEid3 ");
    wav.extend(size(id3.len()));
    wav.extend(id3);
    wav.resize(wav.len() + padding, 0);
    let options = ParseOptions::new()
        .parsing_mode(ParsingMode::Strict)
        .read_properties(false);
    // By default, Lofty refuses frames over 16 MiB. This is for all that it
    // does on this thread, so it is only changed for now.
    let limit = MAX_PART as usize;
    apply_global_options(GlobalOptions::new().allocation_limit(limit));
    let read = WavFile::read_from(&mut Cursor::new(wav), options);
    apply_global_options(GlobalOptions::new());
    read.map_err(|e| other(format!("its ID3v2 tag can't be read: {e}")))
}

/// A named part of a file.
struct Chunk {
    id: [u8; 4],
    start: u64,
    size: u64,
}

impl Chunk {
    /// Reads the name and size at `at`, if they can be ones. The size can be
    /// more than there is.
    fn head_at(
        file: &mut File,
        at_: u64,
        end: u64,
        big_endian: bool,
    ) -> Result<Option<Self>> {
        let Some(head) = at::<8>(file, at_, end).map_err(other)? else {
            return Ok(None);
        };
        let (id, size) = head.split_at(4);
        let id: [u8; 4] = id.try_into().expect("it is 4 bytes");
        let size: [u8; 4] = size.try_into().expect("it is 4 bytes");
        let size = match big_endian {
            true => u32::from_be_bytes(size),
            false => u32::from_le_bytes(size),
        };
        Ok(is_name(&id).then_some(Chunk {
            id,
            start: at_ + 8,
            size: size.into(),
        }))
    }

    /// The chunk at `at`, and where the next one starts. `None` if there is no
    /// whole one.
    fn next(
        file: &mut File,
        at: u64,
        end: u64,
        big_endian: bool,
    ) -> Result<Option<(Self, u64)>> {
        let chunk = Self::head_at(file, at, end, big_endian)?;
        let Some(chunk) = chunk.filter(|c| c.start + c.size <= end) else {
            return Ok(None);
        };
        let next = chunk.after(file, end)?;
        Ok(Some((chunk, next)))
    }

    /// Where the next chunk starts. That is at an even offset, but some
    /// programs forget it.
    fn after(&self, file: &mut File, end: u64) -> Result<u64> {
        let next = self.start + self.size;
        if self.size.is_multiple_of(2) || next == end {
            return Ok(next);
        }
        let unpadded = at::<4>(file, next, end).map_err(other)?;
        match unpadded.is_some_and(|id| is_name(&id)) {
            true => Ok(next),
            false => Ok(next + 1),
        }
    }

    fn head<const N: usize>(&self, file: &mut File) -> Result<Option<[u8; N]>> {
        at(file, self.start, self.start + self.size).map_err(other)
    }

    fn content(&self, file: &mut File) -> Result<Vec<u8>> {
        if self.size > MAX_PART {
            return Err(other(format!(
                "its {} part has {} bytes, but only {MAX_PART} can be read",
                self.id.escape_ascii().to_string().trim_end(),
                self.size
            )));
        }
        let mut content = Vec::new();
        file.seek(SeekFrom::Start(self.start))
            .and_then(|_| file.take(self.size).read_to_end(&mut content))
            .map_err(other)?;
        Ok(content)
    }
}

fn is_name(id: &[u8; 4]) -> bool {
    id.iter().all(|b| (b' '..=b'~').contains(b)) && id[0] != b' '
}

/// Where everything in a file is.
struct Layout {
    aiff: bool,
    /// Whether an AIFF can be compressed, and says how.
    aifc: bool,
    chunks: Vec<Chunk>,
    audio: Chunk,
    /// Whether the size of the audio isn't in the file.
    open_ended: bool,
    /// The number of samples in each channel, if the 64-bit sizes say it.
    frames: Option<u64>,
    /// How many bytes at the end aren't in a chunk.
    rest: u64,
}

/// What stands for a size that isn't known, or is in another place.
const NO_SIZE: u64 = 0xffff_ffff;

impl Layout {
    fn read(file: &mut File) -> Result<Self> {
        let end = file.metadata().map_err(other)?.len();
        let head = at::<12>(file, 0, end).map_err(other)?.unwrap_or_default();
        let (aiff, large) = match (&head[..4], &head[8..]) {
            (b"RIFF", b"WAVE") => (false, false),
            (b"RF64" | b"BW64", b"WAVE") => (false, true),
            (b"FORM", b"AIFF" | b"AIFC") => (true, false),
            _ => return Err(other("not a WAV or AIFF file")),
        };
        let audio_id = if aiff { b"SSND" } else { b"data" };

        let mut chunks = Vec::new();
        let mut audio: Option<Chunk> = None;
        let mut open_ended = false;
        let (mut large_size, mut frames) = (None, None);
        let mut next = 12;
        while let Some(mut chunk) = Chunk::head_at(file, next, end, aiff)? {
            let there = end - chunk.start;
            if chunk.id == *audio_id {
                if audio.is_some() {
                    return Err(other("it has more than one part with audio"));
                }
                let mut unknown = chunk.size == NO_SIZE;
                if let Some(size) = large_size
                    && unknown
                {
                    chunk.size = size;
                    unknown = size == u64::MAX;
                }
                if unknown
                    || chunk.size == 0
                        && !is_chunks(file, chunk.start, end, aiff)?
                {
                    open_ended = true;
                    chunk.size = there;
                }
                if chunk.size > there {
                    return Err(other(format!(
                        "it is cut short: its header says that it has {} \
                         bytes of audio, but there are only {there}",
                        chunk.size
                    )));
                }
                let (id, start, size) = (chunk.id, chunk.start, chunk.size);
                audio = Some(Chunk { id, start, size });
            } else if chunk.size > there {
                if audio.is_none() {
                    return Err(other("it is damaged before the audio"));
                }
                break;
            } else if large && chunk.id == *b"ds64" {
                let sizes = chunk.content(file)?;
                let number = |i| {
                    let bytes = sizes.get(i..)?.first_chunk()?;
                    Some(u64::from_le_bytes(*bytes))
                };
                large_size = number(8);
                // Some programs don't fill this in.
                frames = number(16).filter(|n| ![0, u64::MAX].contains(n));
            }
            next = chunk.after(file, end)?;
            chunks.push(chunk);
        }
        let rest = end.saturating_sub(next);
        // A size over 4 GB has lost its highest bits.
        if !large && rest > 0 && end > NO_SIZE {
            return Err(other(
                "it is over 4 GB, so its header can't say how much audio it \
                 has",
            ));
        }
        Ok(Layout {
            aiff,
            aifc: head[8..] == *b"AIFC",
            chunks,
            audio: audio.ok_or_else(|| other("it has no audio"))?,
            open_ended,
            frames,
            rest,
        })
    }

    /// The content of a chunk that describes the audio.
    fn description(&self, file: &mut File, id: &[u8; 4]) -> Result<Vec<u8>> {
        let mut found = self.chunks.iter().filter(|chunk| chunk.id == *id);
        match (found.next(), found.next()) {
            (Some(chunk), None) => chunk.content(file),
            (None, _) => Err(other("its header doesn't describe the audio")),
            _ => Err(other("its header describes the audio twice")),
        }
    }
}

/// Whether there are only whole chunks between two offsets, or nothing.
fn is_chunks(
    file: &mut File,
    mut at: u64,
    end: u64,
    big_endian: bool,
) -> Result<bool> {
    while let Some((_, next)) = Chunk::next(file, at, end, big_endian)? {
        at = next;
    }
    Ok(at == end)
}

/// Whether the bytes between two offsets end in whole chunks, the first of
/// which is a known one.
fn ends_in_chunks(
    file: &mut File,
    start: u64,
    end: u64,
    big_endian: bool,
) -> Result<bool> {
    let texts = AIFF_TEXT.iter().map(|(id, _)| *id);
    let known = IGNORED.iter().chain(OTHERS).copied().chain(texts);
    let known: BTreeSet<_> = known.collect();
    let mut block = Vec::new();
    let mut from = start;
    // A name can be at any offset, and a size follows it.
    while end - from >= 8 {
        block.clear();
        file.seek(SeekFrom::Start(from))
            .and_then(|_| {
                let size = (end - from).min(1 << 20);
                file.take(size).read_to_end(&mut block)
            })
            .map_err(other)?;
        for (i, id) in block.windows(4).enumerate() {
            let id = id.first_chunk().expect("it is 4 bytes");
            if is_name(id)
                && known.contains(id)
                && is_chunks(file, from + i as u64, end, big_endian)?
            {
                return Ok(true);
            }
        }
        if block.len() < 8 {
            break;
        }
        from += block.len() as u64 - 3;
    }
    Ok(false)
}

/// How a file says that its samples are stored.
struct Format {
    rate: u32,
    channels: u32,
    depth: u32,
    size: usize,
    big_endian: bool,
    unsigned: bool,
    mask: Option<u32>,
    /// The number of samples in each channel, if it is here.
    frames: Option<u64>,
}

/// What follows the number of a format that has an ID instead.
const GUID: [u8; 14] = *b"\0\0\0\0\x10\0\x80\0\0\xaa\0\x38\x9b\x71";

const FLOAT: &str = "its samples are floating-point numbers, which FLAC can't \
                     hold";

impl Format {
    fn of_wav(file: &mut File, layout: &Layout) -> Result<Self> {
        let fmt = layout.description(file, b"fmt ")?;
        let damaged = || other("its header is damaged");
        let short = |i: usize| -> Result<u32> {
            let bytes = fmt.get(i..i + 2).ok_or_else(damaged)?;
            Ok(u16::from_le_bytes([bytes[0], bytes[1]]).into())
        };
        let long = |i| Ok::<_, Error>(short(i)? | short(i + 2)? << 16);

        let mut format = short(0)?;
        let bits = short(14)?;
        let (mut depth, mut mask) = (bits, None);
        if format == 0xfffe {
            mask = Some(long(20)?);
            format = short(24)?;
            if fmt.get(26..40) != Some(&GUID[..]) {
                return Err(other("its audio is in an unknown format"));
            }
            // Some programs don't fill this in.
            depth = match short(18)? {
                0 => bits,
                valid => valid,
            };
        }
        match format {
            1 => {}
            3 => return Err(other(FLOAT)),
            _ => {
                return Err(other(format!(
                    "its audio is compressed, in format {format:#06x}, but \
                     only plain samples can be converted"
                )));
            }
        }
        let (channels, frame) = (short(2)?, short(12)?);
        let size = bits.div_ceil(8);
        if frame != channels * size || depth > bits {
            return Err(other("its header contradicts itself"));
        }
        Ok(Format {
            rate: long(4)?,
            channels,
            depth,
            size: size as usize,
            big_endian: false,
            unsigned: size == 1,
            mask,
            frames: None,
        })
    }

    fn of_aiff(file: &mut File, layout: &Layout) -> Result<Self> {
        let comm = layout.description(file, b"COMM")?;
        let damaged = || other("its header is damaged");
        let head: &[u8; 18] = comm.first_chunk().ok_or_else(damaged)?;
        let short =
            |i: usize| u32::from(u16::from_be_bytes([head[i], head[i + 1]]));
        let mut big_endian = true;
        if layout.aifc {
            match comm.get(18..22).ok_or_else(damaged)? {
                b"NONE" | b"twos" => {}
                b"sowt" => big_endian = false,
                b"fl32" | b"FL32" | b"fl64" | b"FL64" => {
                    return Err(other(FLOAT));
                }
                format => {
                    return Err(other(format!(
                        "its audio is compressed or in an unusual format, \
                         {:?}, but only plain samples can be converted",
                        String::from_utf8_lossy(format)
                    )));
                }
            }
        }
        let depth = short(6);
        Ok(Format {
            rate: whole_rate(&head[8..]).ok_or_else(|| {
                other("its sample rate isn't a whole number of Hz")
            })?,
            channels: short(0),
            depth,
            size: depth.div_ceil(8) as usize,
            big_endian,
            unsigned: false,
            mask: None,
            frames: Some((short(2) << 16 | short(4)).into()),
        })
    }
}

/// Reads an 80-bit floating-point number, if it is a whole one.
fn whole_rate(bytes: &[u8]) -> Option<u32> {
    let (exponent, digits) = bytes.split_at_checked(2)?;
    let exponent = u16::from_be_bytes(exponent.try_into().ok()?);
    let digits = u64::from_be_bytes(digits.try_into().ok()?);
    // The first digit is worth 2 to the power of this.
    let power = u32::from(exponent).checked_sub(0x3fff)?;
    let fraction = 63_u32.checked_sub(power).filter(|_| power < 32)?;
    let whole = digits >> fraction;
    (whole << fraction == digits).then_some(whole as u32)
}

#[cfg(test)]
mod tests {
    use super::whole_rate;

    #[test]
    fn rates_of_aiffs() {
        for (bytes, want) in [
            (b"\x40\x0e\xac\x44\0\0\0\0\0\0", Some(44_100)),
            (b"\x40\x10\xbb\x80\0\0\0\0\0\0", Some(192_000)),
            (b"\x3f\xff\x80\0\0\0\0\0\0\0", Some(1)),
            // 22254.5454 Hz, from old Macs.
            (b"\x40\x0d\xad\xdd\x17\x46\0\0\0\0", None),
            (b"\0\0\0\0\0\0\0\0\0\0", None),
            (b"\x7f\xff\xff\xff\xff\xff\xff\xff\xff\xff", None),
            (b"\xc0\x0e\xac\x44\0\0\0\0\0\0", None),
        ] {
            assert_eq!(whole_rate(bytes), want, "{bytes:?}");
        }
    }
}
