//! ReplayGain 2 values, which are the same as those of `rsgain`.

use std::fs::File;
use std::io::{self, Cursor, ErrorKind, Read, Take};
use std::path::Path;

use ebur128::{EbuR128, Mode};
use symphonia::core::audio::{Audio, GenericAudioBufferRef};
use symphonia::core::codecs::audio::{AudioDecoder, AudioDecoderOptions};
use symphonia::core::errors::Error as Problem;
use symphonia::core::formats::{FormatOptions, FormatReader};
use symphonia::core::io::{
    MediaSource, MediaSourceStream, MediaSourceStreamOptions, ReadOnlySource,
};
use symphonia::core::units::Duration;
use symphonia::default::codecs::MpaDecoder;
use symphonia::default::formats::MpaReader;

use super::flac::{self, Shape};
use super::pcm::Pcm;
use super::{Format, mp3};
use crate::core::{
    ContentHash, Error, Folder, Item, OnDisk, Result, Settings, Value,
    in_parallel,
};

pub const TRACK_GAIN: &str = "track_gain";
pub const TRACK_PEAK: &str = "track_peak";
pub const ALBUM_GAIN: &str = "album_gain";
pub const ALBUM_PEAK: &str = "album_peak";

/// The setting that says whether files get album values, which make no sense
/// for folders of unrelated tracks.
pub const GAIN: &str = "gain";
pub const GAIN_CHOICES: &[&str] = &["album", "track"];

/// What cached measurements depend on besides the audio. Has to change
/// whenever measuring does.
const RULES: &str = "loudness 2";

/// The loudness in LUFS that gains are relative to.
const TARGET: f64 = -18.0;

/// The lowest sample rate that can be measured. The meter weighs frequencies
/// around 1682 Hz, so it needs twice that. Below it, values are wrong or
/// infinite, and at 16 Hz `ebur128` panics.
const MIN_RATE: u32 = 3364;

/// How loud audio is, in LUFS, and its highest sample. The loudness of audio
/// that is shorter than 400 ms or nearly silent is negative infinity.
#[derive(Clone, Copy, Debug, PartialEq)]
struct Loudness {
    lufs: f64,
    peak: f64,
}

impl Loudness {
    fn parse(text: &str) -> Option<Self> {
        let (lufs, peak) = text.split_once(' ')?;
        Some(Loudness {
            lufs: lufs.parse().ok()?,
            peak: peak.parse().ok()?,
        })
    }

    /// The gain and peak as tags. As in `rsgain`, both are 0 if there is no
    /// loudness.
    fn tags(self) -> (Value, Value) {
        let (gain, peak) = match self.lufs.is_finite() {
            true => (TARGET - self.lufs, self.peak),
            false => (0.0, 0.0),
        };
        let gain = format!("{gain:.2} dB");
        let gain = match gain.as_str() {
            "-0.00 dB" => "0.00 dB".to_owned(),
            _ => gain,
        };
        (Value::Text(gain), Value::Text(format!("{peak:.6}")))
    }
}

/// Fills in the values each file should have. The files of an album are
/// measured together, whatever their disc.
pub fn complete(
    folder: &Folder,
    settings: &Settings,
    item: &mut Item,
) -> Result<()> {
    let together = settings[GAIN] != "track";
    let (tracks, album) = measured(folder, together)?;
    if !tracks.iter().any(|track| track.lufs.is_finite()) {
        return Err(other(
            "every track is silent, nearly silent, or shorter than 400 ms, so \
             this is probably a bad rip",
        ));
    }
    for (file, track) in item.files.iter_mut().zip(&tracks) {
        let (gain, peak) = track.tags();
        file.fields.insert(TRACK_GAIN.into(), gain);
        file.fields.insert(TRACK_PEAK.into(), peak);
    }
    if let Some(lufs) = album {
        // Tracks without loudness count as silent.
        let peaks = tracks.iter().filter(|t| t.lufs.is_finite());
        let peak = peaks.map(|t| t.peak).fold(0.0, f64::max);
        let (gain, peak) = Loudness { lufs, peak }.tags();
        item.fields.insert(ALBUM_GAIN.into(), gain);
        item.fields.insert(ALBUM_PEAK.into(), peak);
    }
    Ok(())
}

