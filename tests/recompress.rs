//! Recompressing FLACs on import: that nothing but the size changes, and that
//! nothing is left when it goes wrong.

mod common;

use std::f64::consts::TAU;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::Command;

use common::musicbrainz::{ID, OTHER, Server};
use common::{Library, MUSIC, jpeg, snapshot, taglib};

const ALBUM: &str = "A/Album";
const IMPORT: [&str; 4] = ["import", "--yes", "--keep-tags", "../rip"];

/// The encoder settings that leave the most to gain.
const FAST: [&str; 1] = ["-0"];

/// Sample rate, bits, and channels.
type Shape = (u32, u32, usize);
const CD: Shape = (44_100, 16, 2);

fn raw_format((rate, bits, channels): Shape) -> Vec<String> {
    vec![
        "--force-raw-format".into(),
        "--sign=signed".into(),
        "--endian=little".into(),
        format!("--channels={channels}"),
        format!("--bps={bits}"),
        format!("--sample-rate={rate}"),
    ]
}

/// Half a second of audio at full scale. The channels are alike, so that
/// encoding them together helps.
fn pcm((rate, bits, channels): Shape, pitch: f64) -> Vec<u8> {
    let full = f64::from(bits - 1).exp2();
    let mut noise = 1_u32;
    let mut out = Vec::new();
    for i in 0..rate / 2 {
        noise = noise.wrapping_mul(1_664_525).wrapping_add(1_013_904_223);
        let time = f64::from(i) / f64::from(rate);
        let sine = (TAU * pitch * time).sin() * 0.99;
        for channel in 0..channels {
            let hiss = f64::from(noise >> 16) / 65536.0 * 0.01;
            let level = 1.0 - channel as f64 * 0.01;
            let sample = ((sine + hiss) * level * full) as i64;
            out.extend(&sample.to_le_bytes()[..bits.div_ceil(8) as usize]);
        }
    }
    out
}

/// Encodes raw audio with tags that can name an item.
fn encode(path: &Path, pcm: &[u8], shape: Shape, number: usize, args: &[&str]) {
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let raw = path.parent().unwrap().join("raw.tmp");
    fs::write(&raw, pcm).unwrap();
    let out = Command::new("flac")
        .args(["--silent", "--lax"])
        .args(args)
        .args(raw_format(shape))
        .args(["-T", "ALBUM=Album", "-T", "ALBUMARTIST=A"])
        .arg(format!("--tag=TITLE=T{number}"))
        .arg(format!("--tag=TRACKNUMBER={number}"))
        .arg("-o")
        .args([path, &raw])
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    fs::remove_file(raw).unwrap();
}

/// A rip of one track.
fn rip(name: &str, shape: Shape, args: &[&str]) -> (Library, PathBuf) {
    let library = Library::new(MUSIC);
    let path = library.root.join("../rip").join(name);
    encode(&path, &pcm(shape, 440.0), shape, 1, args);
    (library, path)
}

fn track(library: &Library, number: usize) -> PathBuf {
    let name = format!("{number:02}. T{number}.flac");
    library.root.join(ALBUM).join(name)
}

/// What a file sounds like, according to `flac`.
fn decode(path: &Path) -> Vec<u8> {
    let out = Command::new("flac")
        .args(["-dcs"])
        .arg(path)
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    // What comes before this only describes it.
    let data = out.stdout.windows(4).position(|at| at == b"data").unwrap();
    out.stdout[data + 8..].to_vec()
}

fn metaflac(path: &Path, args: &[&str]) -> String {
    let out = Command::new("metaflac")
        .args(args)
        .arg(path)
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    String::from_utf8_lossy(&out.stdout).into_owned()
}

/// Sample rate, bits, channels, length, and MD5.
fn header(path: &Path) -> String {
    let args = [
        "--show-sample-rate",
        "--show-bps",
        "--show-channels",
        "--show-total-samples",
        "--show-md5sum",
    ];
    metaflac(path, &args)
}

