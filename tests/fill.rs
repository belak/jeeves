//! `sync` into a synced library that doesn't have the items yet.

mod common;

use std::collections::BTreeMap;
use std::fs::{self, File, Permissions};
use std::os::unix::fs::{MetadataExt, PermissionsExt, symlink};
use std::os::unix::process::ExitStatusExt;
use std::path::PathBuf;
use std::thread;
use std::time::{Duration, Instant};

use common::musicbrainz::Server;
use common::{
    ALBUM, GAINS, Library, MUSIC, everything, front, jpeg, settled, snapshot,
    tags,
};

const SYNC: [&str; 4] = ["-C", "../ipod", "sync", "--yes"];
const AS_THEY_ARE: &str =
    "files are copied as they are, because `convert` isn't set in library.toml";

/// Adds an album of one FLAC, which has no tags yet.
fn album(library: &Library, folder: &str, tone: i16, artist: &str, name: &str) {
    let md5 = library.flac(&format!("{folder}/x.flac"), tone, &[]);
    let lock = format!(
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"{name}\"\n\
         albumartist = \"{artist}\"\n[file.\"1-01\"]\nname = \"x.flac\"\n\
         hash = \"flac-md5:{md5}\"\ntitle = \"Song {tone}\"\nnumber = 1\n"
    );
    library.write(&format!("{folder}/.jeeves/lock.toml"), lock);
}

fn init(library: &Library) {
    fs::create_dir(library.root.join("../ipod")).unwrap();
    library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
}

/// One settled album, one that `fix` hasn't seen, and an empty synced library.
fn archive() -> Library {
    let library = settled();
    album(&library, "incoming/x", 7, "Björk", "Début");
    library.write("incoming/x/rip.log", "log");
    library.write("incoming/x/album.cue", "cue");
    init(&library);
    library
}

/// Everything in a folder but manifests' names and times, by relative path.
fn media(library: &Library, dir: &str) -> BTreeMap<PathBuf, Vec<u8>> {
    let root = library.root.join(dir).canonicalize().unwrap();
    snapshot(&root)
        .into_iter()
        .map(|(p, data)| (p.strip_prefix(&root).unwrap().to_owned(), data))
        .filter(|(path, _)| !path.starts_with(".jeeves"))
        .collect()
}

fn paths(library: &Library, dir: &str) -> Vec<String> {
    let files = media(library, dir).into_keys();
    files
        .map(|path| path.to_str().unwrap().to_owned())
        .collect()
}

/// The texts of the manifests, in order.
fn manifests(library: &Library) -> Vec<String> {
    let dir = library.root.join("../ipod/.jeeves/manifest");
    if !dir.exists() {
        return vec![];
    }
    let texts = snapshot(&dir).into_values();
    texts.map(|text| String::from_utf8(text).unwrap()).collect()
}

/// Runs a command, and returns whether it worked, its output, and its errors.
fn run(library: &Library, args: &[&str]) -> (bool, String, String) {
    let out = library.command(args).output().unwrap();
    assert!(matches!(out.status.code(), Some(0 | 1)), "{out:?}");
    (
        out.status.success(),
        String::from_utf8(out.stdout).unwrap(),
        String::from_utf8(out.stderr).unwrap(),
    )
}

/// Checks that syncing again does nothing.
fn assert_synced(library: &Library) {
    let before = everything(library);
    let (ok, out, err) = run(library, &SYNC);
    assert_eq!((ok, &out[..], &err[..]), (true, "no changes\n", ""));
    assert_eq!(everything(library), before);
}

/// Runs a sync that fails and writes nothing, and returns its errors.
fn refused(library: &Library, args: &[&str]) -> String {
    let before = everything(library);
    let (ok, _, err) = run(library, args);
    assert!(!ok, "{args:?}");
    assert_eq!(everything(library), before, "{args:?} wrote something");
    err
}

fn configure(library: &Library, from: &str, to: &str) {
    let path = "../ipod/.jeeves/library.toml";
    let text = library.read(path);
    assert!(text.contains(from), "{text}");
    library.write(path, text.replace(from, to));
}

