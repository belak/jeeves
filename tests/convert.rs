//! Converting WAV and AIFF files to FLAC on import: that every sample arrives,
//! that nothing is lost unseen, and that nothing is left when it goes wrong.

mod common;

use std::fs;
use std::os::unix::process::ExitStatusExt;
use std::path::PathBuf;
use std::process::Command;

use common::musicbrainz::{ID, Server};
use common::{
    GAINS, Library, MUSIC, everything, fake, jpeg, metaflac, png, snapshot,
    taglib,
};

const ALBUM: &str = "A/Album";
const DRY: [&str; 4] = ["import", "--dry-run", "--keep-tags", "../rip"];
const IMPORT: [&str; 4] = ["import", "--yes", "--keep-tags", "../rip"];
const MASK: &str = "--show-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK";
/// The last part of what an extensible WAV calls its format.
const GUID: &[u8] = b"\0\0\0\0\x10\0\x80\0\0\xaa\0\x38\x9b\x71";

/// Audio as numbers, with the channels taking turns.
struct Audio {
    rate: u32,
    depth: u32,
    channels: usize,
    samples: Vec<i64>,
}

impl Audio {
    /// Half a second of noise that uses every bit, both limits included.
    fn new(rate: u32, depth: u32, channels: usize) -> Self {
        let half = 1_i64 << (depth - 1);
        let mut noise = 1_u64;
        let samples = (0..rate as usize / 2 * channels).map(|i| {
            noise = noise.wrapping_mul(6_364_136_223_846_793_005);
            noise = noise.wrapping_add(1_442_695_040_888_963_407);
            match i {
                0 => -half,
                1 => half - 1,
                _ => (noise >> 32) as i64 % half,
            }
        });
        Audio {
            rate,
            depth,
            channels,
            samples: samples.collect(),
        }
    }

    fn frames(&self) -> usize {
        self.samples.len() / self.channels
    }

    fn size(&self) -> usize {
        self.depth.div_ceil(8) as usize
    }

    /// The MD5 that a FLAC of this has.
    fn md5(&self) -> String {
        let bytes = self.samples.iter();
        let bytes = bytes.flat_map(|s| s.to_le_bytes()[..self.size()].to_vec());
        common::md5(&bytes.collect::<Vec<_>>())
    }

    /// The samples in `size` bytes each, of which the highest bits count.
    fn bytes(&self, size: usize, big_endian: bool, unsigned: bool) -> Vec<u8> {
        let mut out = Vec::new();
        for sample in &self.samples {
            let mut sample = sample << (size * 8 - self.depth as usize);
            if unsigned {
                sample += 1 << (size * 8 - 1);
            }
            let mut bytes = sample.to_le_bytes()[..size].to_vec();
            if big_endian {
                bytes.reverse();
            }
            out.extend(bytes);
        }
        out
    }

    fn data(&self) -> Vec<u8> {
        self.bytes(self.size(), false, self.size() == 1)
    }

    fn wav(&self) -> Vec<u8> {
        let fmt = fmt(1, self.rate, self.depth, self.channels);
        riff(&[(b"fmt ", &fmt), (b"data", &self.data())])
    }

    fn extensible(&self, size: usize, mask: u32) -> Vec<u8> {
        let bits = size as u32 * 8;
        let mut fmt = fmt(0xfffe, self.rate, bits, self.channels);
        fmt.extend(22_u16.to_le_bytes());
        fmt.extend((self.depth as u16).to_le_bytes());
        fmt.extend(mask.to_le_bytes());
        fmt.extend(1_u16.to_le_bytes());
        fmt.extend(GUID);
        let data = self.bytes(size, false, size == 1);
        riff(&[(b"fmt ", &fmt), (b"data", &data)])
    }

    /// The parts of an AIFF, or of an AIFF-C with this kind of compression.
    fn aiff_chunks(&self, kind: Option<&[u8; 4]>) -> [Vec<u8>; 2] {
        let mut comm = (self.channels as u16).to_be_bytes().to_vec();
        comm.extend((self.frames() as u32).to_be_bytes());
        comm.extend((self.depth as u16).to_be_bytes());
        let shift = self.rate.leading_zeros();
        comm.extend((0x3fff + 31 - shift as u16).to_be_bytes());
        comm.extend((self.rate << shift).to_be_bytes());
        comm.extend([0; 4]);
        if let Some(kind) = kind {
            comm.extend(kind);
            comm.extend([0, 0]);
        }
        let little = kind == Some(b"sowt");
        let mut ssnd = vec![0; 8];
        ssnd.extend(self.bytes(self.size(), !little, false));
        [comm, ssnd]
    }

    fn aiff(&self, kind: Option<&[u8; 4]>) -> Vec<u8> {
        let [comm, ssnd] = self.aiff_chunks(kind);
        let ty = if kind.is_some() { b"AIFC" } else { b"AIFF" };
        form(ty, &[(b"COMM", &comm), (b"SSND", &ssnd)])
    }
}

fn fmt(format: u16, rate: u32, bits: u32, channels: usize) -> Vec<u8> {
    let frame = bits.div_ceil(8) * channels as u32;
    let mut out = format.to_le_bytes().to_vec();
    out.extend((channels as u16).to_le_bytes());
    out.extend(rate.to_le_bytes());
    out.extend((rate * frame).to_le_bytes());
    out.extend((frame as u16).to_le_bytes());
    out.extend((bits as u16).to_le_bytes());
    out
}

type Chunks<'a> = &'a [(&'a [u8; 4], &'a [u8])];

fn chunks(chunks: Chunks, size: fn(u32) -> [u8; 4]) -> Vec<u8> {
    let mut out = Vec::new();
    for (id, content) in chunks {
        out.extend(*id);
        out.extend(size(content.len() as u32));
        out.extend(*content);
        out.resize(out.len().next_multiple_of(2), 0);
    }
    out
}

fn riff(content: Chunks) -> Vec<u8> {
    let content = chunks(content, u32::to_le_bytes);
    let size = (content.len() as u32 + 4).to_le_bytes();
    [b"RIFF", &size[..], b"WAVE", &content].concat()
}

fn form(ty: &[u8; 4], content: Chunks) -> Vec<u8> {
    let content = chunks(content, u32::to_be_bytes);
    let size = (content.len() as u32 + 4).to_be_bytes();
    [b"FORM", &size[..], ty, &content].concat()
}