/// The type and content of each metadata block, and the encoded audio.
fn parts(path: &Path) -> (Vec<(u8, Vec<u8>)>, Vec<u8>) {
    let file = fs::read(path).unwrap();
    let mut blocks = Vec::new();
    let mut at = 4;
    loop {
        let (ty, last) = (file[at] & 0x7f, file[at] & 0x80 != 0);
        let size = [0, file[at + 1], file[at + 2], file[at + 3]];
        let end = at + 4 + u32::from_be_bytes(size) as usize;
        blocks.push((ty, file[at + 4..end].to_vec()));
        at = end;
        if last {
            return (blocks, file[at..].to_vec());
        }
    }
}

fn frames(path: &Path) -> Vec<u8> {
    parts(path).1
}

/// Imports a rip whose only track has to get smaller.
fn assert_shrinks(library: &Library, from: &Path) {
    let before = fs::read(from).unwrap();
    let out = library.jeeves(&IMPORT).unwrap();
    assert!(out.contains("\nsaved "), "{out}");
    assert_eq!(fs::read(from).unwrap(), before, "the input is left alone");
    let to = track(library, 1);
    assert_eq!(decode(&to), decode(from));
    assert!(frames(&to).len() < before.len());
    library.assert_settled();
}

/// Puts another `flac` first on the PATH. It runs `script` for encoding, with
/// the real one as `$FLAC` and the last two paths as `$from` and `$to`, and
/// passes everything else on.
fn fake(library: &Library, script: &str) -> String {
    let path = std::env::var("PATH").unwrap();
    let real = std::env::split_paths(&path).map(|dir| dir.join("flac"));
    let real = real.into_iter().find(|path| path.exists()).unwrap();
    let dir = library.root.join("../bin");
    fs::create_dir_all(&dir).unwrap();
    let text = format!(
        "#!/bin/sh\nFLAC='{}'\n[ \"$2\" = -8 ] || exec \"$FLAC\" \"$@\"\n\
         to=$5\n{script}\n",
        real.display()
    );
    let flac = dir.join("flac");
    fs::write(&flac, text).unwrap();
    fs::set_permissions(&flac, fs::Permissions::from_mode(0o755)).unwrap();
    format!("{}:{path}", dir.display())
}

/// Everything but the cache.
fn everything(library: &Library) -> Vec<(PathBuf, Vec<u8>)> {
    let base = library.root.parent().unwrap();
    let files = snapshot(base).into_iter();
    files
        .filter(|(path, _)| !path.starts_with(&library.cache))
        .collect()
}

#[test]
fn flacs_are_recompressed_and_mp3s_are_not() {
    let library = Library::new(MUSIC);
    let rip = library.root.join("../rip");
    // The name of one looks like an option.
    let names = ["-8 'one' \"$x\" *.flac", "2\\\t; two.FLAC"];
    for (i, name) in names.iter().enumerate() {
        let pcm = pcm(CD, 440.0 * (i + 1) as f64);
        encode(&rip.join(name), &pcm, CD, i + 1, &FAST);
    }
    let tags = [
        ("ALBUM", "Album"),
        ("ALBUMARTIST", "A"),
        ("TITLE", "T3"),
        ("TRACKNUMBER", "3"),
    ];
    library.mp3("../rip/3.mp3", 3, &tags);
    let before = snapshot(&rip);

    let dry = ["import", "--dry-run", "--keep-tags", "../rip"];
    let path = fake(&library, "echo encoded >> ../encoded; exit 1");
    let out = library.command(&dry).env("PATH", path).output().unwrap();
    assert!(out.status.success(), "{out:?}");
    assert!(!library.exists("../encoded"), "a dry run doesn't encode");
    let review = String::from_utf8(out.stdout).unwrap();
    let line = "\n2 files will be recompressed\n";
    assert!(review.contains(line), "{review}");

    let server = Server::new();
    fs::remove_dir_all(&library.cache).unwrap();
    // Nothing can be cached here, so measuring again would show.
    fs::write(&library.cache, "").unwrap();
    let args = ["import", "--keep-tags", "../rip"];
    let env = [("TERM", "xterm-256color")];
    let out = server.raw_terminal(&library, &args, "y\n", &env);
    let saved = out.split_once("imported A/Album").expect(&out).1;
    assert!(saved.contains("saved "), "{out:?}");
    let progress = "2 of 2: converting A/Album";
    assert_eq!(out.matches(progress).count(), 1, "{out:?}");
    let measured = "3 of 3: measuring A/Album";
    assert_eq!(out.matches(measured).count(), 1, "{out:?}");
    fs::remove_file(&library.cache).unwrap();
    library.assert_settled();
    assert_eq!(snapshot(&rip), before);

    for (i, name) in names.iter().enumerate() {
        let (from, to) = (rip.join(name), track(&library, i + 1));
        assert_eq!(header(&to), header(&from));
        assert_eq!(decode(&to), decode(&from));
        // It is what `flac -8` makes.
        let best = library.root.join("../best.flac");
        encode(&best, &decode(&from), CD, 1, &["-8", "--force"]);
        assert_eq!(frames(&to), frames(&best));
        assert!(frames(&best).len() < frames(&from).len());
    }
    let lock = library.read(&format!("{ALBUM}/.jeeves/lock.toml"));
    let md5 = metaflac(&rip.join(names[0]), &["--show-md5sum"]);
    let hash = format!("hash = \"flac-md5:{}\"", md5.trim());
    assert!(lock.contains(&hash), "{lock}");
    let mp3 = |path: &Path| {
        let file = fs::read(path).unwrap();
        file[file.len() - 1000..].to_vec()
    };
    let to = library.root.join(ALBUM).join("03. T3.mp3");
    // TagLib put an ID3v1 tag at the end, which isn't kept.
    let from = fs::read(rip.join("3.mp3")).unwrap();
    assert_eq!(mp3(&to), from[from.len() - 1128..from.len() - 128]);
}

