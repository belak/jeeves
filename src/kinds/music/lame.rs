//! MP3s for synced libraries.

use std::io::Read;
use std::path::Path;
use std::process::Command;

use symphonia::core::audio::{Audio, GenericAudioBufferRef};

use super::flac::{self, Shape};
use super::gain::{HEAD, decode_mp3, other, stated_size};
use super::program::feed;
use super::{Format, mp3};
use crate::core::{ContentHash, Error, Result, Target};

/// LAME's VBR qualities, from best to smallest.
pub const NAMES: &[&str] = &[
    "mp3-v0", "mp3-v1", "mp3-v2", "mp3-v3", "mp3-v4", "mp3-v5", "mp3-v6",
    "mp3-v7", "mp3-v8", "mp3-v9",
];

/// MP3s of one of these qualities.
struct Mp3 {
    /// What LAME's `-V` option gets.
    quality: &'static str,
    /// About how many bits a second of stereo gets, in thousands.
    rate: u64,
}

const fn quality(quality: &'static str, rate: u64) -> Mp3 {
    Mp3 { quality, rate }
}

/// In the order of `NAMES`.
static TARGETS: [Mp3; 10] = [
    quality("0", 245),
    quality("1", 225),
    quality("2", 190),
    quality("3", 175),
    quality("4", 165),
    quality("5", 130),
    quality("6", 115),
    quality("7", 100),
    quality("8", 85),
    quality("9", 65),
];

pub fn target(name: &str) -> Option<&'static dyn Target> {
    let i = NAMES.iter().position(|known| *known == name)?;
    Some(&TARGETS[i])
}

/// `lame`, without the options that it takes from the environment.
fn lame() -> Command {
    let mut lame = Command::new("lame");
    lame.env_remove("LAMEOPT");
    lame
}

impl Target for Mp3 {
    fn extension(&self, name: &Path) -> Option<&'static str> {
        match Format::of(name) {
            Ok(Format::Mp3) => None,
            _ => Some("mp3"),
        }
    }

    fn check_source(&self, path: &Path) -> Result<u64> {
        let (shape, samples) = flac::length(path)?;
        supported(shape)?;
        let (rate, channels, _) = shape;
        let bits = samples * self.rate * 1000 / u64::from(rate);
        Ok(bits / 8 * u64::from(channels) / 2)
    }

    fn encoder(&self) -> Result<String> {
        let mut lame = lame();
        let text = feed("lame", lame.arg("--version"), |_| Ok(()))?;
        // As in "LAME 64bits version 4.0 (https://lame.sourceforge.io)".
        let mut words = text.lines().next().unwrap_or("").split_whitespace();
        match words.find(|w| *w == "version").and_then(|_| words.next()) {
            Some(version) => Ok(format!("LAME {version}")),
            None => Err(other("`lame --version` doesn't say its version")),
        }
    }

    fn convert(
        &self,
        from: &Path,
        hash: &ContentHash,
        to: &Path,
    ) -> Result<()> {
        let shape = flac::shape(from)?;
        supported(shape)?;
        let (rate, channels, _) = shape;
        let mut lame = lame();
        lame.args(["--silent", "-r", "-s"])
            .arg((f64::from(rate) / 1000.0).to_string())
            // It makes the same file from these as from fewer bits.
            .args(["--bitwidth", "32", "--signed", "--little-endian"])
            .args(["-m", if channels == 1 { "m" } else { "j" }])
            // The values are in the tags.
            .args(["--noreplaygain", "-V", self.quality, "-"])
            .arg(to);
        let mut length = 0;
        feed("lame", &mut lame, |input| {
            let mut bytes = Vec::new();
            let found = flac::decode(from, |audio| {
                length += audio.frames() as u64;
                interleave(audio, &mut bytes)?;
                input.write_all(&bytes)
            })?;
            match found == *hash {
                true => Ok(()),
                false => Err(Error::Changed(from.to_owned())),
            }
        })?;
        check(to, shape, length)
            .map_err(|e| other(format!("what `lame` made can't be used: {e}")))
    }
}

/// Checks that LAME can encode audio. With other sample rates, it makes files of
/// the wrong length without failing.
fn supported((rate, channels, _): Shape) -> Result<()> {
    if channels > 2 {
        return Err(other(format!(
            "has {channels} channels, but an MP3 can only have 2"
        )));
    }
    if !(8000..=192_000).contains(&rate) {
        return Err(other(format!(
            "has a sample rate of {rate} Hz, but `lame` can only convert 8000 \
             to 192000 Hz"
        )));
    }
    Ok(())
}

/// Turns decoded audio into bytes, with the channels taking turns.
fn interleave(audio: &GenericAudioBufferRef, out: &mut Vec<u8>) -> Result<()> {
    let GenericAudioBufferRef::S32(audio) = audio else {
        return Err(other("unexpected type of samples"));
    };
    let channels = audio.num_planes();
    out.clear();
    out.resize(audio.frames() * channels * 4, 0);
    for (i, plane) in audio.iter_planes().enumerate() {
        let (to, _) = out.as_chunks_mut();
        for (to, sample) in to.iter_mut().skip(i).step_by(channels).zip(plane) {
            *to = sample.to_le_bytes();
        }
    }
    Ok(())
}

/// The sample rates of MP3s.
const RATES: [u32; 9] = [
    8000, 11_025, 12_000, 16_000, 22_050, 24_000, 32_000, 44_100, 48_000,
];

/// Checks that an MP3 decodes to audio like the source's, which has this many
/// samples. LAME can't tell when it gets too few, and doesn't say so if it writes
/// too little.
fn check(path: &Path, (rate, channels, _): Shape, samples: u64) -> Result<()> {
    // A missing last frame may hold nothing but padding, so decoding can't always
    // tell.
    let mut file = mp3::audio(path)?;
    let size = file.limit();
    let mut head = Vec::new();
    let read = file.by_ref().take(HEAD).read_to_end(&mut head);
    read.map_err(other)?;
    if stated_size(&head) != Some(size) {
        return Err(other("its size isn't the one in its header"));
    }
    let mut found = None;
    let mut length = 0;
    decode_mp3(mp3::audio(path)?, |audio| {
        let audio = audio.ok_or_else(|| other("the audio is damaged"))?;
        let spec = audio.spec();
        let shape = (spec.rate(), spec.channels().count() as u32);
        if *found.get_or_insert(shape) != shape {
            return Err(other("the audio changes its format"));
        }
        length += audio.frames() as u64;
        Ok(())
    })?;
    let Some((made, has)) = found else {
        return Err(other("it has no audio"));
    };
    if has != channels {
        return Err(other(format!(
            "it has {has} channels instead of {channels}"
        )));
    }
    // LAME takes a rate close to the source's, or a lower one if the quality is
    // low.
    let lowest = RATES.iter().rfind(|r| **r <= rate.min(22_050));
    let highest = RATES.iter().find(|r| **r >= rate).unwrap_or(&48_000);
    if lowest.is_none_or(|lowest| made < *lowest) || made > *highest {
        return Err(other(format!(
            "it has a sample rate of {made} Hz, from {rate} Hz"
        )));
    }
    // Another rate can round the length.
    let wanted = samples * u64::from(made) / u64::from(rate);
    if length.abs_diff(wanted) > u64::from(made / 1000).max(2) {
        return Err(other(format!(
            "it has {length} samples instead of {wanted}"
        )));
    }
    Ok(())
}