/// An ID3v2 tag of text frames.
fn id3(frames: &[(&str, &str)]) -> Vec<u8> {
    let mut content = Vec::new();
    for (id, text) in frames {
        content.extend(id.as_bytes());
        content.extend([0, 0, 0, text.len() as u8 + 1, 0, 0, 3]);
        content.extend(text.as_bytes());
    }
    let size = content.len();
    let size = [0, 0, (size >> 7) as u8, (size & 0x7f) as u8];
    [b"ID3\x04\0\0", &size[..], &content].concat()
}

/// The tag that names an item, for track `number`.
fn named(number: usize) -> Vec<u8> {
    let title = format!("T{number}");
    id3(&[
        ("TALB", "Album"),
        ("TPE2", "A"),
        ("TIT2", &title),
        ("TRCK", &number.to_string()),
    ])
}

/// Adds an ID3v2 tag that names an item.
fn tagged(mut file: Vec<u8>, number: usize) -> Vec<u8> {
    let id3 = named(number);
    let size = match file.starts_with(b"FORM") {
        true => u32::to_be_bytes,
        false => u32::to_le_bytes,
    };
    file.extend(chunks(&[(b"ID3 ", &id3)], size));
    let length = size(file.len() as u32 - 8);
    file[4..8].copy_from_slice(&length);
    file
}

/// A rip of one track.
fn rip(name: &str, content: &[u8]) -> Library {
    let library = Library::new(MUSIC);
    library.write(&format!("../rip/{name}"), content);
    library
}

fn track(library: &Library, number: usize) -> PathBuf {
    let name = format!("{number:02}. T{number}.flac");
    library.root.join(ALBUM).join(name)
}

/// Checks that a FLAC holds exactly this audio, according to `flac`.
fn assert_holds(path: &PathBuf, audio: &Audio) {
    let args = [
        "--show-sample-rate",
        "--show-bps",
        "--show-channels",
        "--show-total-samples",
        "--show-md5sum",
    ];
    let want = [
        audio.rate.to_string(),
        audio.depth.to_string(),
        audio.channels.to_string(),
        audio.frames().to_string(),
        audio.md5(),
    ];
    let got = metaflac(path, &args);
    assert_eq!(got.lines().collect::<Vec<_>>(), want, "{path:?}");
    let test = Command::new("flac").arg("-ts").arg(path).output().unwrap();
    assert!(test.status.success(), "{test:?}");
}

/// Imports a rip that can't be, and checks that nothing changed.
fn fails(library: &Library, problem: &str) {
    for args in [&DRY, &IMPORT] {
        let before = everything(library);
        let out = library.command(args).output().unwrap();
        let err = String::from_utf8(out.stderr).unwrap();
        assert_eq!(out.status.code(), Some(1), "{problem}: {err}");
        assert!(err.contains(problem), "{problem}: {err}");
        // Before the review.
        assert!(out.stdout.is_empty(), "{problem}");
        assert_eq!(everything(library), before, "{problem}");
        assert!(!library.exists(".jeeves/import"), "{problem}");
    }
}

#[test]
fn every_depth_and_container() {
    let mut files = Vec::new();
    for depth in 4..=32 {
        let audio = Audio::new(8000, depth, 1 + depth as usize % 2);
        let size = audio.size();
        files.push(("wav", audio.wav(), depth));
        files.push(("AIFF", audio.aiff(None), depth));
        files.push(("aifc", audio.aiff(Some(b"sowt")), depth));
        // More room than the bits need.
        let mask = if audio.channels == 1 { 4 } else { 3 };
        let extensible = audio.extensible((size + 1).min(4), mask);
        files.push(("Wave", extensible, depth));
    }
    let audio = Audio::new(8000, 24, 1);
    files.push(("aif", audio.aiff(Some(b"NONE")), 24));
    files.push(("aifc", audio.aiff(Some(b"twos")), 24));

    let library = Library::new(MUSIC);
    for (i, (ext, content, _)) in files.iter().enumerate() {
        let content = tagged(content.clone(), i + 1);
        library.write(&format!("../rip/{i}.{ext}"), content);
    }
    let rip = library.root.join("../rip");
    let before = snapshot(&rip);
    let out = library.jeeves(&IMPORT).unwrap();
    let line = format!("\n{} files will be converted to FLAC\n", files.len());
    assert!(out.contains(&line), "{out}");
    assert!(!out.contains("recompressed"), "{out}");
    assert_eq!(snapshot(&rip), before, "the input is left alone");
    for (i, (.., depth)) in files.iter().enumerate() {
        let channels = match i {
            _ if i >= files.len() - 2 => 1,
            _ => 1 + *depth as usize % 2,
        };
        let audio = Audio::new(8000, *depth, channels);
        let path = track(&library, i + 1);
        assert_holds(&path, &audio);
        assert_eq!(metaflac(&path, &[MASK]), "");
    }
    library.assert_settled();
    let names = snapshot(&library.root.join(ALBUM));
    // With the lockfile and overrides.
    assert_eq!(names.len(), files.len() + 2, "{:?}", names.keys());
}

#[test]
fn channels_and_their_speakers() {
    for (channels, mask, want) in [
        (6, Some(0x3f), "0x003F"),
        (3, Some(0x107), "0x0107"),
        (4, Some(0x10_0033), "0x100033"),
        // Not as many speakers as channels.
        (8, Some(0x3), "0x0003"),
        (4, Some(0), "0x0000"),
        (1, Some(0x1), "0x0001"),
        (2, Some(0x30), "0x0030"),
        (2, Some(0x3), ""),
        (2, Some(0), ""),
        // The file doesn't say.
        (6, None, ""),
    ] {
        let audio = Audio::new(48_000, 16, channels);
        let wav = match mask {
            Some(mask) => audio.extensible(2, mask),
            None => audio.wav(),
        };
        let library = rip("1.wav", &tagged(wav, 1));
        let out = library.jeeves(&IMPORT).unwrap();
        assert!(!out.contains("MASK"), "{out}");
        let path = track(&library, 1);
        assert_holds(&path, &audio);
        let got = metaflac(&path, &[MASK]);
        let got = got.trim().split_once('=').map_or("", |(_, mask)| mask);
        assert_eq!(got, want, "{channels} channels");
        library.assert_settled();
        assert!(metaflac(&path, &[MASK]).contains(want));
    }
    let audio = Audio::new(48_000, 24, 8);
    let library = rip("1.aiff", &tagged(audio.aiff(None), 1));
    library.jeeves(&IMPORT).unwrap();
    assert_holds(&track(&library, 1), &audio);
}

