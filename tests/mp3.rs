//! `sync` into a synced library that holds MP3s.

mod common;

use std::collections::BTreeMap;
use std::f64::consts::TAU;
use std::fs::{self, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::{Duration, Instant};

use common::musicbrainz::Server;
use common::{Library, MUSIC, everything, front, jpeg, md5, snapshot};

const SYNC: [&str; 4] = ["-C", "../ipod", "sync", "--yes"];
const MANIFESTS: &str = "../ipod/.jeeves/manifest";

/// Sample rate, bits, and channels.
type Shape = (u32, u32, usize);
const CD: Shape = (44_100, 16, 2);

/// Long enough to have a loudness.
fn length(rate: u32) -> u32 {
    rate * 9 / 20 + 1
}

/// The pitch of a channel.
fn pitch(channel: usize) -> f64 {
    [440.0, 660.0][channel % 2]
}

/// Writes a FLAC without tags, and returns its MD5.
fn flac(path: &Path, (rate, bits, channels): Shape, level: f64) -> String {
    let full = f64::from(bits - 1).exp2() * level;
    let mut pcm = Vec::new();
    for i in 0..length(rate) {
        let time = f64::from(i) / f64::from(rate);
        for channel in 0..channels {
            let sample = (TAU * pitch(channel) * time).sin() * full;
            let bytes = (sample as i64).to_le_bytes();
            pcm.extend(&bytes[..bits.div_ceil(8) as usize]);
        }
    }
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    let raw = path.with_extension("raw");
    fs::write(&raw, pcm).unwrap();
    let out = Command::new("flac")
        .args(["--silent", "--lax", "--no-mid-side", "--force-raw-format"])
        .args(["--sign=signed", "--endian=little"])
        .arg(format!("--channels={channels}"))
        .arg(format!("--bps={bits}"))
        .arg(format!("--sample-rate={rate}"))
        .arg("-o")
        .args([path, &raw])
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    fs::remove_file(raw).unwrap();
    common::metaflac(path, &["--show-md5sum"]).trim().to_owned()
}

/// Adds an album with FLACs of these shapes, which `fix` hasn't seen.
fn album(library: &Library, folder: &str, name: &str, shapes: &[Shape]) {
    let mut lock = format!(
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"{name}\"\n\
         albumartist = \"A\"\n"
    );
    for (i, shape) in shapes.iter().enumerate() {
        let n = i + 1;
        let path = library.root.join(folder).join(format!("{n}.flac"));
        let md5 = flac(&path, *shape, 0.5 + n as f64 / 100.0);
        lock += &format!(
            "[file.\"1-{n:02}\"]\nname = \"{n}.flac\"\n\
             hash = \"flac-md5:{md5}\"\ntitle = \"T{n}\"\ndisc = 1\n\
             number = {n}\n"
        );
    }
    library.write(&format!("{folder}/.jeeves/lock.toml"), lock);
}

/// Makes an empty synced library that holds MP3s.
fn init(library: &Library, quality: u32) {
    fs::create_dir(library.root.join("../ipod")).unwrap();
    library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
    let path = "../ipod/.jeeves/library.toml";
    let text = library.read(path);
    let to = format!("convert = \"mp3-v{quality}\"");
    let new = text.replace("# convert = \"mp3-v0\"", &to);
    assert_ne!(new, text);
    library.write(path, new);
}

/// Two albums of two and one tracks.
fn archive() -> Library {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[CD, CD]);
    album(&library, "y", "Y", &[(48_000, 24, 1)]);
    init(&library, 0);
    library
}

/// The media in the synced library, by relative path.
fn media(library: &Library) -> BTreeMap<String, Vec<u8>> {
    let root = library.root.join("../ipod").canonicalize().unwrap();
    snapshot(&root)
        .into_iter()
        .map(|(path, data)| {
            let path = path.strip_prefix(&root).unwrap().to_str().unwrap();
            (path.to_owned(), data)
        })
        .filter(|(path, _)| !path.starts_with(".jeeves"))
        .collect()
}

fn paths(library: &Library) -> Vec<String> {
    media(library).into_keys().collect()
}

fn manifests(library: &Library) -> Vec<String> {
    let dir = library.root.join(MANIFESTS);
    if !dir.exists() {
        return vec![];
    }
    let texts = snapshot(&dir).into_values();
    texts.map(|text| String::from_utf8(text).unwrap()).collect()
}

