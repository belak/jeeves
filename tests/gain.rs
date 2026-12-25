//! ReplayGain: that values agree with `rsgain`, and when they are measured.

mod common;

use std::collections::BTreeMap;
use std::f64::consts::TAU;
use std::fs;
use std::path::Path;
use std::process::Command;

use common::musicbrainz::Server;
use common::{Library, MUSIC, md5, snapshot, taglib};

/// How audio is stored: samples a second, bits, and channels.
type Shape = (u32, u32, usize);

const CD: Shape = (44_100, 16, 2);

/// A sample from -1 to 1, by its time in seconds and channel.
type Sound = Box<dyn FnMut(f64, usize) -> f64>;

/// What is louder than 1 is clipped.
fn sine(level: f64, pitch: f64) -> Sound {
    Box::new(move |time, _| level * (TAU * pitch * time).sin())
}

fn noise(level: f64) -> Sound {
    let mut state = 1_u32;
    Box::new(move |_, _| {
        state ^= state << 13;
        state ^= state >> 17;
        state ^= state << 5;
        level * (f64::from(state) / f64::from(u32::MAX) * 2.0 - 1.0)
    })
}

/// A sine in one channel only.
fn only(channel: usize) -> Sound {
    let mut sine = sine(0.2, 1000.0);
    Box::new(move |time, c| match c == channel {
        true => sine(time, c),
        false => 0.0,
    })
}

struct Track {
    name: &'static str,
    shape: Shape,
    seconds: f64,
    sound: Sound,
}

fn track(name: &'static str, shape: Shape, sound: Sound) -> Track {
    Track {
        name,
        shape,
        seconds: 1.5,
        sound,
    }
}

/// Encodes a track in the format that its name says.
fn encode(path: &Path, track: &mut Track) {
    let (rate, bits, channels) = track.shape;
    let full = f64::from(1 << (bits - 1));
    let mut pcm = Vec::new();
    for i in 0..(track.seconds * f64::from(rate)) as u32 {
        for channel in 0..channels {
            let time = f64::from(i) / f64::from(rate);
            let sample = (track.sound)(time, channel) * full;
            let sample = sample.round().clamp(-full, full - 1.0) as i32;
            pcm.extend(&sample.to_le_bytes()[..bits as usize / 8]);
        }
    }
    let raw = path.with_extension("raw");
    fs::create_dir_all(path.parent().unwrap()).unwrap();
    fs::write(&raw, pcm).unwrap();
    let mut encoder;
    if path.extension().unwrap() == "mp3" {
        encoder = Command::new("lame");
        encoder
            .args(["--silent", "-r", "-V2", "--bitwidth", &bits.to_string()])
            .args(["-s", &(f64::from(rate) / 1000.0).to_string()])
            .args(["-m", if channels == 1 { "m" } else { "j" }]);
    } else {
        encoder = Command::new("flac");
        encoder
            .args(["--silent", "--force", "--force-raw-format"])
            .args(["--sign=signed", "--endian=little"])
            .arg(format!("--channels={channels}"))
            .arg(format!("--bps={bits}"))
            .arg(format!("--sample-rate={rate}"));
    }
    if path.extension().unwrap() == "mp3" {
        encoder.args([&raw, path]);
    } else {
        encoder.arg("-o").args([path, &raw]);
    }
    assert!(encoder.status().unwrap().success());
    fs::remove_file(raw).unwrap();
}

/// The content hash of a file that was just encoded.
fn hash(path: &Path) -> String {
    if path.extension().unwrap() == "mp3" {
        // It has no tags yet, so all of it is audio.
        return format!("mpeg-md5:{}", md5(&fs::read(path).unwrap()));
    }
    let mut metaflac = Command::new("metaflac");
    let out = metaflac.arg("--show-md5sum").arg(path).output().unwrap();
    let md5 = String::from_utf8(out.stdout).unwrap();
    format!("flac-md5:{}", md5.trim())
}