/// The result is what `flac` makes of the same file.
#[test]
fn encodes_like_flac() {
    for depth in [16, 32] {
        let audio = Audio::new(44_100, depth, 2);
        let library = rip("1.wav", &tagged(audio.wav(), 1));
        library.jeeves(&IMPORT).unwrap();
        library.write("../a.wav", audio.wav());
        let best = library.root.join("../best.flac");
        let mut flac = Command::new("flac");
        flac.args(["-8", "-s"]);
        if depth == 32 {
            flac.arg("--no-mid-side");
        }
        let from = library.root.join("../a.wav");
        let out = flac.arg("-o").args([&best, &from]).output().unwrap();
        assert!(out.status.success(), "{out:?}");
        let end = |path: &PathBuf| {
            let file = fs::read(path).unwrap();
            file[file.len() - 40_000..].to_vec()
        };
        assert_eq!(end(&track(&library, 1)), end(&best));
    }
}

#[test]
fn files_that_cannot_be_converted() {
    let audio = Audio::new(8000, 16, 2);
    let data = audio.data();
    let wav = |fmt: &[u8], data: &[u8]| {
        tagged(riff(&[(b"fmt ", fmt), (b"data", data)]), 1)
    };
    let plain = fmt(1, 8000, 16, 2);
    let aiff = |change: fn(&mut Vec<u8>, &mut Vec<u8>)| {
        let [mut comm, mut ssnd] = audio.aiff_chunks(None);
        change(&mut comm, &mut ssnd);
        tagged(form(b"AIFF", &[(b"COMM", &comm), (b"SSND", &ssnd)]), 1)
    };
    let mut unknown = audio.extensible(2, 3);
    unknown[50] ^= 1;
    let mut narrow = audio.extensible(2, 3);
    narrow[38] = 12;
    let mut wide = audio.extensible(2, 3);
    wide[38] = 17;
    let float = |bits| wav(&fmt(3, 8000, bits, 2), &data);
    let mut float_extensible = audio.extensible(2, 3);
    float_extensible[44] = 3;
    let cut = "it is cut short: its header says that it has 16000 bytes of \
               audio, but there are only 15000";
    let twice = [(b"fmt ", &plain[..]), (b"data", &data), (b"data", &data)];
    for (name, content, problem) in [
        ("1.wav", float(32), "floating-point numbers"),
        ("1.wav", float(64), "floating-point numbers"),
        ("1.wav", float_extensible, "floating-point numbers"),
        (
            "1.aifc",
            audio.aiff(Some(b"fl32")),
            "floating-point numbers",
        ),
        (
            "1.aifc",
            audio.aiff(Some(b"ulaw")),
            "unusual format, \"ulaw\"",
        ),
        (
            "1.wav",
            wav(&fmt(2, 8000, 4, 2), &data),
            "compressed, in format 0x0002",
        ),
        ("1.wav", unknown, "in an unknown format"),
        (
            "1.wav",
            wav(&fmt(1, 8000, 64, 2), &data),
            "its samples have 64 bits, but FLAC can only hold 4 to 32",
        ),
        (
            "1.wav",
            wav(&fmt(1, 8000, 3, 2), &data),
            "its samples have 3 bits",
        ),
        ("1.wav", wav(&fmt(1, 8000, 16, 9), &data), "9 channels"),
        ("1.wav", wav(&fmt(1, 8000, 16, 0), &data), "0 channels"),
        (
            "1.wav",
            wav(&fmt(1, 0, 16, 2), &data),
            "sample rate is 0 Hz",
        ),
        (
            "1.wav",
            wav(&fmt(1, 700_000, 16, 2), &data),
            "sample rate is 700000 Hz",
        ),
        ("1.wav", narrow, "more than the 12 bits"),
        ("1.wav", wide, "its header contradicts itself"),
        ("1.wav", wav(&plain[..10], &data), "its header is damaged"),
        (
            "1.wav",
            wav(&plain, &data[..data.len() - 2]),
            "its audio ends inside a sample",
        ),
        ("1.wav", wav(&plain, &[]), "it has no audio"),
        ("1.wav", riff(&[(b"fmt ", &plain)]), "it has no audio"),
        (
            "1.wav",
            riff(&[(b"data", &data)]),
            "its header doesn't describe the audio",
        ),
        ("1.wav", riff(&twice), "more than one part with audio"),
        ("1.wav", audio.wav()[..16_044 - 1000].to_vec(), cut),
        (
            "1.wav",
            audio.wav()[..30].to_vec(),
            "damaged before the audio",
        ),
        ("1.wav", b"RIFF".to_vec(), "not a WAV or AIFF file"),
        ("1.wav", vec![], "not a WAV or AIFF file"),
        (
            "1.aiff",
            b"fLaC and more than that".to_vec(),
            "not a WAV or",
        ),
        (
            "1.aiff",
            audio.aiff(None)[..12_000].to_vec(),
            "it is cut short: its header says that it has 16008 bytes",
        ),
        (
            "1.aiff",
            aiff(|_, ssnd| ssnd.truncate(4008)),
            "it is cut short: its header says that it has 4000 samples, but \
             there are only 1000",
        ),
        (
            "1.aiff",
            aiff(|comm, _| comm[5] -= 1),
            "it has 3999 samples, but there are 4000",
        ),
        (
            "1.aiff",
            aiff(|_, ssnd| ssnd[2] = 0xff),
            "it is cut short, or its header is damaged",
        ),
        (
            "1.aiff",
            aiff(|comm, _| comm[12] = 1),
            "isn't a whole number",
        ),
        (
            "1.aiff",
            aiff(|comm, _| comm.truncate(12)),
            "header is damaged",
        ),
        (
            "1.wav",
            riff(&[
                (b"fmt ", &plain),
                (b"data", &data),
                (b"id3 ", b"ID3\x04\0\0\0\0\x7f\x7f"),
            ]),
            "its ID3v2 tag is cut short",
        ),
    ] {
        let library = rip(name, &content);
        fails(&library, problem);
        let err = library.jeeves(&IMPORT).unwrap_err();
        assert_eq!(err.matches(&format!("/{name}: ")).count(), 1, "{err}");
    }

    // Without 64-bit sizes, what a header says about this can't be right.
    let library = rip("1.wav", &audio.wav());
    let file = fs::OpenOptions::new()
        .write(true)
        .open(library.root.join("../rip/1.wav"))
        .unwrap();
    file.set_len(5 << 30).unwrap();
    let err = library.jeeves(&IMPORT).unwrap_err();
    assert!(err.contains("1.wav: it is over 4 GB"), "{err}");
}