/// Runs a command with this PATH, and returns whether it worked, its output,
/// and its errors.
fn run_with(
    library: &Library,
    path: Option<&str>,
    args: &[&str],
) -> (bool, String, String) {
    let mut command = library.command(args);
    if let Some(path) = path {
        command.env("PATH", path);
    }
    let out = command.output().unwrap();
    assert!(matches!(out.status.code(), Some(0 | 1)), "{out:?}");
    (
        out.status.success(),
        String::from_utf8(out.stdout).unwrap(),
        String::from_utf8(out.stderr).unwrap(),
    )
}

fn run(library: &Library, args: &[&str]) -> (bool, String, String) {
    run_with(library, None, args)
}

/// Checks that syncing again does nothing, even without an encoder.
fn assert_synced(library: &Library) {
    let before = everything(library);
    let (ok, out, err) = run_with(library, Some("/nonexistent"), &SYNC);
    assert_eq!((ok, &out[..], &err[..]), (true, "no changes\n", ""));
    assert_eq!(everything(library), before);
}

/// Puts another `lame` first on the PATH. It runs `script` for encoding, with
/// the real one as `$LAME` and the output as `$to`.
fn fake(library: &Library, script: &str) -> String {
    let path = std::env::var("PATH").unwrap();
    let real = std::env::split_paths(&path).map(|dir| dir.join("lame"));
    let real = real.into_iter().find(|path| path.exists()).unwrap();
    let text = format!(
        "#!/bin/sh\nLAME='{}'\n\
         [ \"$1\" = --version ] && {{ echo 'LAME 64bits version 9.9 (x)'; \
         exit; }}\n\
         for to; do :; done\n{script}\n",
        real.display()
    );
    // A shell from a killed run can still be reading the last one.
    let _ = fs::remove_file(library.root.join("../bin/lame"));
    library.write("../bin/lame", text);
    let dir = library.root.join("../bin");
    fs::set_permissions(dir.join("lame"), Permissions::from_mode(0o755))
        .unwrap();
    format!("{}:{path}", dir.display())
}

/// The sample rate, channels, and samples of an MP3 according to `lame`, with
/// what its encoder added left out.
fn decode(path: &Path) -> (u32, usize, Vec<Vec<i16>>) {
    let out = Command::new("lame")
        .args(["--decode", "--silent"])
        .arg(path)
        .arg("-")
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    let wav = out.stdout;
    let channels = usize::from(u16::from_le_bytes([wav[22], wav[23]]));
    let rate = u32::from_le_bytes(wav[24..28].try_into().unwrap());
    let (samples, _) = wav[44..].as_chunks();
    let samples: Vec<_> =
        samples.iter().map(|b| i16::from_le_bytes(*b)).collect();
    let plane = |i| samples.iter().skip(i).step_by(channels).copied().collect();
    (rate, channels, (0..channels).map(plane).collect())
}

/// Checks that a tone has this pitch and level.
fn assert_tone(samples: &[i16], rate: u32, pitch: f64, level: f64) {
    let time = samples.len() as f64 / f64::from(rate);
    let crossings = samples.windows(2).filter(|w| (w[0] < 0) != (w[1] < 0));
    let crossings = crossings.count() as f64;
    assert!((crossings - 2.0 * pitch * time).abs() < 5.0, "{crossings}");
    let power: f64 = samples.iter().map(|s| f64::from(*s).powi(2)).sum();
    let rms = (power / samples.len() as f64).sqrt() / 32768.0;
    let want = level / 2_f64.sqrt();
    assert!((rms - want).abs() < want * 0.1, "{rms} {want}");
}