#[test]
fn copies_hold_what_fix_would_write() {
    let library = archive();
    library.write(
        "incoming/x/.jeeves/overrides.toml",
        "[item]\ngenre = \"Pop\"\ndate = \"1993-07-05\"\n\
         [names]\nalbum = \"Short\"\n\
         [file.\"1-01\"]\ntitle = \"Ós\"\n",
    );
    library.write("incoming/x/cover.jpg", jpeg(300, 300, 1));
    library.write("incoming/x/.jeeves/staging/old", "");
    configure(
        &library,
        "path = [\n  \"{{ albumartist }}\",",
        "ascii = true\npath = [\n  \"{{ genre or 'None' }}\",",
    );
    let before = snapshot(&library.root);
    let (ok, out, err) = run(&library, &SYNC);
    assert!(ok, "{err}");
    let copied = paths(&library, "../ipod");
    let mine = "Pop/Short (1993)/01. Os.flac";
    assert_eq!(
        copied,
        [
            "None/Kind of Blue (1959)/01. So What.flac",
            "None/Kind of Blue (1959)/02. Blue in Green.flac",
            mine,
        ]
    );
    let size: u64 = ["incoming/x/x.flac"]
        .into_iter()
        .map(str::to_owned)
        .chain(
            ["01. So What.flac", "02. Blue in Green.flac"]
                .map(|name| format!("{ALBUM}/{name}")),
        )
        .map(|p| fs::metadata(library.root.join(p)).unwrap().len())
        .sum();
    assert_eq!(
        out,
        format!(
            "None/Kind of Blue (1959): copy 2 files\n\
             Pop/Short (1993): copy 1 file\n\n\
             2 items, 3 files, {:.1} kB\n{AS_THEY_ARE}\nsynced 2 items\n",
            size as f64 / 1000.0
        )
    );
    assert_eq!(snapshot(&library.root), before, "the source changed");
    // A settled file needs no changes at all.
    assert_eq!(
        fs::read(library.root.join(ALBUM).join("01. So What.flac")).unwrap(),
        fs::read(library.root.join("../ipod").join(&copied[0])).unwrap()
    );
    assert_synced(&library);

    let mine = format!("../ipod/{mine}");
    let (got, covers) = (library.tags(&mine), library.covers(&mine));
    assert!(got.contains(&"TITLE=Ós".into()), "{got:?}");
    assert!(got.contains(&"ALBUM=Début".into()), "{got:?}");
    assert!(got.contains(&"TRACKTOTAL=1".into()), "{got:?}");
    assert!(got.contains(&format!("{}={}", GAINS[0].0, GAINS[0].1)));
    assert_eq!(covers.len(), 1);

    // A manifest is enough to go on without the archive.
    let manifest = manifests(&library).pop().unwrap();
    for part in [
        "version = 1\nsource = \"incoming/x\"\npath = \"Pop/Short (1993)\"\n",
        "\nalbum = \"Début\"\n",
        "\nyear = 1993\n",
        "\nalbum_gain = \"2.74 dB\"\n",
        "\ncover = { hash = \"md5:",
        "label = \"300x300 JPEG, ",
        "\n[names]\nalbum = \"Short\"\n",
        "\n[file.1-01]\nname = \"01. Os.flac\"\nsource = \"flac-md5:",
        "\nhash = \"flac-md5:",
        "\nmade = \"copy\"\nsize = ",
        "\ntitle = \"Ós\"\n",
        "\ndisc_tracks = 1\n",
    ] {
        assert!(manifest.contains(part), "{part}: {manifest}");
    }

    // The archive's own file gets the same.
    library.jeeves(&["fix", "--yes"]).unwrap();
    let fixed = "Björk/Short (1993)/01. Ós.flac";
    assert_eq!(library.tags(fixed), got);
    assert_eq!(library.covers(fixed), covers);
}