/// Adds an album without tags. The first half of its tracks is on disc 1, and
/// the rest on disc 2.
fn add(library: &Library, album: &str, mut tracks: Vec<Track>) {
    let mut lock = format!(
        "version = 1\nmetadata = \"musicbrainz:x\"\nfetched = 2026-12-24\n\n\
         [item]\nalbum = \"{album}\"\nalbumartist = \"A\"\n"
    );
    let half = tracks.len().div_ceil(2);
    for (i, track) in tracks.iter_mut().enumerate() {
        let path = library.root.join("A").join(album).join(track.name);
        encode(&path, track);
        let (disc, number) = (i / half + 1, i % half + 1);
        lock += &format!(
            "\n[file.\"{disc}-{number:02}\"]\nname = \"{}\"\nhash = \"{}\"\n\
             title = \"{i}\"\ndisc = {disc}\nnumber = {number}\n",
            track.name,
            hash(&path)
        );
    }
    library.write(&format!("A/{album}/.jeeves/lock.toml"), lock);
}

/// Gain and peak.
type Values = (f64, f64);

/// What an album's files have, in order, by name.
fn tagged(library: &Library, album: &str) -> Vec<(String, Gains)> {
    let mut names: Vec<_> = fs::read_dir(library.root.join("A").join(album))
        .unwrap()
        .map(|e| e.unwrap().file_name().into_string().unwrap())
        .filter(|name| !name.starts_with('.'))
        .collect();
    names.sort();
    names
        .into_iter()
        .map(|name| {
            let tags = library.tags(&format!("A/{album}/{name}"));
            let tags = tags.iter().filter_map(|tag| tag.split_once('='));
            let tags: BTreeMap<_, _> = tags
                .filter(|(tag, _)| tag.starts_with("REPLAYGAIN_"))
                .collect();
            let of = |scope: &str| {
                let gain = tags.get(&*format!("REPLAYGAIN_{scope}_GAIN"))?;
                let peak = tags.get(&*format!("REPLAYGAIN_{scope}_PEAK"))?;
                let gain = gain.strip_suffix(" dB").unwrap();
                Some((gain.parse().unwrap(), peak.parse().unwrap()))
            };
            let gains = Gains {
                track: of("TRACK").unwrap(),
                album: of("ALBUM"),
            };
            assert_eq!(tags.len(), 2 + 2 * usize::from(gains.album.is_some()));
            (name, gains)
        })
        .collect()
}

#[derive(Clone, Copy, Debug, PartialEq)]
struct Gains {
    track: Values,
    album: Option<Values>,
}

/// What `rsgain` says about files, and about all of them together.
fn rsgain(folder: &Path, names: &[&str]) -> (Vec<Values>, Values) {
    let out = Command::new("rsgain")
        .args(["custom", "--album", "--tagmode=s", "--loudness=-18"])
        .args(["--output", "--quiet", "--"])
        .args(names)
        .current_dir(folder)
        .output()
        .expect("rsgain is on PATH");
    assert!(out.status.success());
    let out = String::from_utf8(out.stdout).unwrap();
    let mut rows = out.lines();
    let header = "Filename\tLoudness (LUFS)\tGain (dB)\tPeak\t";
    assert!(rows.next().unwrap().starts_with(header), "{out}");
    let mut values: Vec<Values> = rows
        .map(|row| {
            let columns: Vec<_> = row.split('\t').collect();
            (columns[2].parse().unwrap(), columns[3].parse().unwrap())
        })
        .collect();
    assert_eq!(values.len(), names.len() + 1);
    let album = values.pop().unwrap();
    (values, album)
}

/// Checks an album's tags against `rsgain`. FLACs have to be exactly the same.
/// MP3s may differ by 0.01 dB and one step of 16-bit audio: decoders round in
/// their own ways, and on ARM, FFmpeg cuts stereo samples to 16 bits by
/// rounding them down, but mono ones to the nearest.
fn assert_agrees(library: &Library, album: &str) {
    let tagged = tagged(library, album);
    let names: Vec<_> = tagged.iter().map(|(name, _)| name.as_str()).collect();
    let folder = library.root.join("A").join(album);
    let (tracks, together) = rsgain(&folder, &names);
    let check = |name: &str, got: Values, want: Values, exact: bool| {
        let (gain, peak) = match exact {
            true => (0.0, 0.0),
            // With room for the values themselves being rounded.
            false => (0.0101, 1.0 / 32768.0 + 0.000_001_1),
        };
        assert!(
            (got.0 - want.0).abs() <= gain && (got.1 - want.1).abs() <= peak,
            "{name}: {got:?}, but rsgain says {want:?}"
        );
    };
    let flac = |name: &str| name.ends_with(".flac");
    for ((name, gains), want) in tagged.iter().zip(tracks) {
        check(name, gains.track, want, flac(name));
        if let Some(album) = gains.album {
            let exact = names.iter().all(|name| flac(name));
            check("the album", album, together, exact);
        }
    }
}

