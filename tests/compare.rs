//! Compares generated media with hand-written lockfiles, through the binary.

use std::collections::BTreeMap;
use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::process::Command;

use tempfile::TempDir;
use zip::ZipWriter;
use zip::write::SimpleFileOptions;

const MUSIC: &str = r#"
version = 1
kind = "music"

[names]
path = [
  "{{ albumartist }}",
  "{{ album }}{% if year %} ({{ year }}){% endif %}",
]
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ '%02d' | format(number) }}. {{ title }}"
"#;

const BOOKS: &str = r#"
version = 1
kind = "books"

[names]
path = ["{{ author | join(', ') }}", "{{ title }}"]
file = "{{ title }}"
"#;

const ALBUM: &str = "Miles Davis/Kind of Blue (1959)";

struct Library {
    // Holds the folder open until the test ends.
    _dir: TempDir,
    root: PathBuf,
}

impl Library {
    fn new(config: &str) -> Self {
        let dir = tempfile::tempdir().unwrap();
        let root = dir.path().to_owned();
        let library = Library { _dir: dir, root };
        library.write(".jeeves/library.toml", config);
        library
    }

    fn write(&self, path: &str, content: impl AsRef<[u8]>) {
        let path = self.root.join(path);
        fs::create_dir_all(path.parent().unwrap()).unwrap();
        fs::write(path, content).unwrap();
    }

    /// Runs a dry run on an item, and checks that it writes nothing.
    fn run(&self, item: &str) -> Result<String, String> {
        let before = snapshot(&self.root);
        let out = Command::new(env!("CARGO_BIN_EXE_jeeves"))
            .args(["fix", "--dry-run"])
            .arg(self.root.join(item))
            .output()
            .unwrap();
        assert_eq!(snapshot(&self.root), before, "a dry run wrote something");

        let stdout = String::from_utf8(out.stdout).unwrap();
        let stderr = String::from_utf8(out.stderr).unwrap();
        if out.status.success() {
            assert_eq!(stderr, "");
            Ok(stdout)
        } else {
            assert_eq!(out.status.code(), Some(1), "{stderr}");
            assert_eq!(stdout, "");
            Err(stderr)
        }
    }

    /// Writes a FLAC with the given tags, and returns its audio MD5.
    fn flac(&self, path: &str, tone: i16, tags: &[(&str, &str)]) -> String {
        self.write(path, "");
        let path = self.root.join(path);
        let pcm = path.with_extension("pcm");
        let samples = (0..4410).map(|i| (i % 100) * tone);
        let bytes: Vec<u8> = samples.flat_map(i16::to_le_bytes).collect();
        fs::write(&pcm, bytes).unwrap();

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

/// Every file below a folder, with its content.
fn snapshot(dir: &Path) -> BTreeMap<PathBuf, Vec<u8>> {
    let mut out = BTreeMap::new();
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            out.extend(snapshot(&path));
        } else {
            out.insert(path.clone(), fs::read(path).unwrap());
        }
    }
    out
}

/// Tags that already match the lockfile `kind_of_blue` writes.
fn tags<'a>(number: &'a str, title: &'a str) -> Vec<(&'a str, &'a str)> {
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
    ]
}

/// A library with an album of two tracks in `folder`, whose files have the
/// given names and tags.
fn kind_of_blue(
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

fn settled() -> Library {
    kind_of_blue(
        ALBUM,
        [
            ("01. So What.flac", tags("1", "So What")),
            ("02. Blue in Green.flac", tags("2", "Blue in Green")),
        ],
    )
}

#[test]
fn settled_album_has_no_changes() {
    let library = settled();
    let want = format!("{ALBUM}\n\nno changes\n");
    assert_eq!(library.run(ALBUM).unwrap(), want);
}

#[test]
fn album_shows_shared_changes_once() {
    let mut first = tags("1/2", "So What");
    first[0].1 = "Kind Of Blue";
    let mut second = tags("2", "blue in green");
    second[0].1 = "Kind Of Blue";
    second[1].1 = "Miles Davis Sextet";
    second.push(("ENCODER", "Some Ripper"));
    second.push(("REPLAYGAIN_TRACK_GAIN", "-1.00 dB"));
    let library = kind_of_blue(
        "Miles Davis/kob",
        [
            ("01. So What.flac", first),
            ("3 blue in green.FLAC", second),
        ],
    );
    library.write(
        "Miles Davis/kob/.jeeves/overrides.toml",
        "[item]\ngenre = \"Jazz\"\n\n[file.\"1-02\"]\ncomposer = \"Bill Evans\"\n",
    );

    let want = "\
Miles Davis/kob
  album:
    - Kind Of Blue
    + Kind of Blue
  genre:
    + Jazz
  folder:
    - Miles Davis/kob
    + Miles Davis/Kind of Blue (1959)
  1-02 albumartist:
    - Miles Davis Sextet
    + Miles Davis
  1-02 title:
    - blue in green
    + Blue in Green
  1-02 composer:
    + Bill Evans
  1-02 ENCODER:
    - Some Ripper
  1-02 filename:
    - 3 blue in green.FLAC
    + 02. Blue in Green.flac

8 changes
";
    assert_eq!(library.run("Miles Davis/kob").unwrap(), want);
}

#[test]
fn overrides_take_precedence() {
    let library = settled();
    // An item override beats the lockfile's value for each file, clearing
    // hides a value, and the year follows an overridden date.
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        r#"
[item]
artist = "Miles Davis Sextet"
date = "1997"

[file."1-02"]
artist = "Bill Evans"
albumartist_sort = "Evans, Bill"
disc = ""

[names]
album = "KoB"
"#,
    );
    let want = "\
Miles Davis/Kind of Blue (1959)
  date:
    - 1959-08-17
    + 1997
  folder:
    - Miles Davis/Kind of Blue (1959)
    + Miles Davis/KoB (1997)
  1-01 artist:
    - Miles Davis
    + Miles Davis Sextet
  1-01 disc_tracks:
    - 2
    + 1
  1-02 albumartist_sort:
    + Evans, Bill
  1-02 artist:
    - Miles Davis
    + Bill Evans
  1-02 disc:
    - 1
  1-02 disc_tracks:
    - 2
    + 1

8 changes
";
    assert_eq!(library.run(ALBUM).unwrap(), want);
}