#[test]
fn copies_mp3s_and_pictures_that_fix_keeps() {
    let library = Library::new(MUSIC);
    let image = jpeg(200, 200, 3);
    library.mp3("a/1.mp3", 1, &[("TITLE", "old"), ("ENCODER", "x")]);
    library.embed("a/1.mp3", &[("Back Cover", &image)]);
    library.write(
        "a/.jeeves/lock.toml",
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"A\"\n\
         albumartist = \"B\"\n[file.\"1-01\"]\nname = \"1.mp3\"\n\
         hash = \"mpeg-md5:00\"\ntitle = \"T\"\nnumber = 1\n",
    );
    library.correct_hash("a");
    init(&library);
    let before = snapshot(&library.root);
    run(&library, &SYNC);
    assert_eq!(snapshot(&library.root), before);
    assert_eq!(paths(&library, "../ipod"), ["B/A/01. T.mp3"]);
    assert_synced(&library);
    let copy = "../ipod/B/A/01. T.mp3";
    let (got, covers) = (library.tags(copy), library.covers(copy));
    assert!(got.contains(&"TITLE=T".into()), "{got:?}");
    assert!(!got.iter().any(|tag| tag.contains("ENCODER")), "{got:?}");
    assert_eq!(covers.len(), 1);
    assert_ne!(covers, front(&image));
    library.jeeves(&["fix", "--yes"]).unwrap();
    // Only the copy has the total in the same tag as the number.
    let mut fixed = library.tags("B/A/01. T.mp3");
    fixed.retain(|tag| tag != "TRACKTOTAL=1");
    let number = fixed.iter_mut().find(|tag| *tag == "TRACKNUMBER=1");
    number.unwrap().push_str("/1");
    assert_eq!(fixed, got);
    assert_eq!(library.covers("B/A/01. T.mp3"), covers);
}

#[test]
fn a_kill_at_any_point_is_recovered_from() {
    let library = archive();
    let source = snapshot(&library.root);
    library.jeeves(&SYNC).unwrap();
    let want = media(&library, "../ipod");
    let ipod = library.root.join("../ipod");
    let settings = library.read("../ipod/.jeeves/library.toml");
    let mut at = 0;
    let mut resumed = 0;
    loop {
        at += 1;
        fs::remove_dir_all(&ipod).unwrap();
        library.write("../ipod/.jeeves/library.toml", &settings);
        let crash = |at: u32| {
            let mut command = library.command(&SYNC);
            command.env("JEEVES_CRASH_AT", at.to_string());
            command.output().unwrap()
        };
        let out = crash(at);
        if out.status.success() {
            break;
        }
        assert_eq!(out.status.signal(), Some(9), "{at}: {out:?}");
        let check = || {
            assert_eq!(snapshot(&library.root), source, "{at}");
            // An item is there completely or not at all.
            let now = media(&library, "../ipod");
            assert!(now.iter().all(|(p, data)| want[p] == *data), "{at}");
            for (folder, count) in [("Miles Davis", 2), ("Björk", 1)] {
                let found = now.keys().filter(|p| p.starts_with(folder));
                assert!([0, count].contains(&found.count()), "{at}");
            }
            now
        };
        check();
        // Dying again is no different.
        crash(1);
        let now = check();
        let times = || {
            let paths = now.keys().map(|path| ipod.join(path));
            let stat = paths.map(|path| fs::metadata(path).unwrap());
            stat.map(|s| (s.ino(), s.ctime_nsec())).collect::<Vec<_>>()
        };
        let before = times();
        resumed += usize::from(!before.is_empty());
        library
            .jeeves(&["-C", "../ipod", "sync", "--dry-run"])
            .unwrap();
        let out = library.jeeves(&SYNC).unwrap();
        assert_eq!(times(), before, "{at}: copied again");
        assert!(!now.contains_key(&PathBuf::from(ALBUM)) || !out.is_empty());
        assert_eq!(media(&library, "../ipod"), want, "{at}");
        assert!(!ipod.join(".jeeves/staging").exists(), "{at}");
        assert_eq!(manifests(&library).len(), 2, "{at}");
        assert_eq!(fs::read_dir(&ipod).unwrap().count(), 3, "{at}");
    }
    assert!(at > 10, "{at}");
    assert!(resumed > 0);
}