/// Loud, quiet, and too short or quiet to have a loudness.
fn flacs() -> Vec<Track> {
    let mut short = track("6.flac", CD, sine(0.2, 1000.0));
    short.seconds = 0.2;
    vec![
        track("1.flac", (44_100, 16, 1), sine(0.05, 1000.0)),
        track("2.flac", (48_000, 24, 2), sine(0.123_456_7, 300.0)),
        track("3.flac", (96_000, 24, 2), noise(0.3)),
        track("4.flac", CD, sine(1.5, 300.0)),
        track("5.flac", (48_000, 16, 1), noise(0.01)),
        short,
        track("7.flac", CD, sine(0.0, 1.0)),
        track("8.flac", (96_000, 16, 1), sine(0.0001, 1000.0)),
    ]
}

fn mp3s() -> Vec<Track> {
    vec![
        track("1.mp3", (44_100, 16, 1), sine(0.05, 1000.0)),
        track("2.mp3", (48_000, 24, 2), sine(0.5, 300.0)),
        track("3.mp3", CD, noise(0.3)),
        track("4.mp3", CD, sine(1.5, 300.0)),
        track("5.mp3", (48_000, 16, 1), noise(0.02)),
        track("6.flac", CD, noise(0.1)),
    ]
}

/// Two short tracks of different loudness.
fn pair() -> Vec<Track> {
    vec![
        track("1.flac", (44_100, 16, 1), sine(0.05, 1000.0)),
        track("2.flac", (44_100, 16, 1), sine(0.5, 1000.0)),
    ]
}

#[test]
fn agrees_with_rsgain() {
    let library = Library::new(MUSIC);
    add(&library, "FLACs", flacs());
    add(&library, "MP3s", mp3s());
    add(&library, "One", pair().drain(..1).collect());
    // The loud track is too short, so its peak doesn't count.
    let mut uneven = pair();
    uneven[1].seconds = 0.2;
    add(&library, "Uneven", uneven);
    library.fix(".");
    for album in ["FLACs", "MP3s", "One", "Uneven"] {
        assert_agrees(&library, album);
        // One album, although it has two discs.
        let tagged = tagged(&library, album);
        let first = tagged[0].1.album;
        assert!(first.is_some());
        assert!(tagged.iter().all(|(_, gains)| gains.album == first));
    }
    let short = tagged(&library, "FLACs")[5].1;
    assert_eq!(short.track, (0.0, 0.0));
}

/// Their first header only describes the first of them.
#[test]
fn joined_mp3s_agree_with_rsgain() {
    let library = Library::new(MUSIC);
    let dir = library.root.join("../parts");
    let part = |name, shape, sound| {
        let path = dir.join(name);
        encode(&path, &mut track(name, shape, sound));
        fs::read(path).unwrap()
    };
    let quiet = part("quiet.mp3", CD, sine(0.05, 1000.0));
    let loud = part("loud.mp3", CD, sine(0.5, 1000.0));
    let mono = part("mono.mp3", (44_100, 16, 1), sine(0.5, 1000.0));
    // Too little to be taken for another MP3, so the padding is trimmed.
    let few = &loud[..quiet.len() / 20];
    let joined = [
        ("1.mp3", vec![&quiet[..], &loud]),
        ("2.mp3", vec![&quiet, &quiet, &loud, &quiet]),
        ("3.mp3", vec![&loud, &quiet]),
        ("4.mp3", vec![&quiet, few]),
        // Only what has the first one's channels counts.
        ("5.mp3", vec![&quiet, &mono]),
    ];
    let tracks = joined.iter().map(|(name, _)| track(name, CD, noise(0.1)));
    add(&library, "Joined", tracks.collect());
    let mut lock = library.read("A/Joined/.jeeves/lock.toml");
    for (name, parts) in &joined {
        let path = library.root.join("A/Joined").join(name);
        // The encoded tracks are all the same, so the first one is replaced.
        lock = lock.replacen(&hash(&path), "HASH", 1);
        fs::write(&path, parts.concat()).unwrap();
        lock = lock.replacen("HASH", &hash(&path), 1);
    }
    library.write("A/Joined/.jeeves/lock.toml", lock);
    library.fix(".");
    assert_agrees(&library, "Joined");
    let gain = |i: usize| tagged(&library, "Joined")[i].1.track.0;
    assert!(gain(0) < gain(4) - 10.0);
}