#[test]
fn every_shape_of_audio() {
    for shape in [
        (192_000, 24, 2),
        (48_000, 24, 6),
        (44_100, 16, 8),
        (8_000, 8, 1),
        (44_100, 32, 1),
        (44_100, 32, 2),
        // Not a rate that the FLAC Subset has.
        (98_765, 24, 2),
    ] {
        eprintln!("{shape:?}");
        let (library, from) = rip("1.flac", shape, &FAST);
        assert_shrinks(&library, &from);
        assert_eq!(header(&track(&library, 1)), header(&from));
    }
}

/// These come from WAVs that say how many of the bits count, and which speakers
/// the channels are for.
#[test]
fn extensible_wavs() {
    for (bits, mask) in [(20_u16, 0x3_u32), (24, 0x33), (12, 0x107)] {
        let channels = mask.count_ones() as usize;
        let size = bits.div_ceil(8);
        let mut pcm = pcm((48_000, size as u32 * 8, channels), 440.0);
        // The bits that don't count have to be 0.
        for sample in pcm.chunks_mut(size as usize) {
            sample[0] &= 0xff << (size * 8 - bits);
        }
        let mut wav = b"RIFF".to_vec();
        wav.extend((pcm.len() as u32 + 60).to_le_bytes());
        wav.extend(b"WAVEfmt \x28\0\0\0\xfe\xff");
        wav.extend((channels as u16).to_le_bytes());
        wav.extend(48_000_u32.to_le_bytes());
        let frame = size * channels as u16;
        wav.extend((48_000 * u32::from(frame)).to_le_bytes());
        wav.extend(frame.to_le_bytes());
        wav.extend((size * 8).to_le_bytes());
        wav.extend(22_u16.to_le_bytes());
        wav.extend(bits.to_le_bytes());
        wav.extend(mask.to_le_bytes());
        wav.extend(b"\x01\0\0\0\0\0\x10\0\x80\0\0\xaa\0\x38\x9b\x71data");
        wav.extend((pcm.len() as u32).to_le_bytes());
        wav.extend(pcm);

        let library = Library::new(MUSIC);
        library.write("../a.wav", wav);
        library.write("../rip/x", "");
        let from = library.root.join("../rip/1.flac");
        let out = Command::new("flac")
            .args(["-0s", "-T", "ALBUM=Album", "-T", "ALBUMARTIST=A"])
            .args(["-T", "TITLE=T1", "-T", "TRACKNUMBER=1", "-o"])
            .args([&from, &library.root.join("../a.wav")])
            .output()
            .unwrap();
        assert!(out.status.success(), "{out:?}");
        let masked = |path: &Path| {
            let tag = "--show-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK";
            metaflac(path, &[tag])
        };
        let dry = ["import", "--dry-run", "--keep-tags", "../rip"];
        let review = library.jeeves(&dry).unwrap();
        assert!(!review.contains("CHANNEL_MASK"), "{review}");
        assert_shrinks(&library, &from);
        let to = track(&library, 1);
        // `flac` saves this one, since it isn't the usual one.
        let want = masked(&from);
        assert!(mask != 0x107 || want.ends_with("=0x0107\n"), "{want}");
        assert_eq!(masked(&to), want);
        metaflac(&to, &["--remove-tag=TITLE", "--set-tag=MOOD=Sad"]);
        let fixed = library.fix(".");
        assert!(fixed.contains("MOOD") && !fixed.contains("MASK"), "{fixed}");
        assert_eq!(masked(&to), want);
        assert_eq!(header(&to), header(&from));
        assert_eq!(header(&to).lines().nth(1), Some(&*bits.to_string()));
    }
}