/// Programs that write to a pipe can't go back to fill in the size. Then the
/// audio is all that follows, and nothing shows whether that is all of it.
#[test]
fn a_size_that_is_left_out() {
    const UNSURE: &str = "warning: can't tell whether 1.";
    let server = Server::new();
    let audio = Audio::new(8000, 16, 2);
    let id3 = named(1);
    let chunks = |data: &[u8]| {
        let fmt = fmt(1, 8000, 16, 2);
        riff(&[(b"fmt ", &fmt), (b"id3 ", &id3), (b"data", data)])
    };
    let wav = chunks(&audio.data());
    let at = wav.len() - audio.data().len() - 4;
    for size in [0_u32, u32::MAX] {
        let mut wav = wav.clone();
        wav[4..8].copy_from_slice(&size.to_le_bytes());
        wav[at..at + 4].copy_from_slice(&size.to_le_bytes());
        let library = rip("1.wav", &wav);
        let out = server.run(&library, &DRY).unwrap();
        assert!(out.contains(UNSURE), "{out}");
        library.jeeves(&IMPORT).unwrap();
        assert_holds(&track(&library, 1), &audio);
        library.assert_settled();

        wav.pop();
        fails(&rip("1.wav", &wav), "its audio ends inside a sample");
    }

    // The length is known, so it can be compared with the release's.
    let mut wav = audio.wav();
    wav[40..44].fill(0xff);
    let library = rip("01. x.wav", &wav);
    let release = common::musicbrainz::release();
    let long = release.replacen("\"length\": 100", "\"length\": 65000", 1);
    server.set(ID, &long);
    let dry = ["import", "--dry-run", "--metadata", ID, "../rip"];
    let out = server.run(&library, &dry).unwrap();
    let warning = "warning: 1-01 is 0:01 long, but should be 1:05\n";
    assert!(out.contains(warning), "{out}");
    assert!(!out.contains(UNSURE), "{out}");

    // A size of 0 can also be meant. Then other parts follow, or nothing.
    let mut empty = riff(&[(b"fmt ", &fmt(1, 8000, 16, 2)), (b"data", b"")]);
    fails(&rip("1.wav", &empty), "it has no audio");
    empty = tagged(empty, 1);
    fails(&rip("1.wav", &empty), "it has no audio");

    let [mut comm, ssnd] = audio.aiff_chunks(None);
    let aiff = |comm: &[u8]| {
        let parts = [(b"COMM", comm), (b"ID3 ", &id3), (b"SSND", &ssnd)];
        let mut aiff = form(b"AIFF", &parts);
        let at = aiff.len() - ssnd.len() - 4;
        aiff[at..at + 4].fill(0);
        aiff
    };
    let library = rip("1.aiff", &aiff(&comm));
    let out = server.run(&library, &DRY).unwrap();
    assert!(!out.contains(UNSURE), "another part says it: {out}");
    comm[2..6].fill(0);
    let library = rip("1.aiff", &aiff(&comm));
    let out = server.run(&library, &IMPORT).unwrap();
    assert!(out.contains(UNSURE), "{out}");
    assert_holds(&track(&library, 1), &audio);
}

/// Encoding what follows the audio would add noise, and lose what it says.
#[test]
fn a_size_that_is_left_out_with_more_after_the_audio() {
    let problem = "its header doesn't say where the audio ends, and other data \
                   follows it";
    let audio = Audio::new(8000, 16, 2);
    let mut odd = Audio::new(8000, 24, 1);
    odd.samples.pop();
    let info = b"INFOINAM\x04\0\0\0Name";
    for audio in [&audio, &odd] {
        let size = audio.data().len().to_le_bytes();
        for left_out in [[0; 4], [0xff; 4]] {
            for after in [
                vec![(b"LIST", &info[..])],
                vec![(b"JUNK", b"abc"), (b"LIST", info)],
            ] {
                let after = chunks(&after, u32::to_le_bytes);
                let mut wav = audio.wav();
                assert_eq!(wav[40..44], size[..4]);
                wav[40..44].copy_from_slice(&left_out);
                wav.extend(&after);
                fails(&rip("1.wav", &tagged(wav.clone(), 1)), problem);
                fails(&rip("1.wav", &wav), problem);
            }
        }
    }

    let [mut comm, ssnd] = audio.aiff_chunks(None);
    comm[2..6].fill(0);
    let mut aiff = form(b"AIFF", &[(b"COMM", &comm), (b"SSND", &ssnd)]);
    let at = aiff.len() - ssnd.len() - 4;
    aiff[at..at + 4].fill(0);
    fails(&rip("1.aiff", &tagged(aiff, 1)), problem);
}

/// The audio is cut where the header says that it ends, so the review has to
/// say that this could be wrong.
#[test]
fn more_audio_than_the_header_says() {
    const MORE: &str = "warning: 1.wav: it may hold more audio than its header \
                        says, which would be lost\n";
    let server = Server::new();
    let audio = Audio::new(8000, 16, 2);
    let id3 = named(1);
    let parts = |stated: usize, after: &[u8]| {
        let fmt = fmt(1, 8000, 16, 2);
        let data = &audio.data()[..stated];
        let mut wav =
            riff(&[(b"id3 ", &id3), (b"fmt ", &fmt), (b"data", data)]);
        wav.extend(after);
        wav
    };
    let rest = &audio.data()[14_400..];
    let cut = chunks(&[(b"LIST", &[0; 100])], u32::to_le_bytes);
    for (after, lost, warned) in [
        (rest, 1600, true),
        // Not enough for a sample.
        (&[0; 3], 3, false),
        // Only the first of these is whole.
        (&[&cut[..], &cut[..50]].concat(), 50, false),
    ] {
        let library = rip("1.wav", &parts(14_400, after));
        let out = server.run(&library, &DRY).unwrap();
        let want = format!("WAV data at the end:\n    - ({lost} bytes)\n");
        assert!(out.contains(&want), "{out}");
        assert_eq!(out.contains(MORE), warned, "{out}");
    }
    let library = rip("1.wav", &parts(16_000, b""));
    let out = server.run(&library, &DRY).unwrap();
    assert!(!out.contains("may hold more"), "{out}");
}