#[test]
fn every_kind_of_flac() {
    let shapes = [
        (44_100, 8, 2),
        CD,
        (44_100, 16, 1),
        (44_100, 24, 2),
        (44_100, 32, 2),
        (48_000, 24, 2),
        (64_000, 16, 2),
        (88_200, 24, 2),
        (96_000, 24, 1),
        (176_400, 24, 2),
        (192_000, 24, 2),
        (192_000, 16, 1),
        (8000, 8, 1),
        (8000, 16, 2),
        (9000, 16, 1),
        (11_025, 16, 2),
        (16_000, 16, 1),
        (22_050, 16, 2),
        (32_000, 16, 2),
        (44_056, 16, 2),
    ];
    for (quality, lowest) in [(0, 48_000), (9, 22_050)] {
        let library = Library::new(MUSIC);
        album(&library, "x", "X", &shapes);
        init(&library, quality);
        let before = snapshot(&library.root);
        let (ok, out, err) = run(&library, &SYNC);
        assert!(ok, "{err}");
        assert!(
            out.starts_with(&format!(
                "A/X: convert 20 files to mp3-v{quality}\n\n\
                 1 item: convert 20 files to mp3-v{quality}, "
            )),
            "{out}"
        );
        assert!(out.contains(" before converting\nneeds about "), "{out}");
        assert!(out.ends_with(" are free\nsynced 1 item\n"), "{out}");
        assert_eq!(snapshot(&library.root), before, "the source changed");
        assert_synced(&library);
        for (i, (from, _, channels)) in shapes.into_iter().enumerate() {
            let n = i + 1;
            let path = format!("../ipod/A/X/{n:02}. T{n}.mp3");
            let (rate, found, planes) = decode(&library.root.join(path));
            assert_eq!(found, channels, "{n}");
            assert!(rate <= lowest.max(rate.min(from)), "{n}: {rate}");
            let want =
                f64::from(length(from)) * f64::from(rate) / f64::from(from);
            for (channel, samples) in planes.iter().enumerate() {
                assert!((samples.len() as f64 - want).abs() < 2.5, "{n}");
                let level = 0.5 + n as f64 / 100.0;
                assert_tone(samples, rate, pitch(channel), level);
            }
        }
    }
}

/// The audio is what LAME makes from the samples at their own depth.
#[test]
fn the_encoder_gets_the_exact_samples() {
    let library = Library::new(MUSIC);
    let shapes = [CD, (44_100, 24, 2), (44_100, 16, 1)];
    album(&library, "x", "X", &shapes);
    init(&library, 2);
    let mut command = library.command(&SYNC);
    // Options from there would be used too.
    let out = command.env("LAMEOPT", "-V 9 --lowpass 5").output().unwrap();
    assert!(out.status.success(), "{out:?}");
    for (i, (_, bits, channels)) in shapes.into_iter().enumerate() {
        let n = i + 1;
        let raw = library.root.join("../raw");
        let out = Command::new("flac")
            .args(["-ds", "--force-raw-format", "--endian=little"])
            .args(["--sign=signed", "-f", "-o"])
            .arg(&raw)
            .arg(library.root.join(format!("x/{n}.flac")))
            .status();
        assert!(out.unwrap().success());
        let want = library.root.join("../want.mp3");
        let lame = Command::new("lame")
            .args(["--silent", "-r", "-s", "44.1", "--signed"])
            .args(["--little-endian", "--bitwidth", &bits.to_string()])
            .args(["-m", if channels == 1 { "m" } else { "j" }])
            .args(["--noreplaygain", "-V", "2"])
            .args([&raw, &want])
            .status();
        assert!(lame.unwrap().success());
        let want = fs::read(want).unwrap();
        let path = format!("../ipod/A/X/{n:02}. T{n}.mp3");
        let got = fs::read(library.root.join(path)).unwrap();
        assert!(got.ends_with(&want), "{n}");
        let hash = format!("hash = \"mpeg-md5:{}\"", md5(&want));
        assert!(manifests(&library)[0].contains(&hash), "{n}");
    }
}