/// The decoder can't read these, so the error has to say so.
#[test]
fn joined_channels_of_32_bits() {
    let (library, path) = rip("1.flac", (44_100, 32, 2), &["-8"]);
    let before = everything(&library);
    let err = library.jeeves(&IMPORT).unwrap_err();
    let want = "32-bit audio with joined channels can't be read";
    assert!(err.contains(want), "{err}");
    assert_eq!(everything(&library), before);
    assert!(path.exists());
}

#[test]
fn a_sample_rate_that_cannot_be_read() {
    let (library, _) = rip("1.flac", (655_360, 16, 1), &FAST);
    let before = everything(&library);
    let err = library.jeeves(&IMPORT).unwrap_err();
    let want = "1.flac: its sample rate is 655360 Hz, but only 655350 Hz or \
                less can be read";
    assert!(err.contains(want), "{err}");
    assert_eq!(everything(&library), before);

    let (library, from) = rip("1.flac", (655_350, 16, 1), &FAST);
    assert_shrinks(&library, &from);
}

/// Blocks that hold more than tags and pictures stay, and need no mention.
#[test]
fn other_metadata_is_kept() {
    let library = Library::new(MUSIC);
    let sheet = "FILE \"x\" WAVE\n  TRACK 01 AUDIO\n    ISRC ABCDE1234567\n    \
                 INDEX 01 00:00:00\n  TRACK 02 AUDIO\n    INDEX 01 00:00:10\n";
    library.write("../a.cue", sheet);
    let sheet = library.root.join("../a.cue");
    let sheet = format!("--cuesheet={}", sheet.display());
    // A WAV with a chunk that `flac` doesn't know.
    let raw = library.root.join("../a.flac");
    encode(&raw, &pcm(CD, 440.0), CD, 1, &FAST);
    let wav = library.root.join("../a.wav");
    let flac = |args: &[&str], to: &Path, from: &Path| {
        let mut flac = Command::new("flac");
        let out = flac.args(args).arg("-o").args([to, from]).output();
        let out = out.unwrap();
        assert!(out.status.success(), "{out:?}");
    };
    flac(&["-ds"], &wav, &raw);
    let mut content = fs::read(&wav).unwrap();
    content.extend(b"bext\x04\0\0\0abcd");
    let size = content.len() as u32 - 8;
    content[4..8].copy_from_slice(&size.to_le_bytes());
    fs::write(&wav, &content).unwrap();
    let path = library.root.join("../rip/1.flac");
    library.write("../rip/note.txt", "");
    let args = [
        "-0",
        "--no-padding",
        "--keep-foreign-metadata",
        &sheet,
        "--tag=ALBUM=Album",
        "--tag=ALBUMARTIST=A",
        "--tag=TITLE=T1",
        "--tag=TRACKNUMBER=1",
    ];
    flac(&args, &path, &wav);
    let cover = jpeg(100, 100, 1);
    library.embed("../rip/1.flac", &[("Front Cover", &cover)]);

    // The application blocks and the cue sheet.
    let kept = |path: &Path| {
        let mut blocks = parts(path).0;
        blocks.retain(|(ty, _)| matches!(ty, 2 | 5));
        blocks
    };
    let before = kept(&path);
    assert_eq!(before.len(), 5, "{before:?}");

    assert_shrinks(&library, &path);
    let to = track(&library, 1);
    assert_eq!(kept(&to), before);
    let to = format!("{ALBUM}/01. T1.flac");
    assert_eq!(library.covers(&to), common::front(&cover));
    // `flac` can still make the WAV again.
    let again = library.root.join("../again.wav");
    let to = track(&library, 1);
    flac(&["-ds", "--keep-foreign-metadata"], &again, &to);
    assert_eq!(fs::read(again).unwrap(), content);
}

