//! Libraries of generated media for tests.

// Each test file uses its own part of this.
#![allow(dead_code)]

#[cfg(not(debug_assertions))]
compile_error!(
    "these tests need a debug build: a release build of jeeves ignores the \
     fake servers, and would use the real MusicBrainz and Cover Art Archive"
);

pub mod musicbrainz;
pub mod synced;

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

use tempfile::TempDir;

pub const MUSIC: &str = r#"
version = 1
kind = "music"

[names]
path = [
  "{{ albumartist }}",
  "{{ album }}{% if year %} ({{ year }}){% endif %}",
]
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ '%02d' | format(number) }}. {{ title }}"
"#;

pub const ALBUM: &str = "Miles Davis/Kind of Blue (1959)";

pub struct Library {
    // Holds the folder open until the test ends.
    _dir: TempDir,
    pub root: PathBuf,
    pub cache: PathBuf,
}

impl Library {
    pub fn new(config: &str) -> Self {
        let dir = tempfile::tempdir().unwrap();
        // Resolved, since macOS keeps temporary folders behind a link.
        let base = dir.path().canonicalize().unwrap();
        let library = Library {
            _dir: dir,
            root: base.join("library"),
            cache: base.join("cache"),
        };
        library.write(".jeeves/library.toml", config);
        library
    }

    pub fn write(&self, path: &str, content: impl AsRef<[u8]>) {
        let path = self.root.join(path);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, content).unwrap();
    }

    pub fn read(&self, path: &str) -> String {
        fs::read_to_string(self.root.join(path)).unwrap()
    }

    pub fn exists(&self, path: &str) -> bool {
        self.root.join(path).exists()
    }

    /// A command to run on this library, from its root.
    pub fn command(&self, args: &[&str]) -> Command {
        let mut command = Command::new(env!("CARGO_BIN_EXE_jeeves"));
        command
            .args(args)
            .current_dir(&self.root)
            .env("XDG_CACHE_HOME", &self.cache)
            // Nothing listens here, so that a test which forgets the fake
            // server can't reach a real one.
            .env("JEEVES_MUSICBRAINZ_URL", "http://127.0.0.1:9")
            .env("JEEVES_COVERART_URL", "http://127.0.0.1:9")
            .env("JEEVES_FREE", "1000000000")
            .stdin(Stdio::null());
        command
    }

    /// Runs a command. Returns what it printed, or its errors if it failed.
    pub fn jeeves(&self, args: &[&str]) -> Result<String, String> {
        let out = self.command(args).output().unwrap();
        let stdout = String::from_utf8(out.stdout).unwrap();
        let stderr = String::from_utf8(out.stderr).unwrap();
        match out.status.code() {
            Some(0) => Ok(stdout),
            Some(1) => Err(stderr),
            _ => panic!("{args:?}: {}\n{stderr}", out.status),
        }
    }

    /// Runs a dry run on an item, and checks that it writes nothing.
    pub fn run(&self, item: &str) -> Result<String, String> {
        let before = snapshot(&self.root);
        let out = self.jeeves(&["fix", "--dry-run", item]);
        assert_eq!(snapshot(&self.root), before, "a dry run wrote something");
        out
    }

    /// Fixes an item, and checks that doing it again changes nothing.
    pub fn fix(&self, path: &str) -> String {
        let out = self.jeeves(&["fix", "--yes", path]).unwrap();
        self.assert_settled();
        out
    }

    pub fn assert_settled(&self) {
        let before = snapshot(&self.root);
        let out = self.jeeves(&["fix", "--yes"]).unwrap();
        assert_eq!(out, "no changes\n");
        assert_eq!(snapshot(&self.root), before);
    }

    /// Writes an MP3 with the given tags.
    pub fn mp3(&self, path: &str, tone: i16, tags: &[(&str, &str)]) {
        self.write(path, "");
        let path = self.root.join(path);
        let pcm = path.with_extension("pcm");
        fs::write(&pcm, samples(tone)).unwrap();
        let mut lame = Command::new("lame");
        lame.args(["--silent", "-r", "-s", "44.1", "-m", "m"])
            .args([&pcm, &path]);
        assert!(lame.status().expect("lame is on PATH").success());
        fs::remove_file(pcm).unwrap();
        let tags = tags.iter().map(|(k, v)| format!("{k}={v}"));
        taglib("set", &path, tags.collect());
    }

    /// Embeds pictures in a file with TagLib, replacing what it has.
    pub fn embed(&self, path: &str, pictures: &[(&str, &[u8])]) {
        let mut args = Vec::new();
        for (i, (kind, image)) in pictures.iter().enumerate() {
            let name = format!("../embed-{i}");
            self.write(&name, image);
            args.push(format!("{kind}={}", self.root.join(name).display()));
        }
        taglib("cover", &self.root.join(path), args);
    }

    /// A file's pictures as TagLib sees them: type, MIME type, and MD5.
    pub fn covers(&self, path: &str) -> Vec<String> {
        let out = taglib("covers", &self.root.join(path), vec![]);
        out.lines().map(str::to_owned).collect()
    }

    /// Replaces the hash in an item's lockfile with the one its only file has,
    /// which the error about a wrong one says.
    pub fn correct_hash(&self, item: &str) {
        let path = format!("{item}/.jeeves/lock.toml");
        let err = self.run(item).unwrap_err();
        let line = |label| {
            let rest = err.split_once(label).expect(&err).1;
            rest.lines().next().unwrap()
        };
        let lock = self.read(&path);
        self.write(&path, lock.replace(line("expected: "), line("found: ")));
    }

    /// A file's tags as TagLib sees them.
    pub fn tags(&self, path: &str) -> Vec<String> {
        let out = taglib("get", &self.root.join(path), vec![]);
        out.lines().map(str::to_owned).collect()
    }

    /// Writes a FLAC with the given tags, and returns its audio MD5.
    pub fn flac(&self, path: &str, tone: i16, tags: &[(&str, &str)]) -> String {
        self.write(path, "");
        let path = self.root.join(path);
        let pcm = path.with_extension("pcm");
        fs::write(&pcm, samples(tone)).unwrap();

        let mut flac = Command::new("flac");
        flac.args(["--silent", "--force", "--force-raw-format"])
            .args(["--sign=signed", "--endian=little", "--channels=1"])
            .args(["--bps=16", "--sample-rate=44100"])
            .args(tags.iter().map(|(k, v)| format!("--tag={k}={v}")))
            .arg("-o")
            .args([&path, &pcm]);
        assert!(flac.status().expect("flac is on PATH").success());
        fs::remove_file(pcm).unwrap();

        let out = Command::new("metaflac")
            .arg("--show-md5sum")
            .arg(&path)
            .output()
            .unwrap();
        String::from_utf8(out.stdout).unwrap().trim().to_owned()
    }
}