/// Which channel is which decides how much it counts.
#[test]
fn surround_agrees_with_rsgain() {
    const NAMES: [&str; 8] = [
        "1.flac", "2.flac", "3.flac", "4.flac", "5.flac", "6.flac", "7.flac",
        "8.flac",
    ];
    let library = Library::new(MUSIC);
    for channels in [3, 4, 5, 6, 7, 8] {
        let tracks = (0..channels).map(|channel| Track {
            seconds: 0.5,
            ..track(NAMES[channel], (44_100, 16, channels), only(channel))
        });
        add(&library, &format!("{channels} channels"), tracks.collect());
    }
    library.fix(".");
    for channels in [3, 4, 5, 6, 7, 8] {
        assert_agrees(&library, &format!("{channels} channels"));
    }
    let tagged = tagged(&library, "6 channels");
    let gain = |i: usize| tagged[i].1.track.0;
    assert_eq!([gain(0), gain(3), gain(4)], [-1.02, 0.0, -2.51]);
}

/// The tag that says which speakers the channels are for makes no difference.
#[test]
fn channel_masks_agree_with_rsgain() {
    let library = Library::new(MUSIC);
    let masks = [
        (1, "0x0008"),
        (2, "0x0030"),
        (3, "0x000B"),
        (4, "0x0107"),
        (4, "0x000F"),
        (5, "0x0607"),
        (5, "0x003B"),
        (6, "0x060F"),
        (6, "0x0707"),
        (7, "0x013F"),
        (8, "0x00FF"),
    ];
    for (channels, mask) in masks {
        let names = ["1", "2", "3", "4", "5", "6", "7", "8"];
        let names = names.map(|name| format!("{name}.flac").leak() as &str);
        let tracks = (0..channels).map(|channel| Track {
            seconds: 0.5,
            ..track(names[channel], (44_100, 16, channels), only(channel))
        });
        let album = format!("{channels} as {mask}");
        add(&library, &album, tracks.collect());
        for name in &names[..channels] {
            let out = Command::new("metaflac")
                .arg(format!(
                    "--set-tag=WAVEFORMATEXTENSIBLE_CHANNEL_MASK={mask}"
                ))
                .arg(library.root.join("A").join(&album).join(name))
                .output()
                .unwrap();
            assert!(out.status.success(), "{out:?}");
        }
    }
    library.fix(".");
    for (channels, mask) in masks {
        let album = format!("{channels} as {mask}");
        eprintln!("{album}");
        for (name, _) in tagged(&library, &album) {
            let tags = library.tags(&format!("A/{album}/{name}"));
            let tag = format!("WAVEFORMATEXTENSIBLE_CHANNEL_MASK={mask}");
            assert!(tags.contains(&tag), "{tags:?}");
        }
        assert_agrees(&library, &album);
    }
}

#[test]
fn track_gain_leaves_out_album_values() {
    let library = Library::new(MUSIC);
    add(&library, "Loose", pair());
    library.fix(".");
    let before = tagged(&library, "Loose");
    let overrides = "A/Loose/.jeeves/overrides.toml";
    library.write(overrides, "[normalize]\ngain = \"track\"\n");

    // Losing a value is shown, although it is one of the hidden fields.
    let screen = library.run("A/Loose").unwrap();
    for name in ["album_gain", "album_peak"] {
        assert!(screen.contains(&format!("\n  {name}:\n    - ")), "{screen}");
    }
    assert!(screen.contains("\n2 changes\n"), "{screen}");
    library.fix(".");
    assert_agrees(&library, "Loose");
    let after = tagged(&library, "Loose");
    for ((_, before), (_, after)) in before.iter().zip(&after) {
        let want = Gains {
            album: None,
            ..*before
        };
        assert_eq!(*after, want);
    }

    // It works for a whole library too, and without anything cached.
    fs::remove_dir_all(&library.cache).unwrap();
    fs::remove_file(library.root.join(overrides)).unwrap();
    let config = format!("{MUSIC}\n[normalize]\ngain = \"track\"\n");
    library.write(".jeeves/library.toml", config);
    library.assert_settled();

    library.write(overrides, "[normalize]\ngain = \"disc\"\n");
    let err = library.run("A/Loose").unwrap_err();
    assert!(err.contains("gain must be one of: album, track"), "{err}");
}