/// `flac` doesn't recompress a file with an ID3v2 tag in front.
#[test]
fn an_id3v2_tag_in_front_is_removed() {
    let mut tag = b"ID3\x04\0\0\0\0\0\x23".to_vec();
    tag.extend(b"TIT2\0\0\0\x05\0\0\x03Lost");
    tag.extend(b"GEOB\0\0\0\x0a\0\0\0a/b\0c\0d\0e");
    let (library, path) = rip("1.flac", CD, &FAST);
    let plain = fs::read(&path).unwrap();
    fs::write(&path, [&tag[..], &plain].concat()).unwrap();
    let out = library.jeeves(&IMPORT).unwrap();
    assert!(out.contains("ID3v2 TITLE:\n    - Lost\n"), "{out}");
    assert!(out.contains("ID3v2 GEOB:\n    - (data)\n"), "{out}");
    assert!(out.contains("\nsaved "), "{out}");
    let to = track(&library, 1);
    assert!(fs::read(&to).unwrap().starts_with(b"fLaC"));
    library.write("../plain.flac", plain);
    let plain = library.root.join("../plain.flac");
    assert_eq!(decode(&to), decode(&plain));
    library.assert_settled();

    // The same in front of a file that is in the library already.
    let good = fs::read(&to).unwrap();
    fs::write(&to, [&tag[..], &good].concat()).unwrap();
    let out = library.fix(".");
    assert!(out.contains("ID3v2 TITLE:\n    - Lost\n"), "{out}");
    assert!(out.contains("ID3v2 GEOB:\n    - (data)\n"), "{out}");
    assert_eq!(fs::read(&to).unwrap(), good);
}

#[test]
fn a_larger_result_is_kept() {
    // More than the best standard level does.
    let better = ["-8", "-e", "-p", "-l", "32", "-b", "16384"];
    let (library, path) = rip("1.flac", CD, &better);
    let out = library.jeeves(&IMPORT).unwrap();
    assert!(out.ends_with("imported A/Album\n"), "{out}");
    let best = library.root.join("../best.flac");
    encode(&best, &pcm(CD, 440.0), CD, 1, &["-8"]);
    let to = frames(&track(&library, 1));
    assert_eq!(to, frames(&best));
    assert!(to.len() > frames(&path).len());
    library.assert_settled();
}

/// Changes the header of a FLAC.
fn patch(path: &Path, change: impl Fn(&mut [u8])) {
    let mut file = fs::read(path).unwrap();
    change(&mut file[8..42]);
    fs::write(path, file).unwrap();
}

#[test]
fn a_flac_without_an_md5() {
    let (library, path) = rip("1.flac", CD, &FAST);
    let md5 = common::md5(&pcm(CD, 440.0));
    let whole = fs::read(&path).unwrap();
    let forget = |path: &Path| patch(path, |info| info[18..].fill(0));
    forget(&path);
    assert_shrinks(&library, &path);
    let lock = library.read(&format!("{ALBUM}/.jeeves/lock.toml"));
    assert!(lock.contains(&format!("flac-md5:{md5}")), "{lock}");

    // Another program can have written one in the library.
    let to = track(&library, 1);
    forget(&to);
    library.assert_settled();
    fs::remove_dir_all(&library.cache).unwrap();
    library.assert_settled();
    // Its audio is still told apart from another file's.
    let other = pcm(CD, 550.0);
    fs::remove_file(&to).unwrap();
    encode(&to, &other, CD, 1, &FAST);
    forget(&to);
    let err = library.run(ALBUM).unwrap_err();
    assert!(err.contains(&common::md5(&other)), "{err}");

    // Damage shows without an MD5 too.
    let (library, path) = rip("1.flac", CD, &FAST);
    fs::write(&path, &whole[..whole.len() - 1000]).unwrap();
    forget(&path);
    let before = everything(&library);
    let err = library.jeeves(&IMPORT).unwrap_err();
    assert!(err.contains("the audio is damaged"), "{err}");
    assert_eq!(everything(&library), before);
}