/// Raw audio, just long enough to have a loudness. Only the first sample is
/// different for each tone, so that all of them have the same one.
fn samples(tone: i16) -> Vec<u8> {
    let samples =
        (0..19_000).map(|i| if i == 0 { tone } else { i % 100 * 100 });
    samples.flat_map(i16::to_le_bytes).collect()
}

pub fn taglib(command: &str, path: &Path, tags: Vec<String>) -> String {
    let script = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/taglib.py");
    let out = Command::new("python3")
        .args(["-I", script, command])
        .arg(path)
        .args(tags)
        .output()
        .expect("python3 is on PATH");
    let stderr = String::from_utf8_lossy(&out.stderr);
    assert!(out.status.success(), "{stderr}");
    String::from_utf8(out.stdout).unwrap()
}

/// An image that differs with `seed`.
pub fn image(
    width: u32,
    height: u32,
    seed: u8,
    format: image::ImageFormat,
) -> Vec<u8> {
    let image = image::RgbImage::from_fn(width, height, |x, y| {
        image::Rgb([(x / 4) as u8, (y / 4) as u8, seed])
    });
    let mut out = std::io::Cursor::new(Vec::new());
    image.write_to(&mut out, format).unwrap();
    out.into_inner()
}

pub fn jpeg(width: u32, height: u32, seed: u8) -> Vec<u8> {
    image(width, height, seed, image::ImageFormat::Jpeg)
}

pub fn png(width: u32, height: u32, seed: u8) -> Vec<u8> {
    image(width, height, seed, image::ImageFormat::Png)
}

/// How `Library::covers` shows a file whose only picture is this cover.
pub fn front(image: &[u8]) -> Vec<String> {
    vec![format!("Front Cover, image/jpeg, {}", md5(image))]
}

pub fn md5(data: &[u8]) -> String {
    use md5::Digest;
    let digest = md5::Md5::digest(data);
    digest.iter().map(|b| format!("{b:02x}")).collect()
}