#[test]
fn empty_folders_from_others_stay() {
    let library = archive();
    let ipod = library.root.join("../ipod");
    let mine = ipod.join("Björk");
    let settings = library.read("../ipod/.jeeves/library.toml");
    let incoming = library.root.join("incoming");
    let away = library.root.join("../away");
    let mut unplaced = 0;
    for at in 1.. {
        fs::remove_dir_all(&ipod).unwrap();
        library.write("../ipod/.jeeves/library.toml", &settings);
        fs::create_dir(&mine).unwrap();
        let mut command = library.command(&SYNC);
        command.env("JEEVES_CRASH_AT", at.to_string());
        if command.output().unwrap().status.success() {
            break;
        }
        let saved = manifests(&library).iter().any(|m| m.contains("Björk"));
        if saved && !mine.join("Début").exists() {
            unplaced += 1;
        }
        // The item isn't copied again, so only cleaning up touches the folder.
        let copied = mine.join("Début").exists();
        fs::rename(&incoming, &away).unwrap();
        library.jeeves(&SYNC).unwrap();
        fs::rename(&away, &incoming).unwrap();
        assert!(mine.is_dir(), "{at}");
        let kept = manifests(&library).iter().any(|m| m.contains("Björk"));
        assert_eq!(kept, copied, "{at}");
    }
    assert!(unplaced > 0);

    // Nor does a failed rename remove them.
    fs::remove_dir_all(&ipod).unwrap();
    library.write("../ipod/.jeeves/library.toml", &settings);
    fs::create_dir(&mine).unwrap();
    fs::set_permissions(&mine, Permissions::from_mode(0o555)).unwrap();
    let (ok, out, err) = run(&library, &SYNC);
    fs::set_permissions(&mine, Permissions::from_mode(0o755)).unwrap();
    assert!(!ok);
    assert!(out.ends_with("synced 1 item\n"), "{out}");
    assert!(err.contains("ermission denied"), "{err}");
    assert_eq!(fs::read_dir(&mine).unwrap().count(), 0);
    assert_eq!(manifests(&library).len(), 1);
    library.jeeves(&SYNC).unwrap();
    assert_synced(&library);
}

#[test]
fn fix_waits_for_a_sync_that_reads() {
    let library = archive();
    let before = snapshot(&library.root);
    // As a `sync` that is copying the item would.
    let lock = File::open(library.root.join("incoming/x/.jeeves")).unwrap();
    lock.lock_shared().unwrap();
    let fix = ["fix", "--yes", "incoming"];
    let err = library.jeeves(&fix).unwrap_err();
    let want = "incoming/x: another run of jeeves is still reading it, so try \
                again when that is done";
    assert!(err.contains(want), "{err}");
    assert_eq!(snapshot(&library.root), before);
    // Others can still read it.
    library.jeeves(&SYNC).unwrap();

    let started = Instant::now();
    let release = thread::spawn(move || {
        thread::sleep(Duration::from_secs(1));
        drop(lock);
    });
    library.jeeves(&fix).unwrap();
    assert!(started.elapsed() >= Duration::from_secs(1));
    release.join().unwrap();

    // It doesn't wait for one that changes the item.
    let lock = File::open(library.root.join(ALBUM).join(".jeeves")).unwrap();
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        "[item]\ngenre = \"X\"\n",
    );
    lock.lock().unwrap();
    let err = library.jeeves(&["fix", "--yes"]).unwrap_err();
    assert!(
        err.contains("another run of jeeves is working on it"),
        "{err}"
    );
}

/// Runs a command while nobody can read a folder.
fn without(
    library: &Library,
    folder: &str,
    args: &[&str],
) -> (bool, String, String) {
    let path = library.root.join(folder);
    fs::set_permissions(&path, Permissions::from_mode(0o000)).unwrap();
    let result = run(library, args);
    fs::set_permissions(&path, Permissions::from_mode(0o755)).unwrap();
    result
}

#[test]
fn folders_that_cant_be_read_are_left_out() {
    let library = archive();
    fs::create_dir(library.root.join("lost+found")).unwrap();
    let warning = |folder: &str| {
        format!("warning: left out, since it can't be read: {folder}\n")
    };
    let (ok, out, err) = without(&library, "lost+found", &SYNC);
    assert_eq!((ok, err), (true, warning("lost+found")));
    assert!(out.ends_with("synced 2 items\n"), "{out}");

    // What was synced from one before isn't taken as removed.
    let before = everything(&library);
    for folder in ["incoming", "incoming/x", "incoming/x/.jeeves"] {
        let (ok, out, err) = without(&library, folder, &SYNC);
        let named = folder.trim_end_matches("/.jeeves");
        assert_eq!((ok, &out[..]), (true, "no changes\n"), "{folder}");
        assert_eq!(err, warning(named));
    }
    assert_eq!(everything(&library), before);

    let (ok, out, err) = without(&library, "incoming", &["status"]);
    assert_eq!((ok, &out[..]), (true, "1 item\n"));
    assert_eq!(err, warning("incoming"));
    let (ok, out, err) = without(&library, "incoming", &["fix", "--yes"]);
    assert_eq!((ok, &out[..]), (true, "no changes\n"));
    assert_eq!(err, warning("incoming"));
    // One that was asked for is an error.
    let (ok, _, err) = without(&library, "incoming", &["fix", "incoming"]);
    let path = library.root.join("incoming");
    assert!(!ok);
    assert!(
        err.starts_with(&format!("error: {}: ", path.display())),
        "{err}"
    );

    fs::remove_dir_all(library.root.join("Miles Davis")).unwrap();
    let (ok, _, err) = without(&library, "incoming", &SYNC);
    assert!(!ok);
    let want = "has no items that can be read, and can't look in incoming";
    assert!(err.contains(want), "{err}");
}