/// Some programs count the padding after audio of an odd size as part of it.
#[test]
fn padding_that_is_counted_as_audio() {
    for (depth, channels) in [(8, 1), (24, 1), (24, 3)] {
        let mut audio = Audio::new(8000, depth, channels);
        audio.samples.truncate(audio.samples.len() - channels);
        if audio.frames().is_multiple_of(2) {
            audio.samples.truncate(audio.samples.len() - channels);
        }
        let mut data = audio.data();
        assert_eq!(data.len() % 2, 1);
        data.push(0);
        let rf64 = |count: u64, data: &[u8]| {
            let mut sizes = [0; 28];
            sizes[8..16].copy_from_slice(&(data.len() as u64).to_le_bytes());
            sizes[16..24].copy_from_slice(&count.to_le_bytes());
            let fmt = fmt(1, 8000, depth, channels);
            let mut wav =
                riff(&[(b"ds64", &sizes), (b"fmt ", &fmt), (b"data", data)]);
            wav[..4].copy_from_slice(b"RF64");
            let at = wav.len() - data.len().next_multiple_of(2) - 4;
            wav[at..at + 4].fill(0xff);
            tagged(wav, 1)
        };
        let count = audio.frames() as u64;
        let aifc = |padding: &[u8]| {
            let [comm, mut ssnd] = audio.aiff_chunks(Some(b"NONE"));
            ssnd.extend(padding);
            let parts: Chunks = &[(b"COMM", &comm), (b"SSND", &ssnd)];
            tagged(form(b"AIFC", parts), 1)
        };
        for (name, file) in [
            ("1.wav", rf64(count, &data)),
            ("1.wav", rf64(count, &data[..data.len() - 1])),
            ("1.aifc", aifc(&[0])),
        ] {
            let library = rip(name, &file);
            let out = Server::new().run(&library, &IMPORT).unwrap();
            assert!(!out.contains("warning"), "{out}");
            assert_holds(&track(&library, 1), &audio);
        }

        // Anything else that is extra could be audio.
        let more = [&data[..], &[0; 8]].concat();
        let last = data.len() - 1;
        let mut loud = data.clone();
        loud[last] = 1;
        let ends = match depth {
            8 => format!("has {count} samples, but there are {}", count + 1),
            _ => "its audio ends inside a sample".into(),
        };
        for (name, file, problem) in [
            ("1.wav", rf64(count, &loud), &*ends),
            ("1.aifc", aifc(&[1]), &ends),
            ("1.wav", rf64(count, &more), "samples, but there are"),
            ("1.wav", rf64(count + 1, &data[..last]), "it is cut short"),
            ("1.wav", rf64(count - 1, &data), "samples, but there are"),
        ] {
            fails(&rip(name, &file), problem);
        }
    }
}

#[test]
fn names_that_a_wav_can_have() {
    let audio = Audio::new(8000, 16, 1);
    let library = Library::new(MUSIC);
    for (i, name) in ["1.bwf", "2.RF64"].iter().enumerate() {
        let wav = tagged(audio.wav(), i + 1);
        library.write(&format!("../rip/{name}"), wav);
    }
    library.jeeves(&IMPORT).unwrap();
    for number in 1..=2 {
        assert_holds(&track(&library, number), &audio);
    }
    let library = rip("1.wav", &tagged(audio.wav(), 1));
    library.write("../rip/2.W64", b"riff");
    fails(
        &library,
        "only FLAC, MP3, WAV, and AIFF can be imported: 2.W64",
    );
}

#[test]
fn sizes_of_64_bits() {
    let audio = Audio::new(8000, 24, 1);
    let data = audio.data();
    for id in [b"RF64", b"BW64"] {
        let mut sizes = [0; 28];
        sizes[8..16].copy_from_slice(&(data.len() as u64).to_le_bytes());
        let fmt = fmt(1, 8000, 24, 1);
        let mut wav =
            riff(&[(b"ds64", &sizes), (b"fmt ", &fmt), (b"data", &data)]);
        wav[..4].copy_from_slice(id);
        let at = wav.len() - data.len() - 4;
        wav[at..at + 4].fill(0xff);
        let mut wav = tagged(wav, 1);
        wav[4..8].fill(0xff);
        let library = rip("1.wav", &wav);
        let out = Server::new().run(&library, &IMPORT).unwrap();
        assert!(!out.contains("warning"), "{out}");
        assert_holds(&track(&library, 1), &audio);

        wav[20 + 8..20 + 16].copy_from_slice(&(5_u64 << 32).to_le_bytes());
        fails(
            &rip("1.wav", &wav),
            "it is cut short: its header says that it has 21474836480 bytes",
        );
    }
}

/// What isn't carried over is in the review, and padding isn't.
#[test]
fn other_parts_of_a_file() {
    // Both the audio and a part before it have an odd size.
    let mut audio = Audio::new(8000, 24, 1);
    audio.samples.pop();
    let data = audio.data();
    assert_eq!(data.len() % 2, 1);
    let id3 = named(1);
    let format = fmt(1, 8000, 24, 1);
    let parts: Chunks = &[
        (b"JUNK", b"abc"),
        (b"bext", &[7; 603]),
        (b"fmt ", &format),
        (b"fact", &[0; 4]),
        (b"data", &data),
        (b"cue ", &[0; 4]),
        (b"LIST", b"adtl"),
        (b"id3 ", &id3),
    ];
    let whole = riff(parts);
    let mut unpadded = Vec::new();
    for (id, content) in parts {
        unpadded.extend(*id);
        unpadded.extend((content.len() as u32).to_le_bytes());
        unpadded.extend(*content);
    }
    let unpadded = [&whole[..12], &unpadded].concat();
    let trailing = [&whole[..], &[0; 77]].concat();
    for (wav, rest) in [(whole, false), (unpadded, false), (trailing, true)] {
        let library = rip("1.wav", &wav);
        let out = Server::new().run(&library, &IMPORT).unwrap();
        for lost in ["WAV bext", "WAV cue", "WAV LIST adtl"] {
            let want = format!("{lost}:\n    - (data)\n");
            assert!(out.contains(&want), "{lost}: {out}");
        }
        for ignored in ["JUNK", "fact", "warning"] {
            assert!(!out.contains(ignored), "{out}");
        }
        let want = "WAV data at the end:\n    - (77 bytes)\n";
        assert_eq!(out.contains(want), rest, "{out}");
        assert_holds(&track(&library, 1), &audio);
        library.assert_settled();
    }
}