/// The loudness of each file and, if they are measured together, of all of
/// them. Files are only read if the cache doesn't have what is needed.
fn measured(
    folder: &Folder,
    together: bool,
) -> Result<(Vec<Loudness>, Option<f64>)> {
    let cache = folder.cache;
    let audio: Vec<_> = folder.files.iter().map(identity).collect();
    let audio: Vec<_> = audio.into_iter().collect::<Result<_>>()?;
    let key = |i: usize| Some(format!("{RULES} {}", audio[i].as_ref()?));
    // In a fixed order, since adding numbers in another one can change the
    // last digits of the result.
    let mut order: Vec<_> = (0..audio.len()).collect();
    order.sort_by_key(|i| &audio[*i]);
    let sorted: Option<Vec<_>> =
        order.iter().map(|i| audio[*i].as_deref()).collect();
    let album_key =
        sorted.map(|sorted| format!("{RULES} album {}", sorted.join(" ")));

    let mut tracks: Vec<_> = (0..audio.len())
        .map(|i| Loudness::parse(&cache.recall(&key(i)?)?))
        .collect();
    let mut album = None;
    if together {
        album = album_key
            .as_ref()
            .and_then(|key| cache.recall(key)?.parse::<f64>().ok());
        if album.is_none() {
            tracks.fill(None);
        }
    }
    let missing: Vec<_> =
        (0..tracks.len()).filter(|i| tracks[*i].is_none()).collect();
    if missing.is_empty() {
        return Ok((tracks.into_iter().flatten().collect(), album));
    }
    // The album's loudness isn't that of its tracks put together, so a new
    // track needs all of them.
    let jobs: Vec<_> = match together {
        true => order,
        false => missing,
    };
    let what = format!("measuring {}", folder.item.path.display());
    let names: Vec<_> = folder.item.files.iter().map(|f| &f.name).collect();
    let files = folder.files;
    let measured = in_parallel(&what, jobs.len(), |job| {
        let i = jobs[job];
        let invalid = |e| Error::invalid(Path::new(names[i]), e);
        let meter = measure(files[i].path).map_err(invalid)?;
        files[i].check_unchanged()?;
        Ok(meter)
    })?;

    for (i, meter) in jobs.iter().zip(&measured) {
        let track = loudness(meter.as_ref())?;
        tracks[*i] = Some(track);
        if let Some(key) = key(*i) {
            cache.note(&key, &format!("{} {}", track.lufs, track.peak));
        }
    }
    if together {
        let meters = measured.iter().flatten();
        let lufs = EbuR128::loudness_global_multiple(meters).map_err(other)?;
        album = Some(lufs);
        if let Some(key) = album_key {
            cache.note(&key, &lufs.to_string());
        }
    }
    Ok((tracks.into_iter().flatten().collect(), album))
}

/// What a file's loudness depends on, to cache it by. `None` if there is no
/// hash of its audio.
fn identity(file: &OnDisk) -> Result<Option<String>> {
    let Some(hash) = file.hash else {
        return Ok(None);
    };
    Ok(Some(match Format::of(file.path)? {
        // The MD5 only covers the samples, not how they are played.
        Format::Flac => described(hash, flac::shape(file.path)?),
        // The same as when it is a FLAC.
        Format::Pcm => described(hash, Pcm::open(file.path)?.shape()),
        Format::Mp3 => hash.to_string(),
    }))
}

fn described(hash: &ContentHash, (rate, channels, depth): Shape) -> String {
    format!("{hash} {rate}/{channels}/{depth}")
}

fn loudness(meter: Option<&EbuR128>) -> Result<Loudness> {
    let mut out = Loudness {
        lufs: f64::NEG_INFINITY,
        peak: 0.0,
    };
    if let Some(meter) = meter {
        out.lufs = meter.loudness_global().map_err(other)?;
        for channel in 0..meter.channels() {
            let peak = meter.sample_peak(channel).map_err(other)?;
            out.peak = out.peak.max(peak);
        }
    }
    Ok(out)
}