#[test]
fn tags_and_covers_are_what_fix_would_write() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[CD, (96_000, 24, 1)]);
    // The MP3 is copied. Its cover is only described when all files have it.
    library.mp3("x/3.mp3", 1, &[("TITLE", "old"), ("ENCODER", "x")]);
    let lock = library.read("x/.jeeves/lock.toml");
    library.write(
        "x/.jeeves/lock.toml",
        lock + "[file.\"2-01\"]\nname = \"3.mp3\"\nhash = \"mpeg-md5:00\"\n\
                title = \"T3\"\ndisc = 2\nnumber = 1\n",
    );
    library.correct_hash("x");
    library.write(
        "x/.jeeves/overrides.toml",
        "[item]\ngenre = \"Pop\"\n[file.\"1-01\"]\n\
         title = \"-V9 'Ós' $(x) \\\"q\\\" \\n;\"\nlyrics = \"a\\nb\"\n",
    );
    let cover = jpeg(300, 300, 1);
    library.write("x/cover.jpg", &cover);
    init(&library, 5);
    let sync = |fixed: bool| {
        let before = snapshot(&library.root);
        let (ok, out, err) = run(&library, &SYNC);
        assert!(ok, "{err}");
        let want = "A/X: convert 2 files to mp3-v5, copy 1 file\n";
        assert!(out.starts_with(want), "{fixed}: {out}");
        assert_eq!(snapshot(&library.root), before);
        assert_synced(&library);
        media(&library)
    };
    let early = sync(false);
    let names: Vec<_> = early.keys().map(String::as_str).collect();
    let odd = "A/X/1.01. _V9 'Ós' $(x) 'q' ;.mp3";
    let odd = names.iter().find(|n| n.contains("1.01")).unwrap_or(&odd);
    assert_eq!(names.len(), 3, "{names:?}");
    assert!(odd.contains("'Ós' $(x) 'q'"), "{odd}");

    // Afterwards, every file in the archive has the cover already.
    library.jeeves(&["fix", "--yes"]).unwrap();
    for dir in ["A", ".jeeves/manifest"] {
        fs::remove_dir_all(library.root.join("../ipod").join(dir)).unwrap();
    }
    assert_eq!(sync(true), early);

    let mut archive: Vec<_> = snapshot(&library.root.join("A/X"))
        .into_keys()
        .filter(|path| !path.to_str().unwrap().contains(".jeeves"))
        .filter(|path| path.file_name().unwrap() != "cover.jpg")
        .collect();
    archive.sort();
    for (name, from) in early.keys().zip(archive) {
        let from = from.to_str().unwrap();
        let mut want = library.tags(from);
        let total = |want: &mut Vec<String>, number: &str, total: &str| {
            let at = want.iter().position(|t| t.starts_with(total)).unwrap();
            let of = want.remove(at).split_off(total.len());
            let number = want.iter_mut().find(|t| t.starts_with(number));
            *number.unwrap() += &format!("/{of}");
        };
        total(&mut want, "TRACKNUMBER=", "TRACKTOTAL=");
        total(&mut want, "DISCNUMBER=", "DISCTOTAL=");
        let copy = format!("../ipod/{name}");
        assert_eq!(library.tags(&copy), want);
        // Loudness is that of the source.
        assert_eq!(want.iter().filter(|t| t.starts_with("REPLAY")).count(), 4);
        assert_eq!(library.covers(&copy), front(&cover));
    }

    let manifest = manifests(&library).pop().unwrap();
    for (part, times) in [
        ("\nmade = \"mp3-v5\"\nencoder = \"LAME ", 2),
        ("\nmade = \"copy\"\nsize = ", 1),
        ("\nsource = \"flac-md5:", 2),
        ("\nsource = \"mpeg-md5:", 1),
        ("\nhash = \"mpeg-md5:", 3),
    ] {
        assert_eq!(manifest.matches(part).count(), times, "{manifest}");
    }
}