#[test]
fn texts_outside_of_id3_tags() {
    let audio = Audio::new(8000, 16, 1);
    let (format, data) = (fmt(1, 8000, 16, 1), audio.data());
    let info = chunks(
        &[
            (b"INAM", b"T1\0"),
            // Not UTF-8.
            (b"IART", b"Bj\xf6rk"),
            (b"IPRD", b"Another"),
            (b"ICRD", b"1997-09-22"),
            // What follows the end is left from something else.
            (b"IGNR", b"Pop\0\xff\0Rock\0"),
            (b"ICMT", b"\0junk"),
            (b"IPRT", b"7"),
            (b"ISFT", b"Ripper 1.0"),
        ],
        u32::to_le_bytes,
    );
    let info = [b"INFO", &info[..]].concat();
    // Of these, the ID3v2 tag has another album and the same title.
    let id3 = named(1);
    let wav = riff(&[
        (b"fmt ", &format),
        (b"LIST", &info),
        (b"data", &data),
        (b"id3 ", &id3),
    ]);
    let library = rip("1.wav", &wav);
    let out = library.jeeves(&IMPORT).unwrap();
    for lost in [
        "INFO IPRD:\n    - Another\n",
        "INFO IPRT:\n    - 7\n",
        "INFO ISFT:\n    - Ripper 1.0\n",
    ] {
        assert!(out.contains(lost), "{out}");
    }
    assert!(!out.contains("INFO INAM"), "{out}");
    assert!(!out.contains("junk") && !out.contains("Rock"), "{out}");
    let overrides = format!("{ALBUM} (1997)/.jeeves/overrides.toml");
    let overrides = library.read(&overrides);
    assert!(overrides.contains("genre = \"Pop\""), "{overrides}");
    let tags = library.tags(&format!("{ALBUM} (1997)/01. T1.flac"));
    for tag in ["ARTIST=Björk", "DATE=1997-09-22", "GENRE=Pop"] {
        assert!(tags.contains(&tag.into()), "{tags:?}");
    }
    library.assert_settled();

    let [comm, ssnd] = audio.aiff_chunks(None);
    let id3 = id3_without_title();
    let comments = b"\0\x02\0\0\0\0\0\0\0\x03One\0\0\0\0\0\0\x01\0\x03Two";
    let aiff = form(
        b"AIFF",
        &[
            (b"COMM", &comm),
            (b"NAME", b"Hunter"),
            (b"AUTH", b"Bj\xc3\xb6rk"),
            (b"(c) ", b"1997 X"),
            (b"COMT", comments),
            (b"MARK", b"\0\0"),
            (b"SSND", &ssnd),
            (b"ID3 ", &id3),
        ],
    );
    let library = rip("1.aiff", &aiff);
    let out = library.jeeves(&IMPORT).unwrap();
    assert!(out.contains("COPYRIGHT:\n    - 1997 X\n"), "{out}");
    assert!(out.contains("AIFF MARK:\n    - (data)\n"), "{out}");
    let tags = library.tags(&format!("{ALBUM}/01. Hunter.flac"));
    assert!(tags.contains(&"ARTIST=Björk".into()), "{tags:?}");
    // A track has one comment, so these are lost, but not unseen.
    assert!(out.contains("One") && out.contains("Two"), "{out}");
    library.assert_settled();
}

fn id3_without_title() -> Vec<u8> {
    id3(&[("TALB", "Album"), ("TPE2", "A"), ("TRCK", "1")])
}

/// Audio that is loud enough to measure, the same as in other tests.
fn quiet(tone: i64) -> Audio {
    let samples =
        (0..19_000).map(|i| if i == 0 { tone } else { i % 100 * 100 });
    Audio {
        rate: 44_100,
        depth: 16,
        channels: 1,
        samples: samples.collect(),
    }
}

const TARGET: &str = "The Band & Guest/Test Release (2001)";

/// The tags name the release, and TagLib wrote them.
#[test]
fn mixed_formats_on_two_discs() {
    let library = Library::new(MUSIC);
    let server = Server::new();
    let album = format!("MUSICBRAINZ_ALBUMID={ID}");
    let tags = [("MUSICBRAINZ_ALBUMID", ID), ("MOOD", "Sad")];
    // One FLAC, one MP3, and one of each new format in turn.
    for (new, content) in
        [("wav", quiet(3).wav()), ("AIFF", quiet(3).aiff(None))]
    {
        let _ = fs::remove_dir_all(library.root.join("../rip"));
        let _ = fs::remove_dir_all(library.root.join("The Band & Guest"));
        library.flac("../rip/CD1/01. first.flac", 1, &tags);
        library.mp3("../rip/CD1/02. second.mp3", 2, &tags);
        let third = format!("../rip/CD2/01. third.{new}");
        library.write(&third, &content);
        let path = library.root.join(&third);
        let tags = vec![album.clone(), "MOOD=Sad".into()];
        taglib("set", &path, tags);
        let cover = png(300, 300, 1);
        library.embed(&third, &[("Front Cover", &cover)]);
        let before = snapshot(&library.root.join("../rip"));

        let dry = ["import", "--dry-run", "../rip"];
        let path = fake(&library, "echo x >> ../encoded; exit 1");
        let mut import = server.command(&library, &dry);
        let out = import.env("PATH", path).output().unwrap();
        assert!(out.status.success(), "{out:?}");
        assert!(!library.exists("../encoded"), "a dry run doesn't encode");
        let review = String::from_utf8(out.stdout).unwrap();
        for want in [
            "1 file will be converted to FLAC\n",
            "1 file will be recompressed\n",
            "2.01. Third.flac",
            "+ 300x300 PNG",
            "REPLAYGAIN",
        ] {
            let there = review.contains(want);
            assert_eq!(there, want != "REPLAYGAIN", "{want}: {review}");
        }

        let import = ["import", "--yes", "../rip"];
        server.run(&library, &import).unwrap();
        assert_eq!(snapshot(&library.root.join("../rip")), before);
        library.assert_settled();
        let third = format!("{TARGET}/2.01. Third.flac");
        assert_holds(&library.root.join(&third), &quiet(3));
        let tags = library.tags(&third);
        for (name, value) in &GAINS[2..] {
            assert!(tags.contains(&format!("{name}={value}")), "{tags:?}");
        }
        assert!(tags.contains(&"TITLE=Third".into()), "{tags:?}");
        assert_eq!(library.covers(&third).len(), 1);
        let kept = fs::read(library.root.join(TARGET).join("cover.png"));
        assert_eq!(kept.unwrap(), cover);
        let lock = library.read(&format!("{TARGET}/.jeeves/lock.toml"));
        let name = "name = \"2.01. Third.flac\"\n";
        let hash = format!("hash = \"flac-md5:{}\"\n", quiet(3).md5());
        assert!(lock.contains(&format!("{name}{hash}")), "{lock}");
        assert!(library.exists(&format!("{TARGET}/1.02. Second.mp3")));
        let left = snapshot(&library.root.join(TARGET));
        assert_eq!(left.len(), 5, "{:?}", left.keys());
    }
}