/// Every file below a folder, with its content, or where it leads for a link.
pub fn snapshot(dir: &Path) -> BTreeMap<PathBuf, Vec<u8>> {
    let mut out = BTreeMap::new();
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if let Ok(target) = fs::read_link(&path) {
            out.insert(path, target.into_os_string().into_encoded_bytes());
        } else if path.is_dir() {
            out.extend(snapshot(&path));
        } else {
            out.insert(path.clone(), fs::read(path).unwrap());
        }
    }
    out
}

/// Puts another `flac` first on the PATH. It runs `script` for encoding, with
/// the real one as `$FLAC` and the last two paths as `$from` and `$to`, and
/// passes everything else on.
pub fn fake(library: &Library, script: &str) -> String {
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

/// Everything but the cache, and the notes of `sync` on what had an error.
pub fn everything(library: &Library) -> Vec<(PathBuf, Vec<u8>)> {
    let base = library.root.parent().unwrap();
    let files = snapshot(base).into_iter();
    files
        .filter(|(path, _)| {
            !path.starts_with(&library.cache)
                && !path.ends_with(".jeeves/failed.toml")
        })
        .collect()
}

pub fn metaflac(path: &Path, args: &[&str]) -> String {
    let out = Command::new("metaflac")
        .args(args)
        .arg(path)
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    String::from_utf8_lossy(&out.stdout).into_owned()
}

/// Tags that already match the lockfile `kind_of_blue` writes.
pub fn tags<'a>(number: &'a str, title: &'a str) -> Vec<(&'a str, &'a str)> {
    vec![
        ("ALBUM", "Kind of Blue"),
        ("ALBUMARTIST", "Miles Davis"),
        ("DATE", "1959-08-17"),
        ("DISCTOTAL", "1"),
        ("TITLE", title),
        ("ARTIST", "Miles Davis"),
        ("DISCNUMBER", "1"),
        ("TRACKNUMBER", number),
        ("TRACKTOTAL", "2"),
        GAINS[0],
        GAINS[1],
        GAINS[2],
        GAINS[3],
    ]
}

/// The ReplayGain tags of the audio that `samples` makes, according to `rsgain`.
pub const GAINS: [(&str, &str); 4] = [
    ("REPLAYGAIN_ALBUM_GAIN", "2.74 dB"),
    ("REPLAYGAIN_ALBUM_PEAK", "0.302124"),
    ("REPLAYGAIN_TRACK_GAIN", "2.74 dB"),
    ("REPLAYGAIN_TRACK_PEAK", "0.302124"),
];

/// A library with an album of two tracks in `folder`, whose files have the
/// given names and tags.
pub fn kind_of_blue(
    folder: &str,
    files: [(&str, Vec<(&str, &str)>); 2],
) -> Library {
    let library = Library::new(MUSIC);
    let mut lock = String::from(
        r#"
version = 1
metadata = "musicbrainz:7e2d1c3a"
fetched = 2026-12-24

[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"
"#,
    );
    let titles = ["So What", "Blue in Green"];
    for (i, (name, tags)) in files.iter().enumerate() {
        let number = i + 1;
        let path = format!("{folder}/{name}");
        let md5 = library.flac(&path, number as i16, tags);
        let title = titles[i];
        lock += &format!(
            r#"
[file."1-0{number}"]
name = "{name}"
hash = "flac-md5:{md5}"
metadata_id = "track-{number}"
title = "{title}"
artist_credit = ["Miles Davis"]
disc = 1
number = {number}
"#
        );
    }
    library.write(&format!("{folder}/.jeeves/lock.toml"), lock);
    library
}

pub fn settled() -> Library {
    kind_of_blue(
        ALBUM,
        [
            ("01. So What.flac", tags("1", "So What")),
            ("02. Blue in Green.flac", tags("2", "Blue in Green")),
        ],
    )
}

/// Writes a script to use as the editor. It gets the file's path as $1, and
/// keeps a copy of what it was shown.
pub fn editor(library: &Library, script: &str) -> String {
    library.write(
        "../editor",
        format!("#!/bin/sh\ncp \"$1\" \"$0.shown\"\n{script}\n"),
    );
    let path = library.root.join("../editor").canonicalize().unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
    path.to_str().unwrap().to_owned()
}

/// Turns a line of the reference into an override.
pub fn uncomment(field: &str, value: &str) -> String {
    format!(
        "awk -v v='{field} = {value}' \
         '!done && /^#= {field} = / {{ print v; done = 1; next }} 1' \
         \"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\""
    )
}