/// `flac` doesn't recompress these as they are.
#[test]
fn a_flac_that_does_not_say_its_length() {
    let id3 = b"ID3\x04\0\0\0\0\0\x0a\0\0\0\0\0\0\0\0\0\0";
    for (tag, md5) in [(&b""[..], true), (b"", false), (id3, true)] {
        let (library, path) = rip("1.flac", CD, &FAST);
        let whole = header(&path);
        forget(&path, md5);
        let plain = fs::read(&path).unwrap();
        fs::write(&path, [tag, &plain].concat()).unwrap();
        let out = library.jeeves(&IMPORT).unwrap();
        assert!(out.contains("\nsaved "), "{out}");
        assert_eq!(fs::read(&path).unwrap(), [tag, &plain].concat());
        assert_eq!(header(&track(&library, 1)), whole);
        assert_eq!(decode(&track(&library, 1)), pcm(CD, 440.0));
        library.assert_settled();
    }
}

/// Makes a FLAC say neither how long it is nor, if `md5` isn't set, its MD5.
fn forget(path: &Path, md5: bool) {
    patch(path, |info| {
        info[13] &= 0xf0;
        info[14..18].fill(0);
        if !md5 {
            info[18..].fill(0);
        }
    });
}

/// Where each frame of a FLAC starts.
fn offsets(path: &Path) -> Vec<usize> {
    let analysis = path.with_extension("ana");
    let out = Command::new("flac")
        .args(["-as", "-o"])
        .args([&analysis, path])
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    let text = fs::read_to_string(&analysis).unwrap();
    fs::remove_file(analysis).unwrap();
    let offset = |line: &str| {
        let offset = line.split_once("\toffset=")?.1;
        offset.split('\t').next()?.parse().ok()
    };
    text.lines().filter_map(offset).collect()
}

const UNSURE: &str = "warning: can't tell whether 1.flac is complete\n";

/// The samples are counted, so that the length can still be compared.
#[test]
fn a_cut_flac_that_does_not_say_its_length() {
    let (library, path) = rip("1.flac", CD, &FAST);
    let whole = fs::read(&path).unwrap();
    let starts = offsets(&path);
    fs::write(&path, &whole[..starts[starts.len() - 1]]).unwrap();
    forget(&path, false);

    let server = Server::new();
    let release = common::musicbrainz::release();
    let long = release.replacen("\"length\": 100", "\"length\": 65000", 1);
    server.set(ID, &long);
    let dry = ["import", "--dry-run", "--metadata", ID, "../rip"];
    let warning = "warning: 1-01 is 0:00 long, but should be 1:05\n";
    let out = server.run(&library, &dry).unwrap();
    assert!(out.contains(warning), "{out}");
    assert!(!out.contains(UNSURE), "{out}");
    // An entry that doesn't say either is no help.
    let mut unknown: serde_json::Value =
        serde_json::from_str(&release).unwrap();
    let track = &mut unknown["media"][0]["tracks"][0];
    track["length"] = serde_json::Value::Null;
    track["recording"]["length"] = serde_json::Value::Null;
    server.set(ID, &unknown.to_string());
    let out = server.run(&library, &dry).unwrap();
    assert!(out.contains(UNSURE), "{out}");

    let dry = ["import", "--dry-run", "--keep-tags", "../rip"];
    let out = server.run(&library, &dry).unwrap();
    assert!(out.contains(UNSURE), "{out}");

    // With an MD5, only the length has to be counted.
    fs::write(&path, &whole).unwrap();
    forget(&path, true);
    let out = server.run(&library, &dry).unwrap();
    assert!(!out.contains("warning: "), "{out}");
    server.set(ID, &long);
    let args = ["import", "--yes", "--metadata", ID, "../rip"];
    let out = server.run(&library, &args).unwrap();
    let warning = "warning: 1-01 is 0:01 long, but should be 1:05\n";
    assert!(out.contains(warning), "{out}");
    library.assert_settled();

    // The same for a file that is in the library already.
    let to = library.root.join("The Band & Guest/Test Release (2001)");
    let to = to.join("1.01. First.flac");
    forget(&to, true);
    server.set(OTHER, &long.replace(ID, OTHER));
    let args = ["update", "--dry-run", "--metadata", OTHER];
    let args = [&args[..], &[to.parent().unwrap().to_str().unwrap()]].concat();
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains(warning), "{out}");
}