/// The hash is that of the FLAC, so nothing is measured twice.
#[test]
fn gain_is_measured_before_converting() {
    let library = Library::new(MUSIC);
    for number in 1..=2 {
        let wav = tagged(quiet(number).wav(), number as usize);
        library.write(&format!("../rip/{number}.wav"), wav);
    }
    fs::create_dir_all(library.cache.parent().unwrap()).unwrap();
    // Nothing can be cached here, so measuring again would show.
    fs::write(&library.cache, "").unwrap();
    let args = ["import", "--keep-tags", "../rip"];
    let env = [("TERM", "xterm-256color")];
    let server = Server::new();
    let out = server.raw_terminal(&library, &args, "y\n", &env);
    let measured = "2 of 2: measuring A/Album";
    assert_eq!(out.matches(measured).count(), 1, "{out:?}");
    let converted = "2 of 2: converting A/Album";
    assert_eq!(out.matches(converted).count(), 1, "{out:?}");
    fs::remove_file(&library.cache).unwrap();
    library.assert_settled();
    let tags = library.tags(&format!("{ALBUM}/01. T1.flac"));
    for (name, value) in GAINS {
        assert!(tags.contains(&format!("{name}={value}")), "{tags:?}");
    }
}

/// With `art = "track"`, the only copy of each cover is the one in the file.
#[test]
fn pictures_are_carried_over() {
    let config = format!("{MUSIC}\n[normalize]\nart = \"track\"\n");
    for name in ["1.wav", "1.aiff"] {
        let library = Library::new(&config);
        let audio = quiet(1);
        let content = match name {
            "1.wav" => audio.wav(),
            _ => audio.aiff(None),
        };
        library.write(&format!("../rip/{name}"), tagged(content, 1));
        let cover = jpeg(200, 200, 1);
        let back = jpeg(210, 200, 2);
        let pictures = [("Front Cover", &cover[..]), ("Back Cover", &back)];
        library.embed(&format!("../rip/{name}"), &pictures);
        let out = library.jeeves(&IMPORT).unwrap();
        assert!(out.contains("back cover"), "{out}");
        let to = format!("{ALBUM}/01. T1.flac");
        assert_eq!(library.covers(&to), common::front(&cover));
        assert_holds(&track(&library, 1), &audio);
        library.assert_settled();
    }
}

/// The size of a picture in a FLAC has 24 bits.
#[test]
fn pictures_that_a_flac_cannot_hold() {
    let small = jpeg(200, 200, 1);
    let padded = |size: usize| {
        let mut image = small.clone();
        image.resize(size, 0);
        image
    };
    let limit = (1 << 24) - 1024;
    // What `embed` adds.
    const DESCRIPTION: usize = 4;
    let to = format!("{ALBUM}/01. T1.flac");
    let track_art = format!("{MUSIC}\n[normalize]\nart = \"track\"\n");
    for name in ["1.wav", "1.aiff"] {
        let content = match name {
            "1.wav" => quiet(1).wav(),
            _ => quiet(1).aiff(None),
        };
        let content = tagged(content, 1);
        let embed = |config: &str, pictures: &[(&str, &[u8])]| {
            let library = Library::new(config);
            library.write(&format!("../rip/{name}"), &content);
            library.embed(&format!("../rip/{name}"), pictures);
            library
        };

        // The original becomes the cover file, and the copy is smaller.
        let large = padded(limit + 1);
        let library = embed(MUSIC, &[("Front Cover", &large)]);
        library.jeeves(&IMPORT).unwrap();
        let kept = fs::read(library.root.join(ALBUM).join("cover.jpg"));
        assert!(kept.unwrap() == large);
        let covers = library.covers(&to);
        assert_eq!(covers.len(), 1);
        assert_ne!(covers, common::front(&large));
        library.assert_settled();

        // Here, the file would have to keep it until the copy is made.
        let library = embed(&track_art, &[("Front Cover", &large)]);
        let problem = format!(
            "{name}: its front cover takes {} bytes, but a FLAC can only hold \
             {limit}",
            limit + 1 + DESCRIPTION
        );
        fails(&library, &problem);
        let most = padded(limit - DESCRIPTION);
        let pictures = [("Front Cover", &most[..]), ("Back Cover", &large)];
        let library = embed(&track_art, &pictures);
        library.jeeves(&IMPORT).unwrap();
        assert_eq!(library.covers(&to), common::front(&most));
        library.assert_settled();

        // Without a cover, the file keeps its pictures.
        let library = embed(MUSIC, &[("Back Cover", &large)]);
        fails(&library, &format!("{name}: its back cover takes"));
    }
}

#[test]
fn a_very_large_id3_tag() {
    let mut wav = quiet(1).wav();
    let size = (64 << 20) + 2_u32;
    wav.extend(b"id3 ");
    wav.extend(size.to_le_bytes());
    wav.resize(wav.len() + size as usize, 0);
    let problem = "1.wav: its id3 part has 67108866 bytes, but only 67108864 \
                   can be read";
    fails(&rip("1.wav", &wav), problem);
}