#[test]
fn only_an_item_that_holds_another_is_an_error() {
    let library = archive();
    album(&library, "incoming/x/bonus", 1, "A", "Bonus");
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 2 items\n"), "{out}");
    assert_eq!(
        err,
        "error: incoming/x: holds another item, incoming/x/bonus\n"
    );
    let copied = paths(&library, "../ipod");
    assert!(copied.contains(&"A/Bonus/01. Song 1.flac".into()));
    assert!(!copied.iter().any(|path| path.starts_with("Björk")));
}

#[test]
fn a_manifest_that_cant_be_read_stops_everything() {
    let library = archive();
    library.jeeves(&SYNC).unwrap();
    album(&library, "fresh", 1, "New", "New");
    library.write("../ipod/.jeeves/manifest/1.toml", "version = ");
    let err = refused(&library, &SYNC);
    assert!(err.contains("/.jeeves/manifest/1.toml: "), "{err}");
}

#[test]
fn only_one_runs_at_a_time() {
    let library = archive();
    let before = snapshot(&library.root);
    let lock = File::open(library.root.join("../ipod/.jeeves")).unwrap();
    lock.lock().unwrap();
    let err = refused(&library, &SYNC);
    assert!(
        err.contains("another run of jeeves is working on it"),
        "{err}"
    );
    drop(lock);

    let runs: Vec<_> = (0..4)
        .map(|_| {
            let mut command = library.command(&SYNC);
            command.stdout(std::process::Stdio::piped());
            command.stderr(std::process::Stdio::piped());
            command.spawn().unwrap()
        })
        .collect();
    let mut copied = 0;
    for run in runs {
        let out = run.wait_with_output().unwrap();
        let err = String::from_utf8(out.stderr).unwrap();
        match out.status.code() {
            Some(0) => {
                let out = String::from_utf8(out.stdout).unwrap();
                copied += usize::from(out.ends_with("synced 2 items\n"));
            }
            _ => assert!(err.contains("another run of jeeves"), "{err}"),
        }
    }
    assert_eq!(copied, 1);
    assert_eq!(snapshot(&library.root), before);
    assert_eq!(manifests(&library).len(), 2);
    assert_synced(&library);
}

#[test]
fn items_that_need_the_same_place_are_errors() {
    let library = archive();
    album(&library, "w/1", 1, "Weezer", "Weezer");
    album(&library, "w/2", 2, "Weezer", "Weezer");
    album(&library, "w/3", 3, "WEEZER", "weezer");
    album(&library, "u/1", 4, "Cafe\u{301}", "Straße");
    album(&library, "u/2", 5, "Caf\u{e9}", "STRASSE");
    // Only the album is another one.
    album(&library, "w/4", 6, "Weezer", "Pinkerton");
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("\nsynced 3 items\n"), "{out}");
    let line = |from: &str, other: &str| {
        let start = format!("error: {from}: would be at ");
        let end = format!(", and so would {other}");
        let found = err
            .lines()
            .any(|line| line.starts_with(&start) && line.ends_with(&end));
        assert!(found, "{from}: {err}");
    };
    line("w/1", "w/2 and 1 more");
    line("w/2", "w/1 and 1 more");
    line("w/3", "w/1 and 1 more");
    line("u/1", "u/2");
    line("u/2", "u/1");
    assert_eq!(err.lines().count(), 5, "{err}");
    let copied = paths(&library, "../ipod");
    assert_eq!(copied.len(), 4, "{copied:?}");
    assert!(copied.contains(&"Weezer/Pinkerton/01. Song 6.flac".into()));

    // One that comes later doesn't replace what is there.
    album(&library, "z", 9, "Weezer", "PINKERTON");
    let err = refused(&library, &SYNC);
    line_in(
        &err,
        "error: w/4: would be at Weezer/Pinkerton, and so would z",
    );
}