/// Every synced library writes MP3s the same way.
#[test]
fn convert_makes_no_difference_to_copies() {
    let library = Library::new(MUSIC);
    let back = jpeg(100, 100, 2);
    for n in 1..=2 {
        library.mp3(&format!("x/{n}.mp3"), n, &[("ENCODER", "x")]);
        library.embed(&format!("x/{n}.mp3"), &[("Back Cover", &back)]);
    }
    let file = |n| {
        format!(
            "[file.\"1-0{n}\"]\nname = \"{n}.mp3\"\nhash = \"mpeg-md5:{n:032}\"\n\
             title = \"T{n}\"\ndisc = 1\nnumber = {n}\n"
        )
    };
    let head = "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"X\"\n\
                albumartist = \"A\"\n";
    let lock = format!("{head}{}{}", file(1), file(2));
    library.write("x/.jeeves/lock.toml", lock);
    library.correct_hash("x");
    library.correct_hash("x");
    let cover = jpeg(300, 300, 1);
    library.write("x/cover.jpg", &cover);
    library.jeeves(&["fix", "--yes"]).unwrap();
    init(&library, 0);
    let config = "../ipod/.jeeves/library.toml";
    let on = library.read(config);
    let off = on.replace("convert", "# convert");
    let copies = ["A/X/01. T1.mp3", "A/X/02. T2.mp3"];
    let reset = || {
        for dir in ["A", ".jeeves/manifest"] {
            let dir = library.root.join("../ipod").join(dir);
            fs::remove_dir_all(dir).unwrap();
        }
    };

    let mut made = Vec::new();
    for (first, second) in [(&on, &off), (&off, &on)] {
        library.write(config, first);
        library.jeeves(&SYNC).unwrap();
        assert_eq!(paths(&library), copies);
        for text in [first, second, first] {
            library.write(config, text);
            assert_synced(&library);
            // Another time means that the file is read.
            for path in copies {
                let copy = library.root.join("../ipod").join(path);
                let content = fs::read(&copy).unwrap();
                fs::write(&copy, content).unwrap();
            }
            assert_eq!(library.jeeves(&SYNC).unwrap(), "no changes\n");
            assert_synced(&library);
        }
        made.push(media(&library));
        reset();
    }
    assert_eq!(made[0], made[1]);
    let tags = library.tags("A/X/02. T2.mp3");
    for tag in [
        "TRACKNUMBER=2",
        "TRACKTOTAL=2",
        "DISCNUMBER=1",
        "DISCTOTAL=1",
    ] {
        assert!(tags.contains(&tag.into()), "{tag}: {tags:?}");
    }

    // Files that are like that already are copied byte for byte.
    for (path, content) in &made[0] {
        library.write(path, content);
    }
    for text in [&on, &off] {
        library.write(config, text);
        library.jeeves(&SYNC).unwrap();
        assert_eq!(media(&library), made[0]);
        let path = "../ipod/A/X/02. T2.mp3";
        let tags = library.tags(path);
        for tag in ["TRACKNUMBER=2/2", "DISCNUMBER=1/1"] {
            assert!(tags.contains(&tag.into()), "{tag}: {tags:?}");
        }
        // Totals in tags of their own are an edit.
        let mut tags = tags;
        tags.retain(|tag| !tag.starts_with("TRACKNUMBER="));
        tags.extend(["TRACKNUMBER=2".into(), "TRACKTOTAL=2".into()]);
        common::taglib("set", &library.root.join(path), tags);
        let out = library.jeeves(&SYNC).unwrap();
        let want = "A/X: undo changes made here (1 edited): change tags of 1 \
                    file\n";
        assert!(out.starts_with(want), "{out}");
        assert_synced(&library);
        assert_eq!(library.covers(path), front(&cover));
        reset();
    }
}

/// Without a cover, `fix` leaves the other pictures alone.
#[test]
fn pictures_that_fix_keeps_are_converted() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[CD, CD]);
    let (one, two) = (jpeg(100, 100, 1), jpeg(120, 120, 2));
    let pictures: [(&str, &[u8]); 2] =
        [("Back Cover", &one), ("Back Cover", &two)];
    library.embed("x/1.flac", &pictures);
    // One without a description or type of image.
    let odd = library.root.join("../odd.jpg");
    fs::write(&odd, &one).unwrap();
    common::metaflac(
        &library.root.join("x/2.flac"),
        &[&format!(
            "--import-picture-from=4|image/jpeg||100x100x24|{}",
            odd.display()
        )],
    );
    init(&library, 0);
    library.jeeves(&SYNC).unwrap();
    assert_synced(&library);
    let covers = library.covers("../ipod/A/X/01. T1.mp3");
    let hashes: Vec<_> = covers
        .iter()
        .map(|c| c.rsplit(' ').next().unwrap())
        .collect();
    assert_eq!(hashes, [md5(&one), md5(&two)]);
    assert_eq!(library.covers("../ipod/A/X/02. T2.mp3").len(), 1);
}

#[test]
fn what_an_mp3_cannot_hold_is_an_error() {
    let library = archive();
    album(&library, "surround", "Surround", &[CD, (48_000, 16, 6)]);
    album(&library, "fast", "Fast", &[(352_800, 24, 2)]);
    album(&library, "faster", "Faster", &[(384_000, 24, 1)]);
    album(&library, "slow", "Slow", &[(7999, 16, 1)]);
    let want = [
        "error: fast/1.flac: has a sample rate of 352800 Hz, but `lame` can \
         only convert 8000 to 192000 Hz",
        "error: faster/1.flac: has a sample rate of 384000 Hz, but `lame` can \
         only convert 8000 to 192000 Hz",
        "error: slow/1.flac: has a sample rate of 7999 Hz, but `lame` can \
         only convert 8000 to 192000 Hz",
        "error: surround/2.flac: has 6 channels, but an MP3 can only have 2",
    ];
    let before = everything(&library);
    let args = ["-C", "../ipod", "sync", "--dry-run"];
    let path = fake(&library, "echo encoded > ../encoded; exit 1");
    let faked = everything(&library);
    let (ok, out, err) = run_with(&library, Some(&path), &args);
    assert!(!ok);
    assert_eq!(err.lines().collect::<Vec<_>>(), want);
    assert!(out.contains("A/X: convert 2 files to mp3-v0\n"), "{out}");
    assert_eq!(everything(&library), faked, "a dry run wrote something");
    fs::remove_dir_all(library.root.join("../bin")).unwrap();
    assert_eq!(everything(&library), before);

    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert_eq!(err.lines().collect::<Vec<_>>(), want);
    assert!(out.ends_with("synced 2 items\n"), "{out}");
    let synced = ["A/X/01. T1.mp3", "A/X/02. T2.mp3", "A/Y/01. T1.mp3"];
    assert_eq!(paths(&library), synced);

    let (ok, out, err) = run(&library, &SYNC);
    assert_eq!((ok, &out[..]), (false, "no changes\n"));
    assert_eq!(err.lines().collect::<Vec<_>>(), want);
}