#[test]
fn removing_a_track_changes_the_album() {
    let library = Library::new(MUSIC);
    add(&library, "Album", pair());
    library.fix(".");
    let before = tagged(&library, "Album");
    let loud = format!("A/Album/{}", before[1].0);
    library.jeeves(&["rm", "--yes", &loud]).unwrap();

    let status = library.jeeves(&["status"]).unwrap();
    assert!(status.contains("1 out of date"), "{status}");
    let all = library
        .jeeves(&["fix", "--dry-run", "--all", "A/Album"])
        .unwrap();
    assert!(all.contains("album_gain:\n    - -"), "{all}");
    library.fix(".");
    assert_agrees(&library, "Album");
    let after = tagged(&library, "Album");
    assert_eq!(after[0].1.track, before[0].1.track);
    assert_ne!(after[0].1.album, before[0].1.album);
}

#[test]
fn only_new_audio_is_measured() {
    let library = Library::new(MUSIC);
    let mut tracks = pair();
    tracks[1].name = "2.mp3";
    add(&library, "Album", tracks);
    library.fix(".");
    let notes = library.cache.join("jeeves/notes");
    let measured = snapshot(&notes);
    // One for each track, and one for the album.
    assert_eq!(measured.len(), 3);

    // Without a cache, measuring gives the same again.
    fs::remove_dir_all(&library.cache).unwrap();
    library.assert_settled();
    assert_eq!(snapshot(&notes), measured);

    // A wrong value in the cache shows that it is used after a retag.
    for (path, text) in &measured {
        if text.contains(&b' ') {
            fs::write(path, "-20 0.5").unwrap();
        }
    }
    for (name, _) in tagged(&library, "Album") {
        let path = library.root.join("A/Album").join(name);
        taglib("set", &path, vec!["ALBUM=Other".into()]);
    }
    let run = || {
        let args = ["fix", "--dry-run", "--all", "A/Album"];
        library.jeeves(&args).unwrap()
    };
    assert_eq!(run().matches("track_gain:\n    + 2.00 dB").count(), 1);
    assert_eq!(snapshot(&notes).len(), 3);

    // Nonsense in it is the same as nothing.
    for path in measured.keys() {
        fs::write(path, "nonsense").unwrap();
    }
    library.fix(".");
    assert_eq!(snapshot(&notes), measured);

    // Other audio is measured.
    let name = &tagged(&library, "Album")[0].0;
    let path = library.root.join("A/Album").join(name);
    let old = hash(&path);
    encode(&path, &mut track("1.flac", CD, noise(0.2)));
    let lock = library.read("A/Album/.jeeves/lock.toml");
    let lock = lock.replace(&old, &hash(&path));
    library.write("A/Album/.jeeves/lock.toml", lock);
    library.fix(".");
    assert_agrees(&library, "Album");
    assert_eq!(snapshot(&notes).len(), 5);
}

/// The MD5 in a FLAC says nothing about how its samples are played.
#[test]
fn the_same_samples_in_another_shape() {
    let library = Library::new(MUSIC);
    let samples = || {
        let mut noise = noise(0.1);
        let sound: Sound = Box::new(move |_, _| noise(0.0, 0));
        sound
    };
    let shapes = [
        (44_100, 16, 1, 2.0),
        (88_200, 16, 1, 1.0),
        (44_100, 16, 2, 1.0),
    ];
    let mut hashes = Vec::new();
    for (i, (rate, bits, channels, seconds)) in shapes.into_iter().enumerate() {
        let mut track = track("1.flac", (rate, bits, channels), samples());
        track.seconds = seconds;
        let album = format!("Album {i}");
        add(&library, &album, vec![track]);
        hashes.push(hash(&library.root.join("A").join(&album).join("1.flac")));
        library.fix(&format!("A/{album}"));
        assert_agrees(&library, &album);
    }
    assert!(hashes.iter().all(|hash| *hash == hashes[0]), "{hashes:?}");
}