fn line_in(text: &str, line: &str) {
    assert!(text.lines().any(|l| l == line), "{line}: {text}");
}

#[test]
fn files_that_need_the_same_name_are_errors() {
    let library = archive();
    configure(&library, "{{ '%02d' | format(number) }}. {{ title }}", "x");
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 1 item\n"), "{out}");
    assert!(
        err.contains("1-01 and 1-02 would both be named x.flac"),
        "{err}"
    );
}

#[test]
fn other_files_are_never_replaced() {
    let library = archive();
    album(&library, "a", 1, "Link", "A");
    album(&library, "b", 2, "File", "B");
    album(&library, "c", 3, "Nested", "C");
    library.write(&format!("../ipod/{ALBUM}/01. So What.flac"), "mine");
    library.write("../ipod/File", "mine");
    library.write("../ipod/Nested/.jeeves/library.toml", MUSIC);
    library.write("../ipod/notes.txt", "mine");
    fs::create_dir(library.root.join("../elsewhere")).unwrap();
    symlink("../elsewhere", library.root.join("../ipod/Link")).unwrap();
    let theirs = media(&library, "../ipod");
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 1 item\n"), "{out}");
    line_in(
        &err,
        &format!(
            "error: {ALBUM}: is in the way, since it isn't from Jeeves, so \
             move or delete it"
        ),
    );
    let not_a_folder = "needs a folder where something else is";
    line_in(&err, &format!("error: Link/A: {not_a_folder}: Link"));
    line_in(&err, &format!("error: File/B: {not_a_folder}: File"));
    line_in(
        &err,
        "error: Nested/C: would be inside another library: Nested",
    );
    let mut now = media(&library, "../ipod");
    now.retain(|path, _| !path.starts_with("Björk"));
    assert_eq!(now, theirs);
    assert_eq!(
        fs::read_dir(library.root.join("../elsewhere"))
            .unwrap()
            .count(),
        0
    );

    // What appears after the review isn't replaced either.
    let server = Server::new();
    fs::remove_dir_all(library.root.join("../ipod/Miles Davis")).unwrap();
    let foreign = format!("../ipod/{ALBUM}");
    let meanwhile = format!("mkdir -p '{foreign}'; echo > '{foreign}/x'");
    let args = ["-C", "../ipod", "sync"];
    server.type_after(&library, &args, "y\n", &meanwhile);
    let files = paths(&library, "../ipod");
    assert!(files.contains(&format!("{ALBUM}/x")), "{files:?}");
    assert!(!files.contains(&format!("{ALBUM}/01. So What.flac")));
    assert_eq!(manifests(&library).len(), 1);
}

#[test]
fn an_error_in_one_item_doesnt_stop_the_others() {
    let library = archive();
    album(&library, "gone", 1, "A", "Gone");
    album(&library, "long", 2, "A", &"x".repeat(150));
    album(&library, "busy", 3, "A", "Busy");
    album(&library, "half", 4, "A", "Half");
    fs::remove_file(library.root.join("gone/x.flac")).unwrap();
    configure(&library, "{{ album }}", "{{ album }}{{ album }}");
    library.write("half/.jeeves/pending.toml", "");
    // As a `fix` that is still writing would.
    let lock = File::open(library.root.join("busy/.jeeves")).unwrap();
    lock.lock().unwrap();
    let before = snapshot(&library.root);
    let (ok, out, err) = run(&library, &SYNC);
    assert!(!ok);
    assert!(out.ends_with("synced 2 items\n"), "{out}");
    assert!(err.contains("missing: x.flac (1-01)"), "{err}");
    assert!(err.contains("error: long: can't be named here"), "{err}");
    let busy = "busy: another run of jeeves is working on it";
    assert!(err.contains(busy), "{err}");
    assert!(
        err.contains("half: an earlier run was interrupted"),
        "{err}"
    );
    assert_eq!(snapshot(&library.root), before);
    drop(lock);

    // The rest is done once that is possible. An override for names helps.
    fs::remove_dir_all(library.root.join("gone")).unwrap();
    fs::remove_file(library.root.join("half/.jeeves/pending.toml")).unwrap();
    library.write(
        "long/.jeeves/overrides.toml",
        "[names]\nalbum = \"Short\"\n",
    );
    let out = library.jeeves(&SYNC).unwrap();
    assert!(out.starts_with("A/BusyBusy: copy 1 file\n"), "{out}");
    assert!(out.ends_with("synced 3 items\n"), "{out}");
    assert_synced(&library);
}

