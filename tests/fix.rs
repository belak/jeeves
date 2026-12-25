//! Changes generated media, through the binary.

mod common;

use std::fs;
use std::io::Write;
use std::os::unix::process::ExitStatusExt;
use std::path::PathBuf;
use std::process::Command;

use common::{ALBUM, Library, MUSIC, kind_of_blue, settled, snapshot, tags};

/// An album that needs its tags written, its files renamed, and its folder
/// moved.
fn messy() -> Library {
    let mut first = tags("1/2", "so what");
    first.push(("ENCODER", "Some Ripper"));
    let second = tags("2", "blue in green");
    let library =
        kind_of_blue("incoming/kob", [("a.flac", first), ("b.flac", second)]);
    library.write("incoming/kob/rip.log", "log");
    library.write(
        "incoming/kob/.jeeves/overrides.toml",
        "# mine\n[item]\ngenre = \"Jazz\"\n",
    );
    library
}

const FIRST: &str = "Miles Davis/Kind of Blue (1959)/01. So What.flac";
const SECOND: &str = "Miles Davis/Kind of Blue (1959)/02. Blue in Green.flac";

fn assert_fixed(library: &Library) {
    library.assert_settled();
    assert_eq!(
        library.tags(FIRST),
        [
            "ALBUM=Kind of Blue",
            "ALBUMARTIST=Miles Davis",
            "ARTIST=Miles Davis",
            "DATE=1959-08-17",
            "DISCNUMBER=1",
            "DISCTOTAL=1",
            "GENRE=Jazz",
            "REPLAYGAIN_ALBUM_GAIN=2.74 dB",
            "REPLAYGAIN_ALBUM_PEAK=0.302124",
            "REPLAYGAIN_TRACK_GAIN=2.74 dB",
            "REPLAYGAIN_TRACK_PEAK=0.302124",
            "TITLE=So What",
            "TRACKNUMBER=1",
            "TRACKTOTAL=2",
        ]
    );
    assert!(library.tags(SECOND).contains(&"TITLE=Blue in Green".into()));
    assert_eq!(library.read(&format!("{ALBUM}/rip.log")), "log");
    let overrides = library.read(&format!("{ALBUM}/.jeeves/overrides.toml"));
    assert!(overrides.starts_with("# mine\n"));
    assert!(!library.exists("incoming"), "empty folders are removed");

    // Nothing is left over, and the audio still decodes to the same thing.
    let jeeves = library.root.join(ALBUM).join(".jeeves");
    let names: Vec<_> = snapshot(&jeeves)
        .into_keys()
        .map(|p| p.strip_prefix(&jeeves).unwrap().to_owned())
        .collect();
    assert_eq!(names, ["lock.toml", "overrides.toml"].map(PathBuf::from));
    assert!(!jeeves.join("staging").exists());
    for path in [FIRST, SECOND] {
        let mut flac = Command::new("flac");
        flac.args(["--test", "--silent"])
            .arg(library.root.join(path));
        assert!(flac.status().unwrap().success());
    }
}

#[test]
fn fixes_tags_names_and_folder() {
    let library = messy();
    let out = library.fix(".");
    assert!(out.ends_with("fixed 1 item\n"), "{out}");
    assert_fixed(&library);
}

#[test]
fn a_kill_at_any_point_is_recovered_from() {
    let mut at = 0;
    loop {
        at += 1;
        let library = messy();
        let originals = snapshot(&library.root.join("incoming/kob"));
        let run = |at: u32| {
            library
                .command(&["fix", "--yes"])
                .env("JEEVES_CRASH_AT", at.to_string())
                .output()
                .unwrap()
        };
        let out = run(at);
        if out.status.success() {
            break;
        }
        assert_eq!(out.status.signal(), Some(9), "{at}");

        // Every audio file is whole, wherever it is.
        let files = snapshot(&library.root);
        let audio = files.keys().filter(|p| {
            let staged = p.components().any(|c| c.as_os_str() == "staging");
            !staged && fs::read(p).unwrap().starts_with(b"fLaC")
        });
        let mut count = 0;
        for path in audio {
            let mut flac = Command::new("flac");
            flac.args(["--test", "--silent"]).arg(path);
            assert!(flac.status().unwrap().success(), "{at}: {path:?}");
            count += 1;
        }
        assert_eq!(count, 2, "{at}: {:?}", files.keys());
        assert_eq!(originals.len(), 5);

        // Dying again while recovering is no different.
        run(1);
        library.jeeves(&["fix", "--yes"]).unwrap();
        assert_fixed(&library);
    }
    assert!(at > 12, "only {at} crash points");
}