/// `ebur128` panics at 16 Hz, and its filters need far more.
#[test]
fn sample_rates_that_are_too_low_to_measure() {
    let audio = |rate| Audio { rate, ..quiet(1) };
    for rate in [1, 10, 16, 17, 3363] {
        let problem = format!(
            "its sample rate is {rate} Hz, but loudness can only be measured \
             from 3364 Hz"
        );
        let wav = tagged(audio(rate).wav(), 1);
        fails(&rip("1.wav", &wav), &format!("1.wav: {problem}"));
        let library = Library::new(MUSIC);
        library.write("../a.wav", audio(rate).wav());
        library.write("../rip/1.flac", "");
        let [from, to] =
            ["../a.wav", "../rip/1.flac"].map(|path| library.root.join(path));
        let mut flac = Command::new("flac");
        flac.args(["-sf", "--lax", "-T", "TITLE=T1", "-T", "TRACKNUMBER=1"]);
        flac.args(["-T", "ALBUM=Album", "-T", "ALBUMARTIST=A", "-o"]);
        let out = flac.args([&to, &from]).output().unwrap();
        assert!(out.status.success(), "{out:?}");
        fails(&library, &format!("1.flac: {problem}"));
    }
    let library = rip("1.wav", &tagged(audio(3364).wav(), 1));
    library.jeeves(&IMPORT).unwrap();
    assert_holds(&track(&library, 1), &audio(3364));
}

#[test]
fn files_that_would_get_the_same_name() {
    let library = rip("01. x.wav", &quiet(1).wav());
    library.flac("../rip/01. x.flac", 2, &[]);
    library.flac("../rip/02. x.flac", 3, &[]);
    library.write("../rip/01. x.aiff", quiet(4).aiff(None));
    let server = Server::new();
    let before = everything(&library);
    let args = ["import", "--yes", "--metadata", ID, "../rip"];
    let err = server.run(&library, &args).unwrap_err();
    assert!(err.contains("no match: "), "{err}");
    assert!(err.contains("01. x.flac"), "{err}");
    fails(&library, "another file is disc 1, track 1 too: 01. x.flac");
    assert_eq!(everything(&library), before);

    // Tags can tell them apart.
    let library = Library::new(MUSIC);
    library.write("../rip/01.wav", tagged(quiet(1).wav(), 1));
    let tags = [("ALBUM", "Album"), ("ALBUMARTIST", "A"), ("TITLE", "T2")];
    let tags = [&tags[..], &[("TRACKNUMBER", "2")]].concat();
    library.flac("../rip/01.flac", 2, &tags);
    library.jeeves(&IMPORT).unwrap();
    assert_holds(&track(&library, 1), &quiet(1));
    assert_holds(&track(&library, 2), &quiet(2));
    library.assert_settled();
}

#[test]
fn a_failed_encoder_leaves_nothing() {
    let library = Library::new(MUSIC);
    // More than fits in a pipe, so `flac` can stop before all is written.
    let audio = Audio::new(48_000, 24, 2);
    for number in 1..=2 {
        let wav = tagged(audio.extensible(3, 0x30), number);
        library.write(&format!("../rip/{number}.wav"), wav);
    }
    let whole = "\"$FLAC\" \"$@\" || exit 1";
    let tag = "WAVEFORMATEXTENSIBLE_CHANNEL_MASK";
    for (script, problem) in [
        ("echo 'no space' >&2; exit 1", "`flac` failed: no space"),
        ("kill -9 $$", "`flac` was stopped by a signal"),
        ("exit 0", "`flac` stopped before the end of the audio"),
        ("cat > \"$to\"", "what `flac` made can't be used"),
        (
            "{ head -c 96104; cat > /dev/null; } | \"$FLAC\" \"$@\"",
            "`flac` changed the length",
        ),
        (
            &format!("{whole}; metaflac --remove-tag={tag} \"$to\""),
            "`flac` changed the speakers",
        ),
        (
            &format!("{whole}; metaflac --set-tag=MOOD=Sad \"$to\""),
            "converting it added metadata",
        ),
    ] {
        let path = fake(&library, script);
        let before = everything(&library);
        let mut import = library.command(&IMPORT);
        let out = import.env("PATH", path).output().unwrap();
        let err = String::from_utf8(out.stderr).unwrap();
        assert_eq!(out.status.code(), Some(1), "{script}: {err}");
        assert!(err.contains(problem), "{script}: {err}");
        assert!(err.contains(".wav: "), "{script}: {err}");
        assert_eq!(everything(&library), before, "{script}");
        assert!(!library.exists(".jeeves/import"), "{script}");
        assert!(!library.exists("A"), "{script}");
    }
    let mut import = library.command(&IMPORT);
    let out = import.env("PATH", "/nonexistent").output().unwrap();
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(err.contains("can't find `flac` on PATH\n"), "{err}");
    assert!(!library.exists("A") && !library.exists(".jeeves/import"));
}

#[test]
fn a_kill_while_converting_leaves_nothing() {
    let library = Library::new(MUSIC);
    library.write("../rip/1.wav", tagged(quiet(1).wav(), 1));
    library.write("../rip/2.aiff", tagged(quiet(2).aiff(None), 2));
    let path = fake(&library, "head -c 900 > \"$to\"; kill -9 $PPID");
    let mut import = library.command(&IMPORT);
    let out = import.env("PATH", path).output().unwrap();
    assert_eq!(out.status.signal(), Some(9), "{out:?}");
    assert!(!library.exists("A"));

    let mut at = 0;
    while !library.exists("A") {
        assert_eq!(library.jeeves(&["status"]).unwrap(), "0 items\n");
        at += 1;
        let mut import = library.command(&IMPORT);
        let import = import.env("JEEVES_CRASH_AT", at.to_string());
        let out = import.output().unwrap();
        let died = out.status.signal() == Some(9);
        assert!(died || out.status.success(), "{out:?}");
    }
    assert!(at > 6, "only {at} crash points");
    library.jeeves(&["fix", "--yes"]).unwrap();
    library.assert_settled();
    assert!(!library.exists(".jeeves/import"));
    for number in 1..=2 {
        let audio = quiet(number);
        assert_holds(&track(&library, number as usize), &audio);
    }
    let files = snapshot(&library.root.join(ALBUM));
    assert_eq!(files.len(), 4, "{:?}", files.keys());
}

/// In the library, they are files that Jeeves doesn't manage.
#[test]
fn only_an_import_converts() {
    let library = common::settled();
    let path = format!("{}/03. Extra.wav", common::ALBUM);
    library.write(&path, quiet(3).wav());
    let before = snapshot(&library.root);
    let out = library.command(&["fix", "--yes"]).output().unwrap();
    assert!(out.status.success(), "{out:?}");
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(err.contains("03. Extra.wav"), "{err}");
    assert_eq!(snapshot(&library.root), before);
}