#[test]
fn a_source_that_changes_after_the_review_isnt_copied() {
    let library = archive();
    let server = Server::new();
    let meanwhile = "printf '[item]\\ngenre = \"X\"\\n' > incoming/x/.jeeves/overrides.toml";
    let args = ["-C", "../ipod", "sync"];
    let out = server.type_after(&library, &args, "y\n", meanwhile);
    assert!(
        out.contains("incoming/x: changed since it was read"),
        "{out}"
    );
    assert!(out.contains("synced 1 item"), "{out}");
    assert_eq!(paths(&library, "../ipod").len(), 2);
}

#[test]
fn asks_before_copying() {
    let library = archive();
    let args = ["-C", "../ipod", "sync"];
    let before = everything(&library);
    let err = refused(&library, &args);
    assert!(err.contains("without a terminal"), "{err}");
    let out = library
        .jeeves(&["-C", "../ipod", "sync", "--dry-run"])
        .unwrap();
    assert!(out.ends_with(&format!("{AS_THEY_ARE}\n")), "{out}");
    let server = Server::new();
    for answers in ["\n", "n\n", "what\nN\n"] {
        let out = server.type_into(&library, &args, answers);
        assert!(out.contains("Copy these files? [y/N] "), "{out}");
        assert!(out.contains("nothing was changed"), "{out}");
    }
    assert_eq!(everything(&library), before);
    server.type_into(&library, &args, "Y\n");
    assert_synced(&library);
}

#[test]
fn from_is_for_one_run() {
    let library = archive();
    let settings = library.read("../ipod/.jeeves/library.toml");
    let gone = library.root.join("../gone");
    fs::rename(&library.root, &gone).unwrap();
    fs::create_dir(&library.root).unwrap();
    let from = |dir| ["-C", "../ipod", "sync", "--yes", "--from", dir];

    let fails = |args: &[&str], problem: &str| {
        let err = refused(&library, args);
        assert!(err.contains(problem), "{problem}: {err}");
    };
    fails(&SYNC, "not the root of a library");
    fails(&from("../nowhere"), "isn't there");
    fails(&from("../gone/incoming"), "not the root of a library");
    fails(&from("."), "overlaps the library it syncs from");
    library.write("../.jeeves/library.toml", MUSIC);
    fails(&from(".."), "overlaps the library it syncs from");
    fs::remove_dir_all(library.root.join("../.jeeves")).unwrap();
    library.write("../empty/.jeeves/library.toml", MUSIC);
    fails(&from("../empty"), "has no items");
    library.write(
        "../books/.jeeves/library.toml",
        "version = 1\nkind = \"books\"\n\
         names = { path = [\"{{ title }}\"], file = \"{{ title }}\" }\n",
    );
    fails(&from("../books"), "is a library of books, not music");
    fs::create_dir(library.root.join("../dap")).unwrap();
    library
        .jeeves(&["-C", "../dap", "init", "--from", "../empty"])
        .unwrap();
    fails(&from("../dap"), "syncing from one isn't built yet");

    library.jeeves(&from("../gone")).unwrap();
    assert_eq!(library.read("../ipod/.jeeves/library.toml"), settings);
    let out = library.jeeves(&from("../gone")).unwrap();
    assert_eq!(out, "no changes\n");
    fails(&SYNC, "not the root of a library");
}

#[test]
fn other_libraries_are_left_out() {
    let library = archive();
    album(&library, "inner/a", 1, "A", "A");
    library.write("inner/.jeeves/library.toml", MUSIC);
    let (ok, out, err) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert!(out.ends_with("synced 2 items\n"), "{out}");
    assert_eq!(
        err,
        "warning: not synced, since it is another library: inner\n"
    );
}