#[test]
fn files_that_get_the_same_name_are_errors() {
    let library = archive();
    album(&library, "z", "Z", &[CD]);
    library.mp3("z/1.mp3", 1, &[]);
    let lock = library.read("z/.jeeves/lock.toml");
    library.write(
        "z/.jeeves/lock.toml",
        lock + "[file.\"2-01\"]\nname = \"1.mp3\"\nhash = \"mpeg-md5:00\"\n\
                title = \"T1\"\nnumber = 1\n",
    );
    library.correct_hash("z");
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 2 items\n"), "{out}");
    let want = "1-01 and 2-01 would both be named 01. T1.mp3";
    assert!(err.starts_with("error: z: can't be named here"), "{err}");
    assert!(err.contains(want), "{err}");
}

#[test]
fn an_encoder_that_fails_leaves_nothing() {
    let library = archive();
    let other = library.root.join("../other.mp3");
    library.mp3("../other.mp3", 1, &[]);
    let whole = "\"$LAME\" \"$@\" || exit 1";
    let with = |replaced: &str| {
        format!("{} \"$@\"", replaced.replace("LAME", "\"$LAME\""))
    };
    let cut = |size: &str| {
        format!(
            "{whole}; head {size} \"$to\" > \"$to.t\"; mv \"$to.t\" \"$to\""
        )
    };
    for (script, problem) in [
        (
            "cat > /dev/null; echo 'no space' >&2; exit 1",
            "failed: no space",
        ),
        ("echo 'no space' >&2; exit 1", "`lame` failed: no space"),
        (
            "head -c 9000 > \"$to\"; exit 0",
            "stopped before the end|made can't be used",
        ),
        (
            "printf x > \"$to\"; kill -9 $$",
            "`lame` was stopped by a signal",
        ),
        ("cat > /dev/null", "what `lame` made can't be used: "),
        (
            "cat > /dev/null; : > \"$to\"",
            "what `lame` made can't be used: ",
        ),
        ("cat > \"$to\"", "what `lame` made can't be used: "),
        // It gets only a part of the input, and says that all is well.
        (
            &format!("head -c 50000 | {}; cat > /dev/null", with("LAME")),
            "stopped before the end|samples instead of",
        ),
        // Its output is cut.
        (&cut("-c 2500"), "size isn't the one in its header"),
        (&cut("-c -1"), "size isn't the one in its header"),
        // The header was made for the cut one.
        (
            &format!(
                "head -c 40000 > \"$to.raw\"; cat > /dev/null; {} \
                 < \"$to.raw\"; rm \"$to.raw\"",
                with("LAME")
            ),
            "samples instead of",
        ),
        // A hole in the middle.
        (
            &format!(
                "{whole}; dd if=/dev/zero of=\"$to\" bs=1 seek=1500 \
                 count=900 conv=notrunc 2> /dev/null"
            ),
            "samples instead of|the audio is damaged",
        ),
        // Its header, which says how long it is, is gone.
        (
            &format!(
                "{whole}; dd if=/dev/zero of=\"$to\" bs=1 seek=4 count=200 \
                 conv=notrunc 2> /dev/null"
            ),
            "size isn't the one in its header|can't be used",
        ),
        (
            &format!("cat > /dev/null; cp '{}' \"$to\"", other.display()),
            "it has 1 channels instead of 2|samples instead of",
        ),
        (
            &with("LAME --resample 8"),
            "it has a sample rate of 8000 Hz",
        ),
    ] {
        let path = fake(&library, script);
        let before = everything(&library);
        let (ok, out, err) = run_with(&library, Some(&path), &SYNC);
        assert!(!ok, "{script}");
        assert!(out.ends_with("synced 0 items\n"), "{script}: {out}");
        let errors: Vec<_> = err.lines().collect();
        assert_eq!(errors.len(), 2, "{script}: {err}");
        assert!(errors[0].starts_with("error: x/"), "{script}: {err}");
        assert!(
            errors[1].starts_with("error: y/1.flac: "),
            "{script}: {err}"
        );
        for error in errors {
            let found = problem.split('|').any(|p| error.contains(p));
            assert!(found, "{script}: {error}");
        }
        fs::remove_dir(library.root.join(MANIFESTS)).unwrap();
        assert_eq!(everything(&library), before, "{script}");
    }
    library.jeeves(&SYNC).unwrap();
    assert_synced(&library);
}