#[test]
fn item_settings_replace_the_library_settings() {
    let library = settled();
    let path = format!("{ALBUM}/.jeeves/lock.toml");
    let lock = fs::read_to_string(library.root.join(&path)).unwrap();
    let credit = r#"["Miles Davis", " feat. ", "Bill Evans"]"#;
    library.write(&path, lock.replacen(r#"["Miles Davis"]"#, credit, 1));
    let config =
        format!("{MUSIC}\n[normalize]\nfeatured_artists = \"title\"\n");
    library.write(".jeeves/library.toml", config);

    let screen = library.run(ALBUM).unwrap();
    assert!(screen.contains("+ So What (feat. Bill Evans)"), "{screen}");
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        "[normalize]\nfeatured_artists = \"none\"\n",
    );
    assert!(library.run(ALBUM).unwrap().ends_with("\nno changes\n"));
}

#[test]
fn one_file_can_be_named_differently() {
    let library = settled();
    let path = format!("{ALBUM}/.jeeves/overrides.toml");
    library.write(&path, "[file.\"1-02\".names]\ntitle = \"Blue\"\n");
    let want = "\
Miles Davis/Kind of Blue (1959)
  1-02 filename:
    - 02. Blue in Green.flac
    + 02. Blue.flac

1 change
";
    assert_eq!(library.run(ALBUM).unwrap(), want);

    library.write(&path, "[file.\"1-02\".names]\ntitel = \"Blue\"\n");
    let err = library.run(ALBUM).unwrap_err();
    let want = "[file.\"1-02\".names] unknown field: titel";
    assert!(err.contains(want), "{err}");
}

#[test]
fn renamed_file_is_an_error() {
    let library = settled();
    let album = library.root.join(ALBUM);
    fs::rename(
        album.join("02. Blue in Green.flac"),
        album.join("blue in green.flac"),
    )
    .unwrap();
    let want = "\
error: files don't match the lockfile: Miles Davis/Kind of Blue (1959)
  missing: 02. Blue in Green.flac (1-02)
  unmanaged: blue in green.flac
help: restore missing files, or remove them with `jeeves rm`
";
    assert_eq!(library.run(ALBUM).unwrap_err(), want);
}

#[test]
fn swapped_files_are_an_error() {
    let library = settled();
    let album = library.root.join(ALBUM);
    let [one, two, aside] =
        ["01. So What.flac", "02. Blue in Green.flac", "aside"]
            .map(|name| album.join(name));
    fs::rename(&one, &aside).unwrap();
    fs::rename(&two, &one).unwrap();
    fs::rename(&aside, &two).unwrap();
    let err = library.run(ALBUM).unwrap_err();
    assert!(err.contains("content doesn't match the lockfile"), "{err}");
}

#[test]
fn unreadable_tag_is_an_error() {
    let library = settled();
    let path = library.root.join(ALBUM).join("01. So What.flac");
    let mut flac = fs::read(&path).unwrap();
    let title = b"TITLE=So What";
    let at = flac.windows(title.len()).position(|w| w == title).unwrap();
    flac[at + title.len() - 1] = 0xff;
    fs::write(&path, flac).unwrap();
    let err = library.run(ALBUM).unwrap_err();
    assert!(err.contains("01. So What.flac: "), "{err}");
}

#[test]
fn templates_see_missing_fields_as_empty() {
    let library = settled();
    let path = format!("{ALBUM}/.jeeves/lock.toml");
    let lock = fs::read_to_string(library.root.join(&path)).unwrap();
    library.write(&path, lock.replace("disc = 1\n", ""));
    library.write(
        ".jeeves/library.toml",
        MUSIC.replace("{{ title }}", "{{ title }}{{ genre }}"),
    );
    let screen = library.run(ALBUM).unwrap();
    assert!(!screen.contains("filename"), "{screen}");
}

#[test]
fn unmanaged_files_are_left_alone() {
    let library = settled();
    library.write(&format!("{ALBUM}/rip.log"), "log");
    library.write(&format!("{ALBUM}/Scans/back.jpg"), "jpg");
    assert!(library.run(ALBUM).unwrap().ends_with("\nno changes\n"));
}

#[test]
fn works_from_inside_an_item() {
    let library = settled();
    library.write(&format!("{ALBUM}/Scans/back.jpg"), "jpg");
    assert!(library.run(&format!("{ALBUM}/Scans")).is_ok());
    let err = library.run("Miles Davis").unwrap_err();
    assert!(err.contains("not inside an item"), "{err}");
}

#[test]
fn bad_overrides_are_errors() {
    let library = settled();
    for (overrides, want) in [
        ("[item]\ngerne = \"Jazz\"", "[item] unknown field: gerne"),
        (
            "[file.\"1-09\"]\ntitle = \"X\"",
            "no such file in the lockfile",
        ),
        ("[item]\ntitle = \"X\"", "title must be set for each file"),
        ("[item]\nyear = 1959", "year can't be set here"),
        ("[item]\ndate = 1959", "date must be a quoted date"),
        ("[item]\nalbum = \"\"", "1-01: album is missing"),
        ("[names]\ntitle = \"X\"", "title must be set for each file"),
        (
            "[normalize]\nfeatured_artists = \"x\"",
            "must be one of: artist",
        ),
        (
            "[file.\"1-02\"]\nnumber = 1\ntitle = \"SO WHAT\"",
            "1-01 and 1-02",
        ),
        ("[itme]\n", "unknown key: itme"),
    ] {
        library.write(&format!("{ALBUM}/.jeeves/overrides.toml"), overrides);
        let err = library.run(ALBUM).expect_err(overrides);
        assert!(err.contains(want), "{overrides}\n{err}");
    }
}

#[test]
fn bad_templates_are_errors() {
    for (from, to, want) in [
        ("{{ album }}", "{{ albun }}", "unknown field: albun"),
        ("{{ album }}", "{{ title }}", "can't name a folder"),
        ("{{ album }}", "{{ album", "template: "),
        // Found even in a branch that isn't taken.
        (
            "({{ year }})",
            "{% if genre %}{{ x }}{% endif %}",
            "field: x",
        ),
    ] {
        let library = settled();
        library.write(".jeeves/library.toml", MUSIC.replace(from, to));
        let err = library.run(ALBUM).expect_err(to);
        assert!(err.contains(want), "{to}\n{err}");
    }
}

#[test]
fn a_lockfile_name_cannot_leave_the_item() {
    let library = settled();
    let path = format!("{ALBUM}/.jeeves/lock.toml");
    let lock = fs::read_to_string(library.root.join(&path)).unwrap();
    library.write(&path, lock.replace("01. So What.flac", "../x.flac"));
    let err = library.run(ALBUM).unwrap_err();
    assert!(err.contains("name must be a plain file name"), "{err}");
}

/// Keeps core from drifting towards music: everything but the kind's own
/// reader is shared with the album tests.
#[test]
fn epub() {
    let library = Library::new(BOOKS);
    let item = "Austen/P&P";

    let mut zip = ZipWriter::new(std::io::Cursor::new(Vec::new()));
    for (name, content) in [
        ("mimetype", "application/epub+zip"),
        (
            "META-INF/container.xml",
            r#"<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/book.opf"/></rootfiles>
</container>"#,
        ),
        (
            "OEBPS/book.opf",
            r#"<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Pride &amp; prejudice</dc:title>
    <dc:creator>Jane Austen</dc:creator>
    <dc:language>en</dc:language>
    <dc:publisher>Penguin</dc:publisher>
  </metadata>
</package>"#,
        ),
    ] {
        zip.start_file(name, SimpleFileOptions::default()).unwrap();
        zip.write_all(content.as_bytes()).unwrap();
    }
    let epub = zip.finish().unwrap().into_inner();
    library.write(&format!("{item}/pp.epub"), epub);
    library.write(
        &format!("{item}/.jeeves/lock.toml"),
        r#"
version = 1
metadata = "none"

[item]
title = "Pride & Prejudice"
author = ["Jane Austen"]
language = "en"
date = "1813-01-28"

[file."1"]
name = "pp.epub"
hash = "sha256:00"
"#,
    );
    library.write(
        &format!("{item}/.jeeves/overrides.toml"),
        "[item]\nseries = \"Classics\"\n",
    );

    let want = "\
Austen/P&P
  title:
    - Pride & prejudice
    + Pride & Prejudice
  series:
    + Classics
  date:
    + 1813-01-28
  publisher:
    - Penguin
  folder:
    - Austen/P&P
    + Jane Austen/Pride & Prejudice
  1 filename:
    - pp.epub
    + Pride & Prejudice.epub

6 changes
";
    assert_eq!(library.run(item).unwrap(), want);
}