/// Decodes a file. Returns `None` if it holds no audio.
fn measure(path: &Path) -> Result<Option<EbuR128>> {
    match Format::of(path)? {
        Format::Flac => measure_flac(path),
        Format::Mp3 => measure_mp3(mp3::audio(path)?),
        Format::Pcm => measure_pcm(Pcm::open(path)?),
    }
}

fn measure_pcm(mut audio: Pcm) -> Result<Option<EbuR128>> {
    let mut meter = None;
    let (rate, channels, _) = audio.shape();
    let channels = channels as usize;
    audio.samples(|samples| {
        let plane = |i| {
            let samples = samples.iter().skip(i).step_by(channels);
            samples.map(|s| (s >> 16) as i16).collect()
        };
        let planes: Vec<_> = (0..channels).map(plane).collect();
        add_planes(&mut meter, rate, &planes)
    })?;
    Ok(meter)
}

fn measure_flac(path: &Path) -> Result<Option<EbuR128>> {
    let mut meter = None;
    flac::decode(path, |audio| add(&mut meter, audio))?;
    match meter {
        Some(meter) => Ok(Some(meter)),
        None => Err(other("it has no audio")),
    }
}

/// Frames that can't be decoded are skipped, as players and `rsgain` do, since
/// MP3s often start with one.
fn measure_mp3(audio: Take<File>) -> Result<Option<EbuR128>> {
    let mut meter = None;
    let mut decoded = false;
    decode_mp3(audio, |audio| {
        decoded |= audio.is_some();
        audio.map_or(Ok(()), |audio| add(&mut meter, audio))
    })?;
    match decoded {
        true => Ok(meter),
        false => Err(other("no audio can be decoded")),
    }
}

/// Decodes the frames of an MP3. `each` gets `None` for one that can't be.
///
/// Joined MP3s start with a header that only describes the first of them, but
/// all of them count. What is trimmed is the same as in FFmpeg: the encoder's
/// delay at the start and, unless the file is clearly longer than its header
/// says, the padding where the header says that the audio ends.
pub fn decode_mp3(
    mut audio: Take<File>,
    mut each: impl FnMut(Option<&GenericAudioBufferRef>) -> Result<()>,
) -> Result<()> {
    let size = audio.limit();
    let mut head = Vec::new();
    audio
        .by_ref()
        .take(HEAD)
        .read_to_end(&mut head)
        .map_err(other)?;
    let longer = stated_size(&head).is_some_and(|stated| {
        // FFmpeg starts to count after the first four bytes.
        size.saturating_sub(4).saturating_sub(stated) > stated / 16
    });
    let audio = Joined::new(Cursor::new(head).chain(audio));

    let none = |e| unusable(e, "no audio can be decoded");
    let mut reader =
        MpaReader::try_new(stream(ReadOnlySource::new(audio)), options())
            .map_err(none)?;
    let track = &reader.tracks()[0];
    let padding = i64::from(track.padding.unwrap_or(0));
    let end = match track.num_frames {
        Some(frames @ 1..) if !longer => Some(frames as i64 + padding),
        _ => None,
    };
    let params = track.codec_params.as_ref();
    let params = params.and_then(|p| p.audio());
    let params = params.ok_or_else(|| other("not audio"))?;
    let gapless = AudioDecoderOptions::default();
    let mut decoder = MpaDecoder::try_new(params, &gapless).map_err(other)?;

    while let Some(mut packet) = reader.next_packet().map_err(none)? {
        if end.is_none_or(|end| packet.pts.get() >= end) {
            packet.trim_end = Duration::ZERO;
        }
        match decoder.decode(&packet) {
            Ok(audio) => each(Some(&audio))?,
            Err(Problem::DecodeError(_) | Problem::IoError(_)) => each(None)?,
            Err(e) => return Err(other(e)),
        }
    }
    Ok(())
}

/// Enough bytes for the sizes in the header of an MP3's first frame.
pub const HEAD: u64 = 64;

/// How many bytes long an MP3 is, according to the header in its first frame.
pub fn stated_size(head: &[u8]) -> Option<u64> {
    let name = |at: &[u8]| at == b"Xing" || at == b"Info";
    let header = &head[head.windows(4).position(name)?..];
    let number = |at: usize| {
        let bytes = header.get(at..at + 4)?;
        Some(u32::from_be_bytes(bytes.try_into().ok()?))
    };
    // The number of frames comes first, if it is there.
    let flags = number(4)?;
    let at = if flags & 1 != 0 { 12 } else { 8 };
    let size = number(at).filter(|size| flags & 2 != 0 && *size > 0);
    size.map(u64::from)
}