#[test]
fn an_encoder_that_hangs_is_stopped() {
    let library = archive();
    let path = fake(&library, "exec 0<&-; exec sleep 1000");
    let started = Instant::now();
    let (ok, _, err) = run_with(&library, Some(&path), &SYNC);
    assert!(!ok);
    assert_eq!(err.matches("stopped before the end").count(), 2, "{err}");
    assert!(started.elapsed() < Duration::from_secs(60));
    assert_eq!(paths(&library), [""; 0]);
    assert!(!library.exists("../ipod/.jeeves/staging"));
}

#[test]
fn an_error_in_one_item_does_not_stop_the_others() {
    let library = archive();
    for i in 0..20 {
        album(&library, &format!("more/{i}"), &format!("M{i}"), &[CD, CD]);
    }
    // Only the mono file fails.
    let path = fake(
        &library,
        "case \"$*\" in *'-m m'*) exit 1;; esac; exec \"$LAME\" \"$@\"",
    );
    let (ok, out, err) = run_with(&library, Some(&path), &SYNC);
    assert!(!ok);
    assert_eq!(err, "error: y/1.flac: `lame` failed: \n");
    assert!(out.ends_with("synced 21 items\n"), "{out}");
    assert_eq!(paths(&library).len(), 42);

    // Damage in the source is only seen by decoding it.
    let bad = library.root.join("y/1.flac");
    let good = fs::read(&bad).unwrap();
    let mut data = good.clone();
    let at = data.len() - 500;
    data[at] ^= 0x55;
    fs::write(&bad, data).unwrap();
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 0 items\n"), "{out}");
    assert_eq!(err, "error: y/1.flac: the audio is damaged\n");
    fs::write(&bad, good).unwrap();
    let out = library.jeeves(&SYNC).unwrap();
    assert!(out.starts_with("A/Y: convert 1 file to mp3-v0\n"), "{out}");
    assert!(out.ends_with("synced 1 item\n"), "{out}");
    assert_synced(&library);
}

#[test]
fn a_missing_encoder_is_one_error_before_the_review() {
    let library = archive();
    let before = everything(&library);
    for args in [&SYNC[..], &["-C", "../ipod", "sync", "--dry-run"]] {
        let nowhere = Some("/nonexistent");
        let (ok, out, err) = run_with(&library, nowhere, args);
        assert_eq!((ok, &out[..]), (false, ""));
        assert_eq!(err, "error: can't find `lame` on PATH\n");
        assert_eq!(everything(&library), before);
    }
    let path = fake(&library, "");
    library.write("../bin/lame", "#!/bin/sh\necho hello\n");
    let (ok, out, err) = run_with(&library, Some(&path), &SYNC);
    assert_eq!((ok, &out[..]), (false, ""));
    assert_eq!(err, "error: `lame --version` doesn't say its version\n");
}

#[test]
fn only_other_settings_make_a_file_outdated() {
    let library = archive();
    library.jeeves(&SYNC).unwrap();
    // A new version of LAME doesn't.
    let path = fake(&library, "exit 1");
    let (ok, out, err) = run_with(&library, Some(&path), &SYNC);
    assert_eq!((ok, &out[..], &err[..]), (true, "no changes\n", ""));
    // Neither does another time, if the content is the same.
    let copy = library.root.join("../ipod/A/Y/01. T1.mp3");
    let content = fs::read(&copy).unwrap();
    fs::write(&copy, &content).unwrap();
    assert_eq!(library.jeeves(&SYNC).unwrap(), "no changes\n");
    assert_synced(&library);

    let config = "../ipod/.jeeves/library.toml";
    let text = library.read(config);
    for (to, step) in [
        (
            text.replace("mp3-v0", "mp3-v2"),
            "convert 3 files to mp3-v2",
        ),
        (text.replace("convert", "# convert"), "copy 3 files"),
        (text, "convert 3 files to mp3-v0"),
    ] {
        library.write(config, to);
        let out = library.jeeves(&SYNC).unwrap();
        assert!(out.contains(&format!("\n2 items: {step}, ")), "{out}");
        assert_synced(&library);
    }
}