/// Only the numbers of the frames show these.
#[test]
fn a_flac_with_frames_missing_or_added() {
    let (library, path) = rip("1.flac", CD, &FAST);
    let whole = fs::read(&path).unwrap();
    let starts = offsets(&path);
    let (first, second) = (starts[0], starts[1]);
    for (what, content) in [
        (
            "no first frame",
            [&whole[..first], &whole[second..]].concat(),
        ),
        (
            "no second frame",
            [&whole[..second], &whole[starts[2]..]].concat(),
        ),
        ("two files", [&whole[..], &whole].concat()),
        ("the audio twice", [&whole[..], &whole[first..]].concat()),
        ("a cut frame", whole[..whole.len() - 100].to_vec()),
    ] {
        fs::write(&path, content).unwrap();
        forget(&path, false);
        let before = everything(&library);
        let err = library.jeeves(&IMPORT).unwrap_err();
        let want = "rip/1.flac: the audio is damaged\n";
        assert!(err.contains(want), "{what}: {err}");
        assert_eq!(err.matches("1.flac").count(), 1, "{what}: {err}");
        assert_eq!(everything(&library), before, "{what}");
    }
}

/// The name is in the message once, whatever the command.
#[test]
fn errors_from_hashing_name_the_file() {
    let (library, path) = rip("1.flac", CD, &FAST);
    library.jeeves(&IMPORT).unwrap();
    let to = track(&library, 1);
    for path in [&path, &to] {
        let whole = fs::read(path).unwrap();
        let start = offsets(path)[1];
        fs::write(path, [&whole[..start], &whole[start + 9..]].concat())
            .unwrap();
        patch(path, |info| info[18..].fill(0));
    }
    for (args, name) in [
        (
            &["import", "--dry-run", "--keep-tags", "../rip"][..],
            "1.flac",
        ),
        (&["status"], "01. T1.flac"),
        (&["fix", "--yes"], "01. T1.flac"),
    ] {
        let err = library.jeeves(args).unwrap_err();
        let want = format!("/{name}: the audio is damaged\n");
        assert!(err.contains(&want), "{args:?}: {err}");
        assert_eq!(err.matches(name).count(), 1, "{args:?}: {err}");
    }
}