#[test]
fn edit_measures_after_saving() {
    let library = Library::new(MUSIC);
    add(&library, "Album", pair());
    let notes = library.cache.join("jeeves/notes");
    let edit = |script: &str| {
        library
            .command(&["edit", "--dry-run", "A/Album"])
            .env("VISUAL", script)
            .output()
            .unwrap()
    };
    assert!(edit("true").status.success());
    assert!(!notes.exists());

    let editor = library.root.join("../editor.sh");
    fs::write(&editor, "echo '[item]\ngenre = \"Jazz\"' > \"$1\"").unwrap();
    let out = edit(&format!("sh {}", editor.display()));
    let out = String::from_utf8(out.stdout).unwrap();
    assert!(out.contains("Jazz"), "{out}");
    assert_eq!(snapshot(&notes).len(), 3);
}

/// Damage doesn't change the MD5 in the header, which is all that is read once
/// a file is measured.
#[test]
fn damage_to_a_measured_file_is_not_noticed() {
    let library = Library::new(MUSIC);
    add(&library, "Album", pair());
    library.fix(".");
    let name = &tagged(&library, "Album")[1].0;
    let path = library.root.join("A/Album").join(name);
    let whole = fs::read(&path).unwrap();
    fs::write(&path, &whole[..whole.len() - 1000]).unwrap();
    library.assert_settled();

    fs::remove_dir_all(&library.cache).unwrap();
    let err = library.run("A/Album").unwrap_err();
    assert!(
        err.contains(&format!("{name}: the audio is damaged")),
        "{err}"
    );
}

#[test]
fn a_flac_without_audio() {
    let library = Library::new(MUSIC);
    let mut tracks = pair();
    tracks[1].seconds = 0.0;
    add(&library, "Album", tracks);
    let err = library.run("A/Album").unwrap_err();
    assert_eq!(err, "error: A/Album: 2.flac: it has no audio\n");
}

#[test]
fn a_file_that_cannot_be_decoded() {
    let library = Library::new(MUSIC);
    add(&library, "Bad", pair());
    // Other audio, or else measuring it would do for both.
    add(&library, "Good", vec![track("1.flac", CD, noise(0.1))]);
    library.fix(".");
    fs::remove_dir_all(&library.cache).unwrap();
    let name = &tagged(&library, "Bad")[1].0;
    let path = library.root.join("A/Bad").join(name);
    let whole = fs::read(&path).unwrap();
    let mut flipped = whole.clone();
    let middle = whole.len() - 1000;
    flipped[middle] ^= 0xff;
    for damaged in [&whole[..whole.len() - 1000], &flipped] {
        fs::write(&path, damaged).unwrap();
        let before = snapshot(&library.root);
        for command in [&["status"][..], &["fix", "--yes"]] {
            let out = library.command(command).output().unwrap();
            assert_eq!(out.status.code(), Some(1));
            let err = String::from_utf8(out.stderr).unwrap();
            let want = format!("error: A/Bad: {name}: the audio is damaged\n");
            assert_eq!(err, want);
            // The other album is fine.
            let out = String::from_utf8(out.stdout).unwrap();
            assert!(!out.contains("change to"), "{out}");
        }
        assert_eq!(snapshot(&library.root), before);
    }

    fs::write(&path, whole).unwrap();
    library.assert_settled();
}

#[test]
fn an_mp3_without_audio() {
    let library = Library::new(MUSIC);
    add(&library, "Album", mp3s().drain(..1).collect());
    let path = library.root.join("A/Album/1.mp3");
    // Every frame has its header, and nothing that can be decoded.
    let mut content = fs::read(&path).unwrap();
    let start = content[..4].to_vec();
    let old = hash(&path);
    let mut last = 0;
    for i in 4..content.len() {
        if content[i..].starts_with(&start[..2]) {
            last = i;
        }
        if i >= last + 4 {
            content[i] = 0xff;
        }
    }
    fs::write(&path, content).unwrap();
    let lock = library.read("A/Album/.jeeves/lock.toml");
    let lock = lock.replace(&old, &hash(&path));
    library.write("A/Album/.jeeves/lock.toml", lock);
    let err = library.run("A/Album").unwrap_err();
    assert!(err.contains("1.mp3: "), "{err}");
}

/// Tracks that are silent, nearly silent, and too short.
fn unmeasurable() -> Vec<Track> {
    let mut short = track("3.flac", CD, sine(0.2, 1000.0));
    short.seconds = 0.2;
    vec![
        track("1.flac", CD, sine(0.0, 1.0)),
        track("2.flac", CD, sine(0.0001, 1000.0)),
        short,
    ]
}