#[test]
fn interrupted_renames_are_reported_until_fixed() {
    let library = messy();
    // Late enough that every file is out of the way.
    let mut at = 1;
    while !library.exists("incoming/kob/.jeeves/renaming/1") {
        let mut fix = library.command(&["fix", "--yes"]);
        fix.env("JEEVES_CRASH_AT", at.to_string()).output().unwrap();
        at += 1;
        assert!(at < 30);
    }
    for args in [&["status"][..], &["fix", "--dry-run"]] {
        let before = snapshot(&library.root);
        let err = library.jeeves(args).unwrap_err();
        assert!(err.contains("an earlier run was interrupted"), "{err}");
        assert_eq!(snapshot(&library.root), before);
    }
    let out = library.jeeves(&["fix", "--yes"]).unwrap();
    let want = format!("finished interrupted renames: {ALBUM}\n");
    assert!(out.starts_with(&want), "{out}");
    assert_fixed(&library);
}

#[test]
fn files_can_swap_names() {
    let library = settled();
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        "[file.\"1-01\"]\nnumber = 2\ntitle = \"Blue in Green\"\n\
         [file.\"1-02\"]\nnumber = 1\ntitle = \"So What\"\n",
    );
    let before = snapshot(&library.root.join(ALBUM));
    library.fix(".");
    let after = snapshot(&library.root.join(ALBUM));
    assert_eq!(
        before.keys().collect::<Vec<_>>(),
        after.keys().collect::<Vec<_>>()
    );
    assert!(library.tags(FIRST).contains(&"TITLE=So What".into()));
}

/// A release with one disc, whose tracks have the same title and number once
/// the second is moved to a disc 2.
fn moved_to_disc_2(item: &str) -> Library {
    let library = settled();
    let lock = format!("{ALBUM}/.jeeves/lock.toml");
    let text = library.read(&lock);
    let text = text.replace("[item]\n", "[item]\ndiscs = 1\n");
    library.write(&lock, text.replace("Blue in Green\"\n", "So What\"\n"));
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        format!("[item]\n{item}[file.\"1-02\"]\ndisc = 2\nnumber = 1\n"),
    );
    library
}

#[test]
fn a_track_can_move_to_a_disc_the_release_lacks() {
    let library = moved_to_disc_2("");
    library.fix(".");
    for disc in ["1", "2"] {
        let tags = library.tags(&format!("{ALBUM}/{disc}.01. So What.flac"));
        for tag in [
            &format!("DISCNUMBER={disc}"),
            "DISCTOTAL=2",
            "TITLE=So What",
            "TRACKNUMBER=1",
            "TRACKTOTAL=1",
        ] {
            assert!(tags.contains(&tag.into()), "{tag}: {tags:?}");
        }
    }
}

#[test]
fn an_overridden_disc_count_is_used_as_it_is() {
    let library = moved_to_disc_2("discs = 5\n");
    library.fix(".");
    let tags = library.tags(&format!("{ALBUM}/2.01. So What.flac"));
    assert!(tags.contains(&"DISCTOTAL=5".into()), "{tags:?}");

    // One that is too low counts too, so the names leave out the disc.
    let library = moved_to_disc_2("discs = 1\n");
    let err = library.run(".").unwrap_err();
    assert!(
        err.contains("would both be named 01. So What.flac"),
        "{err}"
    );
    let path = format!("{ALBUM}/.jeeves/overrides.toml");
    let text = library.read(&path);
    library.write(&path, text + "title = \"Other\"\n");
    library.fix(".");
    let tags = library.tags(&format!("{ALBUM}/01. Other.flac"));
    for tag in ["DISCNUMBER=2", "DISCTOTAL=1"] {
        assert!(tags.contains(&tag.into()), "{tag}: {tags:?}");
    }
}