#[test]
fn updates_arent_built_yet() {
    let library = archive();
    library.jeeves(&SYNC).unwrap();
    let copy = "../ipod/Björk/Début/01. Song 7.flac";
    let overrides = "incoming/x/.jeeves/overrides.toml";
    // A new item isn't copied either.
    album(&library, "fresh", 1, "New", "New");
    let fails = |why: &str| {
        let err = refused(&library, &SYNC);
        assert_eq!(
            err,
            format!(
                "error: nothing was synced, since updating what was synced \
                 before isn't built yet, and 1 item would change\n  {why}\n"
            )
        );
    };
    let changed = "incoming/x: changed in the source or settings";
    for text in ["[item]\ngenre = \"X\"\n", "[names]\nalbum = \"X\"\n"] {
        library.write(overrides, text);
        fails(changed);
    }
    fs::remove_file(library.root.join(overrides)).unwrap();
    library.write("incoming/x/cover.jpg", jpeg(100, 100, 1));
    fails(changed);
    fs::remove_file(library.root.join("incoming/x/cover.jpg")).unwrap();

    let path = library.root.join(copy);
    let good = fs::read(&path).unwrap();
    common::metaflac(&path, &["--set-tag=GENRE=mine"]);
    fails("incoming/x: a copy was edited");
    fs::remove_file(&path).unwrap();
    fails("incoming/x: a copy is missing");
    // The same content with another time is fine.
    fs::write(&path, good).unwrap();

    let moved = library.root.join("elsewhere");
    fs::rename(library.root.join("incoming/x"), &moved).unwrap();
    let err = refused(&library, &SYNC);
    let why = "\n  elsewhere: moved in the library it is from\n";
    assert!(err.ends_with(why), "{err}");
    fs::rename(&moved, library.root.join("incoming/x")).unwrap();
    library.jeeves(&SYNC).unwrap();
    assert_synced(&library);
}

#[test]
fn removed_items_are_kept() {
    let library = archive();
    library.jeeves(&SYNC).unwrap();
    fs::remove_dir_all(library.root.join("incoming")).unwrap();
    let before = everything(&library);
    let (ok, out, err) = run(&library, &SYNC);
    assert_eq!((ok, &out[..]), (true, "no changes\n"));
    assert_eq!(
        err,
        "warning: kept, but gone from the library it is from: Björk/Début\n"
    );
    assert_eq!(everything(&library), before);

    // It also keeps its place.
    album(&library, "again", 8, "BJÖRK", "Début");
    let err = refused(&library, &SYNC);
    let want = "again: would be at BJÖRK/Début, which is still taken by \
                incoming/x";
    assert!(err.contains(want), "{err}");
}

#[test]
fn the_source_can_be_read_only_and_hold_the_cache() {
    let library = archive();
    let sync = |cache: &str| {
        let mut command = library.command(&SYNC);
        command.env("XDG_CACHE_HOME", library.root.join(cache));
        command.output().unwrap()
    };
    let before = snapshot(&library.root);
    let out = sync("cache/below");
    assert!(out.status.success(), "{out:?}");
    assert_eq!(snapshot(&library.root), before);
    assert!(!library.exists("cache"));

    let ipod = library.root.join("../ipod");
    for dir in ["Miles Davis", "Björk", ".jeeves/manifest"] {
        fs::remove_dir_all(ipod.join(dir)).unwrap();
    }
    let read_only = |on: bool| {
        let (dir, file) = if on { (0o555, 0o444) } else { (0o755, 0o644) };
        for path in before.keys() {
            fs::set_permissions(path, Permissions::from_mode(file)).unwrap();
            let above = path.ancestors().skip(1);
            for path in above.take_while(|p| p.starts_with(&library.root)) {
                fs::set_permissions(path, Permissions::from_mode(dir)).unwrap();
            }
        }
    };
    read_only(true);
    let out = sync("../cache");
    read_only(false);
    assert!(out.status.success(), "{out:?}");
    assert_synced(&library);
    let copy = ipod.join(ALBUM).join("01. So What.flac");
    let mode = fs::metadata(copy).unwrap().permissions().mode();
    assert_eq!(mode & 0o200, 0o200, "a copy can't be changed later");
    // The tags that were right stayed so.
    let got = library.tags(&format!("../ipod/{ALBUM}/01. So What.flac"));
    assert_eq!(got.len(), tags("1", "So What").len());
}