/// Hides the headers inside joined MP3s from the reader, which would leave out
/// their frames. FFmpeg plays them as the silence that they hold.
struct Joined<R> {
    audio: R,
    /// How much was read.
    at: u64,
    /// The last bytes that were read.
    last: [u8; 13],
}

impl<R> Joined<R> {
    fn new(audio: R) -> Self {
        Joined {
            audio,
            at: 0,
            last: [0xff; 13],
        }
    }
}

impl<R: Read> Read for Joined<R> {
    fn read(&mut self, buf: &mut [u8]) -> io::Result<usize> {
        let size = self.audio.read(buf)?;
        for byte in &mut buf[..size] {
            self.at += 1;
            self.last.rotate_left(1);
            self.last[12] = *byte;
            // The name comes after a frame's side information, which is empty
            // and at least 9 bytes long.
            let (side, name) = self.last.split_at(9);
            if matches!(name, b"Xing" | b"Info" | b"VBRI")
                && side == [0; 9]
                && self.at > HEAD
            {
                *byte = 0;
            }
        }
        Ok(size)
    }
}

/// Not seekable, so that nothing guesses the length of an MP3 that doesn't say
/// it, and then cuts it off there.
pub fn stream<'a>(audio: impl MediaSource + 'a) -> MediaSourceStream<'a> {
    let options = MediaSourceStreamOptions::default();
    MediaSourceStream::new(Box::new(audio), options)
}

pub fn options() -> FormatOptions {
    FormatOptions::default()
}

/// Adds decoded audio to a meter. Samples are first cut to 16 bits, in the way
/// that `rsgain` has FFmpeg do it, or else the peaks would differ.
///
/// The meter weighs channels as in 5.1 surround: the ones at the back count for
/// more, and the one for bass isn't counted. Any after the sixth aren't
/// counted either, which leaves out the side channels of 6.1 and 7.1.
fn add(
    meter: &mut Option<EbuR128>,
    audio: &GenericAudioBufferRef,
) -> Result<()> {
    let planes: Vec<Vec<i16>> = match audio {
        GenericAudioBufferRef::S32(audio) => audio
            .iter_planes()
            .map(|plane| plane.iter().map(|s| (s >> 16) as i16).collect())
            .collect(),
        // The cast also limits the sample to what fits.
        GenericAudioBufferRef::F32(audio) => audio
            .iter_planes()
            .map(|plane| {
                let sample = |s: &f32| (s * 32768.0).round_ties_even() as i16;
                plane.iter().map(sample).collect()
            })
            .collect(),
        _ => return Err(other("unexpected type of samples")),
    };
    add_planes(meter, audio.spec().rate(), &planes)
}

fn add_planes(
    meter: &mut Option<EbuR128>,
    rate: u32,
    planes: &[Vec<i16>],
) -> Result<()> {
    let meter = match meter {
        Some(meter) => meter,
        None if rate < MIN_RATE => {
            return Err(other(format!(
                "its sample rate is {rate} Hz, but loudness can only be \
                 measured from {MIN_RATE} Hz"
            )));
        }
        None => {
            let mode = Mode::I | Mode::SAMPLE_PEAK;
            let new = EbuR128::new(planes.len() as u32, rate, mode);
            meter.insert(new.map_err(other)?)
        }
    };
    let planes: Vec<_> = planes.iter().map(Vec::as_slice).collect();
    meter.add_frames_planar_i16(&planes).map_err(other)
}

/// Says what is wrong with the audio, unless the file couldn't be read.
pub fn unusable(e: Problem, problem: &str) -> Error {
    match e {
        Problem::IoError(e) if e.kind() != ErrorKind::UnexpectedEof => other(e),
        Problem::Unsupported(_) => other(e),
        _ => other(problem),
    }
}

pub fn other(e: impl ToString) -> Error {
    Error::Other(e.to_string())
}