#[test]
fn letter_case_can_change() {
    let library = settled();
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        "[item]\nalbum = \"KIND OF BLUE\"\nalbumartist = \"MILES DAVIS\"\n\
         [file.\"1-01\"]\ntitle = \"SO WHAT\"\n",
    );
    library.fix(".");
    let paths = snapshot(&library.root);
    let want = "MILES DAVIS/KIND OF BLUE (1959)/01. SO WHAT.flac";
    assert!(paths.contains_key(&library.root.join(want)), "{paths:?}");
}

/// Items that disagree about a shared folder's spelling must not rename it
/// back and forth.
#[test]
fn a_shared_parent_settles() {
    let library = settled();
    let from = library.root.join(ALBUM);
    let copy = library.root.join("Miles Davis/Copy (1959)");
    let status = Command::new("cp").arg("-R").args([&from, &copy]).status();
    assert!(status.unwrap().success());
    library.write(
        "Miles Davis/Copy (1959)/.jeeves/overrides.toml",
        "[item]\nalbum = \"Copy\"\nalbumartist = \"MILES DAVIS\"\n",
    );
    library.jeeves(&["fix", "--yes"]).unwrap();
    library.assert_settled();
}

/// A lockfile for one MP3, without the right hash.
const BONUS: &str = r#"
version = 1
metadata = "musicbrainz:7e2d1c3a"
[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"
genre = "Jazz"
mb_albumid = "album"
[file."1-01"]
name = "bonus.MP3"
hash = "mpeg-md5:00"
title = "Bönus"
artist_credit = ["Miles Davis"]
composer = "Bill Evans"
comment = "hi"
number = 1
disc = 1
mb_trackid = "recording"
mb_artistid = ["one", "two"]
"#;

#[test]
fn mp3() {
    let library = Library::new(MUSIC);
    let mut before = tags("1/2", "Bonus");
    before.extend([
        ("MUSICBRAINZ_TRACKID", "old"),
        ("LYRICS", "la la"),
        ("PUBLISHER", "Columbia"),
        ("CUSTOM", "x"),
        ("REPLAYGAIN_REFERENCE_LOUDNESS", "89.0 dB"),
    ]);
    library.mp3("in/bonus.MP3", 3, &before);
    let cover = common::jpeg(300, 300, 1);
    library.embed("in/bonus.MP3", &[("Front Cover", &cover)]);
    library.write("in/.jeeves/lock.toml", BONUS);
    library.correct_hash("in");

    let screen = library.run("in").unwrap();
    for lost in [
        "PUBLISHER:\n    - Columbia",
        "CUSTOM:\n    - x",
        "- la la",
        "- 89.0",
    ] {
        assert!(screen.contains(lost), "{lost}\n{screen}");
    }
    library.fix(".");
    assert_eq!(
        library.tags(&format!("{ALBUM}/01. Bönus.mp3")),
        [
            "ALBUM=Kind of Blue",
            "ALBUMARTIST=Miles Davis",
            "ARTIST=Miles Davis",
            "COMMENT=hi",
            "COMPOSER=Bill Evans",
            "DATE=1959-08-17",
            "DISCNUMBER=1",
            "DISCTOTAL=1",
            "GENRE=Jazz",
            "MUSICBRAINZ_ALBUMID=album",
            "MUSICBRAINZ_ARTISTID=one",
            "MUSICBRAINZ_ARTISTID=two",
            "MUSICBRAINZ_TRACKID=recording",
            "REPLAYGAIN_ALBUM_GAIN=3.23 dB",
            "REPLAYGAIN_ALBUM_PEAK=0.329437",
            "REPLAYGAIN_TRACK_GAIN=3.23 dB",
            "REPLAYGAIN_TRACK_PEAK=0.329437",
            "TITLE=Bönus",
            "TRACKNUMBER=1",
            "TRACKTOTAL=1",
        ]
    );
    let covers = library.covers(&format!("{ALBUM}/01. Bönus.mp3"));
    assert_eq!(covers, common::front(&cover));
}

/// Lame writes ID3v2.3, which keeps the year apart from the rest of the date
/// and the genre as a number, and ID3v1.
#[test]
fn old_mp3_tags() {
    let library = Library::new(MUSIC);
    library.mp3("in/bonus.MP3", 3, &[]);
    let path = library.root.join("in/bonus.MP3");
    let plain = path.with_extension("plain");
    fs::rename(&path, &plain).unwrap();
    let status = Command::new("lame")
        .args(["--silent", "--mp3input", "--add-id3v2"])
        .args(["--tt", "Old", "--ty", "1959", "--tg", "8", "--tn", "1/2"])
        .args([&plain, &path])
        .status();
    assert!(status.unwrap().success());
    fs::remove_file(plain).unwrap();
    library.write("in/.jeeves/lock.toml", BONUS);
    library.correct_hash("in");

    let screen = library.run("in").unwrap();
    for change in ["date:\n    - 1959\n    +", "title:\n    - Old\n"] {
        assert!(screen.contains(change), "{change}\n{screen}");
    }
    assert!(!screen.contains("  genre:"), "it is Jazz already\n{screen}");
    library.fix(".");
}

#[test]
fn mp3_hashes_are_cached() {
    let library = Library::new(MUSIC);
    library.mp3("in/bonus.MP3", 3, &[]);
    library.write("in/.jeeves/lock.toml", BONUS);
    library.correct_hash("in");
    library.run("in").unwrap();

    // A wrong hash in the cache shows that it is used, until the file changes.
    let hashes = library.cache.join("jeeves/hashes");
    let cached = snapshot(&hashes).into_iter().next().unwrap();
    let text = String::from_utf8(cached.1).unwrap();
    let (before, _) = text.split_once("mpeg-md5:").unwrap();
    fs::write(&cached.0, format!("{before}mpeg-md5:00\"\n")).unwrap();
    assert!(library.run("in").is_err());
    let path = library.root.join("in/bonus.MP3");
    fs::write(&path, fs::read(&path).unwrap()).unwrap();
    library.run("in").unwrap();

    // One that can't be read is the same as none.
    fs::write(&cached.0, "nonsense").unwrap();
    library.fix(".");
}

#[test]
fn asks_before_changing_anything() {
    let library = messy();
    let before = snapshot(&library.root);
    let err = library.jeeves(&["fix"]).unwrap_err();
    assert!(err.contains("without a terminal"), "{err}");
    assert_eq!(snapshot(&library.root), before);

    // Python gives the command a terminal.
    let script = "import pty, sys; \
                  sys.exit(pty.spawn(sys.argv[1:]) >> 8)";
    let answer = |answer: &str| {
        let jeeves = env!("CARGO_BIN_EXE_jeeves");
        let mut child = library.command(&[]);
        let envs: Vec<_> = child
            .get_envs()
            .filter_map(|(k, v)| Some((k.to_owned(), v?.to_owned())))
            .collect();
        child = Command::new("python3");
        let mut child = child
            .args(["-I", "-c", script, jeeves, "fix"])
            .envs(envs)
            .current_dir(&library.root)
            .stdin(std::process::Stdio::piped())
            .stdout(std::process::Stdio::piped())
            .spawn()
            .unwrap();
        child
            .stdin
            .take()
            .unwrap()
            .write_all(answer.as_bytes())
            .unwrap();
        let out = child.wait_with_output().unwrap();
        assert!(out.status.success());
        String::from_utf8_lossy(&out.stdout).into_owned()
    };
    let out = answer("n\n");
    assert!(out.contains("nothing was changed"), "{out}");
    assert_eq!(snapshot(&library.root), before);
    let out = answer("y\n");
    assert!(out.contains("fixed 1 item"), "{out}");
    assert_fixed(&library);
}

#[test]
fn a_renamed_file_changes_nothing_until_restored() {
    let library = messy();
    let album = library.root.join("incoming/kob");
    fs::rename(album.join("b.flac"), album.join("c.flac")).unwrap();
    let before = snapshot(&library.root);
    let err = library.jeeves(&["fix", "--yes"]).unwrap_err();
    assert!(err.contains("missing: b.flac (1-02)"), "{err}");
    assert_eq!(snapshot(&library.root), before);

    fs::rename(album.join("c.flac"), album.join("b.flac")).unwrap();
    library.jeeves(&["fix", "--yes"]).unwrap();
    assert_fixed(&library);
}

#[test]
fn names_that_are_taken_are_errors() {
    let library = messy();
    library.write("incoming/kob/01. so what.FLAC", "someone else's");
    let err = library.jeeves(&["fix", "--yes"]).unwrap_err();
    assert!(err.contains("needs a name that is taken"), "{err}");

    fs::remove_file(library.root.join("incoming/kob/01. so what.FLAC"))
        .unwrap();
    library.write(&format!("{ALBUM}/notes.txt"), "someone else's");
    let before = snapshot(&library.root);
    let err = library.jeeves(&["fix", "--yes"]).unwrap_err();
    assert!(err.contains("already exists"), "{err}");
    assert_eq!(snapshot(&library.root), before);
}

#[test]
fn one_bad_item_does_not_stop_the_others() {
    let library = messy();
    library.write("Bad/Item/.jeeves/lock.toml", "version = 9");
    let err = library.jeeves(&["fix", "--yes"]).unwrap_err();
    assert!(err.contains("unsupported version: 9"), "{err}");
    fs::remove_dir_all(library.root.join("Bad")).unwrap();
    assert_fixed(&library);
}

/// Everything but the item folder can be lost or moved.
#[test]
fn an_item_can_be_copied_without_the_cache() {
    let library = messy();
    library.fix(".");
    let other = Library::new(MUSIC);
    fs::create_dir_all(other.root.join("elsewhere")).unwrap();
    let status = Command::new("cp")
        .arg("-R")
        .arg(library.root.join(ALBUM))
        .arg(other.root.join("elsewhere/album"))
        .status();
    assert!(status.unwrap().success());
    other.fix(".");
    assert!(other.tags(FIRST).contains(&"GENRE=Jazz".into()));
}

#[test]
fn status_summarizes_each_item() {
    let library = messy();
    library.write("incoming/kob/stray.flac", "");
    let out = library.command(&["status"]).output().unwrap();
    let stdout = String::from_utf8(out.stdout).unwrap();
    let stderr = String::from_utf8(out.stderr).unwrap();
    assert!(out.status.success());
    let want = "incoming/kob: 7 changes\n1 item, 1 out of date\n";
    assert_eq!(stdout, want);
    let want = "warning: not in the lockfile: incoming/kob/stray.flac\n";
    assert_eq!(stderr, want);

    library.write("incoming/kob/Scans/.jeeves/lock.toml", "");
    let err = library.jeeves(&["status"]).unwrap_err();
    assert!(err.contains("an item inside another one"), "{err}");
}

#[test]
fn init_makes_a_library() {
    let dir = tempfile::tempdir().unwrap();
    let jeeves = |args: &[&str]| {
        let mut command = Command::new(env!("CARGO_BIN_EXE_jeeves"));
        command
            .arg("-C")
            .arg(dir.path())
            .args(args)
            .output()
            .unwrap()
    };
    assert!(!jeeves(&["init", "films"]).status.success());
    assert!(!jeeves(&["status"]).status.success());
    assert!(jeeves(&["init", "music"]).status.success());
    let status = jeeves(&["status"]);
    assert_eq!(String::from_utf8_lossy(&status.stdout), "0 items\n");

    fs::create_dir(dir.path().join("inner")).unwrap();
    let again = jeeves(&["-C", "inner", "init", "music"]);
    assert!(!again.status.success());
    let again = jeeves(&["init", "music"]);
    let stderr = String::from_utf8_lossy(&again.stderr);
    assert!(stderr.contains("already in the library"), "{stderr}");
}