#[test]
fn a_failed_encoder_leaves_nothing() {
    let library = Library::new(MUSIC);
    for number in 1..=3 {
        let path = library.root.join(format!("../rip/{number}.flac"));
        encode(&path, &pcm(CD, 440.0), CD, number, &FAST);
    }
    let other = library.root.join("../other.flac");
    encode(&other, &pcm(CD, 550.0), CD, 1, &["-8"]);
    // The same samples, played faster.
    let faster = library.root.join("../faster.flac");
    encode(&faster, &pcm(CD, 440.0), (48_000, 16, 2), 1, &["-8"]);
    let zeros = library.root.join("../zeros.flac");
    encode(&zeros, &pcm(CD, 440.0), CD, 1, &["-8"]);
    patch(&zeros, |info| info[18..].fill(0));

    let whole = "\"$FLAC\" \"$@\" || exit 1";
    for (script, problem) in [
        ("echo 'no space' >&2; exit 1", "`flac` failed: no space"),
        ("head -c 9000 > \"$to\"; exit 1", "`flac` failed"),
        (
            "printf x > \"$to\"; kill -9 $$",
            "`flac` was stopped by a signal",
        ),
        ("exit 0", "what `flac` made can't be used"),
        (": > \"$to\"", "what `flac` made can't be used"),
        ("cat > \"$to\"; printf junk >> \"$to\"", ""),
        (
            &format!(
                "{whole}; head -c 20000 \"$to\" > \"$to.t\"; mv \"$to.t\" \"$to\""
            ),
            "the audio is damaged",
        ),
        (
            &format!("cp '{}' \"$to\"", other.display()),
            "`flac` changed the audio",
        ),
        (
            &format!("cp '{}' \"$to\"", faster.display()),
            "`flac` changed the format of the audio",
        ),
        (
            &format!("cp '{}' \"$to\"", zeros.display()),
            "`flac` changed the audio",
        ),
        (
            &format!("{whole}; metaflac --remove-tag=TITLE \"$to\""),
            "`flac` changed the tags",
        ),
        (
            &format!(
                "{whole}; metaflac \
                 --set-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK=0x4 \"$to\""
            ),
            "`flac` changed the tags",
        ),
    ] {
        let path = fake(&library, script);
        let before = everything(&library);
        let mut import = library.command(&IMPORT);
        let out = import.env("PATH", path).output().unwrap();
        let err = String::from_utf8(out.stderr).unwrap();
        assert_eq!(out.status.code(), Some(1), "{script}: {err}");
        assert!(err.contains(problem), "{script}: {err}");
        assert!(err.contains(".flac: "), "{script}: {err}");
        assert_eq!(everything(&library), before, "{script}");
        assert!(!library.exists(".jeeves/import"), "{script}");
        assert!(!library.exists("A"), "{script}");
    }

    let before = everything(&library);
    let mut import = library.command(&IMPORT);
    let out = import.env("PATH", "/nonexistent").output().unwrap();
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(err.contains("can't find `flac` on PATH\n"), "{err}");
    assert_eq!(out.status.code(), Some(1));
    assert_eq!(everything(&library), before);
    assert!(!library.exists(".jeeves/import"));

    library.jeeves(&IMPORT).unwrap();
    library.assert_settled();
}

#[test]
fn a_kill_while_recompressing_leaves_nothing() {
    let library = Library::new(MUSIC);
    for number in 1..=2 {
        let path = library.root.join(format!("../rip/{number}.flac"));
        encode(&path, &pcm(CD, 440.0), CD, number, &FAST);
    }
    let path = fake(&library, "head -c 9000 > \"$to\"; kill -9 $PPID");
    let mut import = library.command(&IMPORT);
    let out = import.env("PATH", path).output().unwrap();
    assert_eq!(out.status.signal(), Some(9), "{out:?}");
    assert!(!library.exists("A"));
    assert_eq!(library.jeeves(&["status"]).unwrap(), "0 items\n");

    // Importing again replaces what is left in the staging folder. This also
    // dies between recompressing and the end.
    let mut at = 0;
    while !library.exists("A") {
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
        let from = library.root.join(format!("../rip/{number}.flac"));
        assert_eq!(decode(&track(&library, number)), decode(&from));
    }
}

/// What was approved is what was read, tags included.
#[test]
fn an_input_that_changes_while_it_is_copied() {
    let (library, path) = rip("1.flac", CD, &FAST);
    let other = library.root.join("../other.flac");
    fs::copy(&path, &other).unwrap();
    taglib("set", &other, vec!["ALBUM=Album".into(), "MOOD=Sad".into()]);
    // The copy is tested before it is read.
    let script = "";
    let env = fake(&library, script);
    let flac = library.root.join("../bin/flac");
    let text = fs::read_to_string(&flac).unwrap();
    let swap = format!(
        "[ \"$1\" = --test ] && cat '{}' > \"$4\"\n[",
        other.display()
    );
    fs::write(&flac, text.replacen('[', &swap, 1)).unwrap();
    let mut import = library.command(&IMPORT);
    let out = import.env("PATH", env).output().unwrap();
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(err.contains("changed since it was read"), "{err}");
    assert!(!library.exists(".jeeves/import") && !library.exists("A"));
}

/// `fix` and `update` leave the audio as it is.
#[test]
fn only_an_import_recompresses() {
    let library = common::settled();
    let path = library.root.join(common::ALBUM).join("01. So What.flac");
    let shape = (44_100, 16, 1);
    let audio = decode(&path);
    fs::remove_file(&path).unwrap();
    encode(&path, &audio, shape, 1, &FAST);
    let before = frames(&path);
    library.fix(".");
    assert_eq!(frames(&path), before);
}