#[test]
fn an_album_that_cannot_be_measured_is_an_error() {
    let library = Library::new(MUSIC);
    let want = "every track is silent, nearly silent, or shorter than 400 ms";
    for (i, track) in unmeasurable().into_iter().enumerate() {
        add(&library, &format!("Only {i}"), vec![track]);
    }
    add(&library, "Mixed", unmeasurable());
    let track_gain = "[normalize]\ngain = \"track\"\n";
    for album in ["Only 0", "Only 1", "Only 2", "Mixed"] {
        let album = format!("A/{album}");
        let overrides = format!("{album}/.jeeves/overrides.toml");
        // The second time, everything is cached.
        for _ in 0..2 {
            let err = library.run(&album).unwrap_err();
            assert!(err.contains(want), "{err}");
        }
        library.write(&overrides, track_gain);
        let err = library.run(&album).unwrap_err();
        assert!(err.contains(want), "{err}");
    }

    let rip = library.root.join("../rip/01. X.flac");
    encode(&rip, &mut unmeasurable().remove(1));
    taglib("set", &rip, vec!["ALBUM=X".into(), "ALBUMARTIST=A".into()]);
    let args = ["import", "--yes", "--keep-tags", "../rip"];
    let err = library.jeeves(&args).unwrap_err();
    assert!(err.contains(want), "{err}");
}

#[test]
fn one_audible_track_is_enough() {
    let library = Library::new(MUSIC);
    let mut tracks = unmeasurable();
    tracks.push(track("4.flac", CD, sine(0.2, 1000.0)));
    add(&library, "Album", tracks);
    library.fix(".");
    assert_agrees(&library, "Album");
    let album = tagged(&library, "Album");
    assert_eq!(album[3].1.album, Some(album[3].1.track));

    let overrides = "A/Album/.jeeves/overrides.toml";
    library.write(overrides, "[normalize]\ngain = \"track\"\n");
    library.fix(".");
    let loose = tagged(&library, "Album");
    for (i, (_, gains)) in loose.iter().enumerate() {
        assert_eq!(gains.track, album[i].1.track);
        assert_eq!(gains.track == (0.0, 0.0), i < 3);
        assert_eq!(gains.album, None);
    }
}

#[test]
fn an_import_is_measured_once() {
    let library = Library::new(MUSIC);
    // Nothing can be cached here.
    fs::write(&library.cache, "").unwrap();
    let rip = library.root.join("../rip");
    let mut tracks = pair();
    tracks[1].name = "2.mp3";
    for (i, track) in tracks.iter_mut().enumerate() {
        let path = rip.join(track.name);
        encode(&path, track);
        let mut tags = vec!["ALBUM=Album".into(), "ALBUMARTIST=A".into()];
        tags.push(format!("TITLE={i}"));
        tags.push(format!("TRACKNUMBER={}", i + 1));
        tags.push("REPLAYGAIN_TRACK_GAIN=1.00 dB".into());
        taglib("set", &path, tags);
    }
    let args = ["import", "--keep-tags", "../rip"];
    let env = [("TERM", "xterm-256color")];
    let server = Server::new();
    let out = server.raw_terminal(&library, &args, "y\n", &env);
    assert!(out.contains("imported A/Album"), "{out:?}");
    assert_eq!(
        out.matches("2 of 2: measuring A/Album").count(),
        1,
        "{out:?}"
    );
    assert_agrees(&library, "Album");
}

/// They come from the files, so nothing else can say what they are.
#[test]
fn values_cannot_be_set_or_named() {
    let library = Library::new(MUSIC);
    add(&library, "Album", pair());
    let overrides = "A/Album/.jeeves/overrides.toml";
    library.write(overrides, "[item]\nalbum_gain = \"0.00 dB\"\n");
    let err = library.run("A/Album").unwrap_err();
    assert!(err.contains("album_gain can't be set here"), "{err}");
    fs::remove_file(library.root.join(overrides)).unwrap();

    let config = MUSIC.replace("{{ title }}", "{{ track_gain }}");
    library.write(".jeeves/library.toml", config);
    let err = library.run("A/Album").unwrap_err();
    assert!(err.contains("unknown field: track_gain"), "{err}");
}