#[test]
fn a_kill_at_any_point_is_recovered_from() {
    let library = archive();
    let source = snapshot(&library.root);
    library.jeeves(&SYNC).unwrap();
    let want = media(&library);
    let ipod = library.root.join("../ipod");
    let settings = library.read("../ipod/.jeeves/library.toml");
    let reset = || {
        fs::remove_dir_all(&ipod).unwrap();
        library.write("../ipod/.jeeves/library.toml", &settings);
    };
    let check = |at: u32| {
        assert_eq!(snapshot(&library.root), source, "{at}");
        // An item is there completely or not at all.
        let now = media(&library);
        assert!(now.iter().all(|(p, data)| want[p] == *data), "{at}");
        for (folder, count) in [("A/X/", 2), ("A/Y/", 1)] {
            let found = now.keys().filter(|p| p.starts_with(folder)).count();
            assert!([0, count].contains(&found), "{at}");
        }
        now
    };
    let resume = |at: u32| {
        let done = check(at);
        // Whatever is finished isn't encoded again.
        let log = library.root.join("../log");
        fs::write(&log, "").unwrap();
        let script =
            format!("echo x >> '{}'; exec \"$LAME\" \"$@\"", log.display());
        let path = fake(&library, &script);
        let (ok, _, err) = run_with(&library, Some(&path), &SYNC);
        assert!(ok, "{at}: {err}");
        let encoded = fs::read_to_string(&log).unwrap().lines().count();
        assert_eq!(encoded, want.len() - done.len(), "{at}");
        assert_eq!(check(at), want, "{at}");
        assert!(!ipod.join(".jeeves/staging").exists(), "{at}");
        assert_eq!(manifests(&library).len(), 2, "{at}");
        !done.is_empty()
    };
    let (mut at, mut resumed) = (0, 0);
    loop {
        at += 1;
        reset();
        let mut command = library.command(&SYNC);
        command.env("JEEVES_CRASH_AT", at.to_string());
        let out = command.output().unwrap();
        if out.status.success() {
            break;
        }
        assert_eq!(out.status.signal(), Some(9), "{at}: {out:?}");
        resumed += u32::from(resume(at));
    }
    assert!(at > 10, "{at}");
    assert!(resumed > 0);

    // While the encoder runs, which may go on for a moment.
    reset();
    let path = fake(
        &library,
        "head -c 9000 > \"$to\"; kill -9 $PPID; exec \"$LAME\" \"$@\"",
    );
    let mut command = library.command(&SYNC);
    let out = command.env("PATH", path).output().unwrap();
    assert_eq!(out.status.signal(), Some(9), "{out:?}");
    assert_eq!(check(0), BTreeMap::new());
    resume(0);
}

#[test]
fn odd_folders_and_the_question() {
    let library = Library::new(MUSIC);
    let folder = "-x 'y' $(z)\n\"é\" %s";
    album(&library, folder, "日本 -V 9 & `é`", &[CD]);
    init(&library, 0);
    let args = ["-C", "../ipod", "sync"];
    let before = everything(&library);
    let server = Server::new();
    let out = server.type_into(&library, &args, "\n");
    assert!(out.contains("Sync these files? [y/N] "), "{out}");
    assert!(out.contains("nothing was changed"), "{out}");
    assert_eq!(everything(&library), before);
    library.jeeves(&SYNC).unwrap();
    assert_eq!(paths(&library), ["A/日本 -V 9 & `é`/01. T1.mp3"]);
    assert_synced(&library);
}

#[test]
fn a_source_that_changes_while_it_is_encoded() {
    let library = archive();
    let from: PathBuf = library.root.join("y/1.flac");
    let path = fake(
        &library,
        &format!(
            "case \"$*\" in *'-m m'*) touch '{}';; esac; \
             exec \"$LAME\" \"$@\"",
            from.display()
        ),
    );
    let (ok, out, err) = run_with(&library, Some(&path), &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 1 item\n"), "{out}");
    assert!(err.contains("y/1.flac: changed since it was read"), "{err}");
    library.jeeves(&SYNC).unwrap();
    assert_synced(&library);
}
