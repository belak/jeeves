//! `sync` when the synced library has the items already.

mod common;

use std::collections::BTreeMap;
use std::fs::{self, Permissions};
use std::os::unix::fs::{PermissionsExt, symlink};
use std::os::unix::process::ExitStatusExt;
use std::path::Path;
use std::process::Command;
use std::time::{Duration, UNIX_EPOCH};

use common::musicbrainz::Server;
use common::{Library, MUSIC, everything, jpeg, snapshot, taglib};

const SYNC: [&str; 4] = ["-C", "../ipod", "sync", "--yes"];
const LOCK: &str = "x/.jeeves/lock.toml";
const OVERRIDES: &str = "x/.jeeves/overrides.toml";

/// Adds a track to an album. The last one is an MP3, which is always copied.
fn track(library: &Library, folder: &str, n: i16) -> String {
    let (name, hash) = match n {
        4 => {
            let name = format!("{folder}/4.mp3");
            library.mp3(&name, n, &[]);
            let audio = library.root.join(&name);
            ("4.mp3".into(), mp3_hash(&audio))
        }
        _ => {
            let name = format!("{n}.flac");
            let md5 = library.flac(&format!("{folder}/{name}"), n, &[]);
            (name, format!("flac-md5:{md5}"))
        }
    };
    format!(
        "[file.\"1-0{n}\"]\nname = \"{name}\"\nhash = \"{hash}\"\n\
         title = \"T{n}\"\ndisc = 1\nnumber = {n}\n"
    )
}

/// The hash that jeeves gives an MP3, from the error about a wrong one.
fn mp3_hash(path: &Path) -> String {
    let library = Library::new(MUSIC);
    library.write("a/1.mp3", fs::read(path).unwrap());
    library.write(
        "a/.jeeves/lock.toml",
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"A\"\n\
         albumartist = \"A\"\n[file.\"1-01\"]\nname = \"1.mp3\"\n\
         hash = \"mpeg-md5:00\"\ntitle = \"T\"\nnumber = 1\n",
    );
    library.correct_hash("a");
    let lock = library.read("a/.jeeves/lock.toml");
    let line = lock.lines().find(|l| l.starts_with("hash = ")).unwrap();
    line.split('"').nth(1).unwrap().to_owned()
}

fn album(library: &Library, folder: &str, name: &str, tracks: &[i16]) {
    let mut lock = format!(
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"{name}\"\n\
         albumartist = \"A\"\n"
    );
    for n in tracks {
        lock += &track(library, folder, *n);
    }
    library.write(&format!("{folder}/.jeeves/lock.toml"), lock);
}

fn configure(library: &Library, dir: &str, convert: &str, sync: &str) {
    let names = MUSIC.split_once("\n[names]").unwrap().1;
    let names = names.replace(
        "{% if discs > 1 %}{{ disc }}.{% endif %}\
         {{ '%02d' | format(number) }}. {{ title }}",
        "{{ title }}",
    );
    assert!(names.contains("file = \"{{ title }}\""));
    library.write(
        &format!("../{dir}/.jeeves/library.toml"),
        format!(
            "version = 1\nkind = \"music\"\nsync_from = \"{}\"\n{convert}\n\
             [sync]\n{sync}\n[names]{names}",
            library.root.display()
        ),
    );
}

const MP3: &str = "convert = \"mp3-v9\"";
const COVER_FILE: &str = "cover_file = true";

/// An album of three FLACs and an MP3 that is synced, and another one.
fn synced(convert: &str) -> Library {
    synced_with(convert, &[1, 2, 3, 4])
}

fn synced_with(convert: &str, tracks: &[i16]) -> Library {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", tracks);
    album(&library, "y", "Y", &[5]);
    library.write("x/cover.jpg", jpeg(90, 90, 1));
    configure(&library, "ipod", convert, COVER_FILE);
    library.jeeves(&SYNC).unwrap();
    library
}

fn replace(library: &Library, path: &str, from: &str, to: &str) {
    let text = library.read(path);
    assert!(text.contains(from), "{from}: {text}");
    library.write(path, text.replacen(from, to, 1));
}

/// Removes a track from the album.
fn remove(library: &Library, n: i16) {
    let lock = library.read(LOCK);
    let start = lock.find(&format!("[file.\"1-0{n}\"]")).unwrap();
    let end = lock[start + 1..].find("[file.");
    let end = end.map_or(lock.len(), |end| start + 1 + end);
    library.write(LOCK, lock[..start].to_owned() + &lock[end..]);
    fs::remove_file(library.root.join(format!("x/{n}.flac"))).unwrap();
}

/// Replaces the audio of a track in the source.
fn other_audio(library: &Library, n: i16) {
    let lock = library.read(LOCK);
    let path = format!("x/{n}.flac");
    let start = lock.find(&format!("name = \"{n}.flac\"")).unwrap();
    let old = lock[start..].split('"').nth(3).unwrap().to_owned();
    let new = library.flac(&path, n + 100, &[]);
    library.write(LOCK, lock.replace(&old, &format!("flac-md5:{new}")));
}

/// The files in a synced library, by relative path.
fn media(library: &Library, dir: &str) -> BTreeMap<String, Vec<u8>> {
    let root = library.root.join("..").join(dir).canonicalize().unwrap();
    let files = snapshot(&root).into_iter().map(|(path, data)| {
        let path = path.strip_prefix(&root).unwrap().to_str().unwrap();
        (path.to_owned(), data)
    });
    files.filter(|(p, _)| !p.starts_with(".jeeves")).collect()
}

/// What the manifests say, apart from what differs for each copy.
fn manifests(library: &Library, dir: &str) -> Vec<String> {
    let dir = library.root.join("..").join(dir).join(".jeeves/manifest");
    let texts = snapshot(&dir).into_values().map(|text| {
        let text = String::from_utf8(text).unwrap();
        let lines = text.lines().filter(|line| {
            let own = ["size = ", "modified = ", "encoder = "];
            !own.iter().any(|start| line.starts_with(start))
        });
        lines.collect::<Vec<_>>().join("\n")
    });
    texts.collect()
}

/// What players see in a synced library.
fn content(library: &Library, dir: &str) -> Vec<(String, Vec<String>)> {
    let describe = |(path, data): (String, Vec<u8>)| {
        let full = format!("../{dir}/{path}");
        let seen = match path.rsplit_once('.').unwrap().1 {
            "mp3" | "flac" => {
                let mut seen = library.tags(&full);
                seen.extend(library.covers(&full));
                seen
            }
            _ => vec![common::md5(&data)],
        };
        (path, seen)
    };
    media(library, dir).into_iter().map(describe).collect()
}

/// Puts a `lame` first on the PATH that logs when it encodes.
fn counting(library: &Library) -> String {
    let path = std::env::var("PATH").unwrap();
    let real = std::env::split_paths(&path).map(|dir| dir.join("lame"));
    let real = real.into_iter().find(|path| path.exists()).unwrap();
    // Not the same one as before, since an encoder can outlive the run that
    // was killed.
    let used = |n: &u32| library.exists(&format!("../logs/{n}"));
    let n = (0..).find(|n| !used(n)).unwrap();
    library.write(&format!("../logs/{n}"), "");
    let log = library.root.join(format!("../logs/{n}"));
    library.write(
        "../bin/lame",
        format!(
            "#!/bin/sh\n[ \"$1\" = --version ] || echo x >> '{}'\n\
             exec '{}' \"$@\"\n",
            log.display(),
            real.display()
        ),
    );
    let dir = library.root.join("../bin");
    fs::set_permissions(dir.join("lame"), Permissions::from_mode(0o755))
        .unwrap();
    format!("{}:{path}", dir.display())
}

/// How many files were encoded with the last `counting`.
fn encoded(library: &Library) -> usize {
    let exists = |n: &u32| library.exists(&format!("../logs/{n}"));
    let last = (0..).take_while(exists).last().unwrap();
    library.read(&format!("../logs/{last}")).lines().count()
}

/// Runs a sync. Returns whether it worked, its output, its errors, and how many
/// files it encoded.
fn run(library: &Library, args: &[&str]) -> (bool, String, String, usize) {
    let mut command = library.command(args);
    command.env("PATH", counting(library));
    let out = command.output().unwrap();
    assert!(matches!(out.status.code(), Some(0 | 1)), "{out:?}");
    (
        out.status.success(),
        String::from_utf8(out.stdout).unwrap(),
        String::from_utf8(out.stderr).unwrap(),
        encoded(library),
    )
}

/// Checks that syncing again does nothing, with the cache and without.
fn assert_synced(library: &Library) {
    let before = everything(library);
    for _ in 0..2 {
        let mut command = library.command(&SYNC);
        let out = command.env("PATH", "/nonexistent").output().unwrap();
        let text = String::from_utf8(out.stdout).unwrap();
        assert_eq!((&text[..], &out.stderr[..]), ("no changes\n", &b""[..]));
        assert_eq!(everything(library), before);
        fs::remove_dir_all(&library.cache).unwrap();
    }
    let own = library.root.join("../ipod/.jeeves");
    assert!(!own.join("staging").exists());
    let pending = own.join("pending");
    assert!(!pending.exists() || pending.read_dir().unwrap().count() == 0);
}

/// Syncs, and checks that the result is the same as that of a first sync, apart
/// from these files of the user. Returns the item's line in the review, and how
/// many files were encoded.
fn sync(library: &Library, foreign: &[&str]) -> (String, usize) {
    let source = snapshot(&library.root);
    let (ok, out, err, encoded) = run(library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(err, "");
    assert_same_as_new(library, foreign);
    assert_synced(library);
    assert_eq!(snapshot(&library.root), source, "the source changed");
    (out.lines().next().unwrap().to_owned(), encoded)
}

fn assert_same_as_new(library: &Library, foreign: &[&str]) {
    let new = library.root.join("../new");
    if new.exists() {
        fs::remove_dir_all(&new).unwrap();
    }
    let settings = library.read("../ipod/.jeeves/library.toml");
    library.write("../new/.jeeves/library.toml", settings);
    library.jeeves(&["-C", "../new", "sync", "--yes"]).unwrap();
    let mut got = content(library, "ipod");
    for path in foreign {
        let count = got.len();
        got.retain(|(p, _)| p != path);
        assert_eq!(got.len(), count - 1, "{path} is gone");
    }
    assert_eq!(got, content(library, "new"));
    assert_eq!(manifests(library, "ipod"), manifests(library, "new"));
}

type Case = (&'static str, fn(&Library), &'static str, usize);

/// Changes in the source and settings one after the other, with the line that
/// the review has for each, and how many files are encoded for it.
const CASES: &[Case] = &[
    (
        "a field",
        |l| l.write(OVERRIDES, "[item]\ngenre = \"G\"\n"),
        "change tags of 4 files",
        0,
    ),
    (
        "a field that is removed",
        |l| fs::remove_file(l.root.join(OVERRIDES)).unwrap(),
        "change tags of 4 files",
        0,
    ),
    (
        "a title",
        |l| replace(l, LOCK, "\"T1\"", "\"Other: é\""),
        "change tags of 1 file, rename 1 file",
        0,
    ),
    (
        "ascii",
        |l| {
            let path = "../ipod/.jeeves/library.toml";
            replace(l, path, "[names]", "[names]\nascii = true");
        },
        "rename 1 file",
        0,
    ),
    (
        "titles that swap",
        |l| {
            replace(l, LOCK, "\"T2\"", "\"T\"");
            replace(l, LOCK, "\"T4\"", "\"T2\"");
            replace(l, LOCK, "\"T3\"", "\"T4\"");
            replace(l, LOCK, "\"T\"", "\"T3\"");
        },
        "change tags of 3 files, rename 3 files",
        0,
    ),
    (
        "letter case",
        |l| replace(l, LOCK, "\"T3\"", "\"t3\""),
        "change tags of 1 file, rename 1 file",
        0,
    ),
    (
        "a name that isn't in the tags",
        |l| {
            let text = "[file.\"1-04\".names]\ntitle = \"T3\"\n\
                        [file.\"1-02\".names]\ntitle = \"T2\"\n";
            l.write(OVERRIDES, text);
        },
        "rename 2 files",
        0,
    ),
    (
        "a template",
        |l| {
            let path = "../ipod/.jeeves/library.toml";
            replace(l, path, "\"{{ title }}\"", "\"{{ number }} {{ title }}\"");
        },
        "rename 4 files",
        0,
    ),
    (
        "another cover",
        |l| l.write("x/cover.jpg", jpeg(95, 95, 2)),
        "change tags of 4 files, replace cover.jpg",
        0,
    ),
    (
        "no cover",
        |l| fs::remove_file(l.root.join("x/cover.jpg")).unwrap(),
        "remove 1 file, change tags of 4 files",
        0,
    ),
    (
        "a cover",
        |l| l.write("x/cover.jpg", jpeg(80, 80, 3)),
        "change tags of 4 files, add cover.jpg",
        0,
    ),
    (
        "cover_size",
        |l| {
            let path = "../ipod/.jeeves/library.toml";
            replace(l, path, COVER_FILE, "cover_size = 64");
        },
        "remove 1 file, change tags of 4 files",
        0,
    ),
    (
        "cover_file",
        |l| {
            let path = "../ipod/.jeeves/library.toml";
            replace(l, path, "cover_size = 64", COVER_FILE);
        },
        "change tags of 4 files, add cover.jpg",
        0,
    ),
    (
        "gain",
        |l| {
            let path = ".jeeves/library.toml";
            replace(
                l,
                path,
                "[names]",
                "[normalize]\ngain = \"track\"\n[names]",
            );
        },
        // Of the other album too.
        "change tags of 4 files",
        0,
    ),
    ("other audio", |l| other_audio(l, 1), "1 of 1", 1),
    (
        "a track that is gone",
        |l| remove(l, 1),
        "remove 1 file, change tags of 3 files",
        0,
    ),
    (
        "a new track",
        |l| {
            let lock = l.read(LOCK) + &track(l, "x", 7);
            l.write(LOCK, lock);
        },
        "1 of 1, change tags of 3 files",
        1,
    ),
    (
        "keys that swap",
        |l| {
            let lock = l.read(LOCK).replace("\"1-02\"", "\"1-0x\"");
            let lock = lock.replace("\"1-03\"", "\"1-02\"");
            l.write(LOCK, lock.replace("\"1-0x\"", "\"1-03\""));
        },
        "rename 2 files",
        0,
    ),
];

fn each_change(convert: &str) {
    let library = synced(convert);
    assert_same_as_new(&library, &[]);
    // Nobody asked for these.
    let foreign = ["A/X/notes.txt", "A/X/.DS_Store", "A/X/sub/T9.mp3"];
    for path in foreign {
        library.write(&format!("../ipod/{path}"), "mine");
    }
    for (what, change, steps, encodes) in CASES {
        change(&library);
        let (line, encoded) = sync(&library, &foreign);
        let build = match convert {
            "" => "copy 1 file",
            _ => "convert 1 file to mp3-v9",
        };
        let steps = steps.replace("1 of 1", build);
        assert_eq!(line, format!("A/X: {steps}"), "{what}");
        let encodes = if convert.is_empty() { 0 } else { *encodes };
        assert_eq!(encoded, encodes, "{what}");
    }
}

#[test]
fn each_change_to_converted_files() {
    each_change(MP3);
}

#[test]
fn each_change_to_copies() {
    each_change("");
}

#[test]
fn another_format() {
    let library = synced("");
    let config = "../ipod/.jeeves/library.toml";
    for (from, to, steps, encodes) in [
        (
            "\n\n[sync]",
            "\nconvert = \"mp3-v9\"\n[sync]",
            "convert 3 files to mp3-v9",
            4,
        ),
        ("mp3-v9", "mp3-v7", "convert 3 files to mp3-v7", 4),
        ("convert = \"mp3-v7\"\n", "", "copy 3 files", 0),
    ] {
        replace(&library, config, from, to);
        let (line, encoded) = sync(&library, &[]);
        assert_eq!(line, format!("A/X: {steps}"));
        assert_eq!(encoded, encodes);
    }
    let files: Vec<_> = media(&library, "ipod").into_keys().collect();
    let x = ["T1.flac", "T2.flac", "T3.flac", "T4.mp3", "cover.jpg"];
    let want = x.map(|name| format!("A/X/{name}"));
    assert_eq!(files[..5], want);
}

/// Changes a file's title, and nothing else.
fn retitle(path: &Path, title: &str) {
    let tags = taglib("get", path, vec![]);
    let tags = tags.lines().map(|tag| match tag.starts_with("TITLE=") {
        true => format!("TITLE={title}"),
        false => tag.to_owned(),
    });
    taglib("set", path, tags.collect());
}

/// What is changed in the copies is put back, and the review says so.
fn edits(convert: &str) {
    let library = synced(convert);
    let ext = if convert.is_empty() { "flac" } else { "mp3" };
    let build = |n: usize| {
        let files = count(n);
        match convert {
            "" => format!("copy {files}"),
            _ => format!("convert {files} to mp3-v9"),
        }
    };
    let made = usize::from(!convert.is_empty());
    let dir = library.root.join("../ipod/A/X");
    let path = |name: &str| dir.join(name);
    let one = format!("T1.{ext}");
    let two = format!("T2.{ext}");
    let check = |edits: &str, steps: &str, encodes: usize| {
        let (line, encoded) = sync(&library, &[]);
        assert_eq!(
            line,
            format!("A/X: undo changes made here ({edits}): {steps}")
        );
        assert_eq!(encoded, encodes);
    };

    retitle(&path(&one), "mine");
    check("1 edited", "change tags of 1 file", 0);
    // Another recording, something that isn't audio, and one that is cut off.
    let other = match convert {
        "" => &two,
        _ => "T4.mp3",
    };
    fs::copy(path(other), path(&one)).unwrap();
    check("1 edited", &build(1), made);
    fs::write(path(&one), "mine").unwrap();
    check("1 edited", &build(1), made);
    let good = fs::read(path(&one)).unwrap();
    fs::write(path(&one), &good[..good.len() - 2000]).unwrap();
    check("1 edited", &build(1), made);
    fs::write(path(&one), "").unwrap();
    fs::remove_file(path(&two)).unwrap();
    fs::remove_file(path("T4.mp3")).unwrap();
    fs::write(path("cover.jpg"), "mine").unwrap();
    let steps = match convert {
        "" => "copy 3 files, replace cover.jpg".into(),
        _ => format!("{}, copy 1 file, replace cover.jpg", build(2)),
    };
    check("2 edited, 2 deleted", &steps, 2 * made);

    // Together with changes in the source, some of which are the same.
    library.write(OVERRIDES, "[file.\"1-01\"]\ntitle = \"T8\"\n");
    retitle(&path(&one), "T8");
    let (line, encoded) = sync(&library, &[]);
    // TagLib also adds an ID3v1 tag, which isn't in the source.
    let want = match convert {
        "" => "rename 1 file",
        _ => {
            "undo changes made here (1 edited): change tags of 1 file, rename \
             1 file"
        }
    };
    assert_eq!((line, encoded), (format!("A/X: {want}"), 0));
    library.write(OVERRIDES, "[item]\ngenre = \"G\"\n");
    retitle(&path(&two), "mine");
    check("1 edited", "change tags of 4 files, rename 1 file", 0);
    // A track that is gone from the source and edited or deleted here.
    retitle(&path(&two), "mine");
    remove(&library, 2);
    check("1 edited", "remove 1 file, change tags of 3 files", 0);
    fs::remove_file(path(&format!("T3.{ext}"))).unwrap();
    remove(&library, 3);
    let (line, _) = sync(&library, &[]);
    assert_eq!(line, "A/X: change tags of 2 files");

    // All of it.
    fs::remove_dir_all(library.root.join("../ipod/A")).unwrap();
    let (ok, out, err, _) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert!(
        out.contains("A/X: undo changes made here (3 deleted): "),
        "{out}"
    );
    assert!(out.contains("\n2 items: undo changes made here (4 deleted"));
    assert_same_as_new(&library, &[]);
    assert_synced(&library);
}

fn count(n: usize) -> String {
    format!("{n} file{}", if n == 1 { "" } else { "s" })
}

#[test]
fn edits_to_converted_files_are_undone() {
    edits(MP3);
}

#[test]
fn edits_to_copies_are_undone() {
    edits("");
}

/// Only what isn't about the copies is saved, without a review.
#[test]
fn a_manifest_can_change_alone() {
    let library = synced(MP3);
    library.write(
        OVERRIDES,
        "[file.\"1-01\".names]\ntitle = \"T1\"\n[names]\ngenre = \"x\"\n",
    );
    let dry = ["-C", "../ipod", "sync", "--dry-run"];
    let before = everything(&library);
    assert_eq!(library.jeeves(&dry).unwrap(), "no changes\n");
    assert_eq!(everything(&library), before);
    let files = media(&library, "ipod");
    let (line, _) = sync(&library, &[]);
    assert_eq!(line, "no changes");
    assert_eq!(media(&library, "ipod"), files);
}

#[test]
fn files_from_others_are_never_replaced() {
    for in_the_way in ["T8.mp3", "cover.jpg", "t1.MP3"] {
        let library = synced(MP3);
        let config = "../ipod/.jeeves/library.toml";
        replace(&library, config, COVER_FILE, "");
        library.jeeves(&SYNC).unwrap();
        // One that differs in letter case is only in the way if the
        // filesystem says so.
        let path = format!("../ipod/A/X/{in_the_way}");
        if library.exists(&path) {
            continue;
        }
        library.write(&path, "mine");
        let before = media(&library, "ipod");
        replace(&library, LOCK, "\"T1\"", "\"T8\"");
        replace(&library, config, "[sync]", "[sync]\ncover_file = true");
        library.write("y/.jeeves/overrides.toml", "[item]\ngenre = \"G\"\n");
        if in_the_way == "t1.MP3" {
            library.jeeves(&SYNC).unwrap();
            assert_eq!(library.read(&path), "mine");
            continue;
        }
        let (ok, out, err, _) = run(&library, &SYNC);
        assert!(!ok);
        assert!(out.ends_with("synced 1 item\n"), "{out}");
        assert_eq!(
            err,
            format!(
                "error: A/X/{in_the_way}: is in the way, since it isn't from \
                 Jeeves, so move or delete it\n"
            )
        );
        let mut now = media(&library, "ipod");
        assert_ne!(now, before);
        now.retain(|path, _| path.starts_with("A/X"));
        assert!(now.iter().all(|(path, data)| before[path] == *data));
        assert_eq!(now.len(), before.len() - 1);
        fs::remove_file(library.root.join(&path)).unwrap();
        sync(&library, &[]);
    }

    // Neither is a link in the place of a copy, or of the folder.
    let library = synced("");
    let ipod = library.root.join("../ipod");
    let elsewhere = library.root.join("../elsewhere");
    fs::rename(ipod.join("A/X"), &elsewhere).unwrap();
    symlink(&elsewhere, ipod.join("A/X")).unwrap();
    library.write(OVERRIDES, "[item]\ngenre = \"G\"\n");
    let before = everything(&library);
    let (ok, _, err, _) = run(&library, &SYNC);
    assert!(!ok);
    assert!(
        err.contains("needs a folder where something else is"),
        "{err}"
    );
    fs::remove_dir_all(library.root.join("../logs")).unwrap();
    fs::remove_dir_all(library.root.join("../bin")).unwrap();
    assert_eq!(everything(&library), before);
    fs::remove_file(ipod.join("A/X")).unwrap();
    fs::rename(&elsewhere, ipod.join("A/X")).unwrap();
    let copy = ipod.join("A/X/T1.flac");
    fs::rename(&copy, &elsewhere).unwrap();
    symlink(&elsewhere, &copy).unwrap();
    let (ok, _, err, _) = run(&library, &SYNC);
    assert!(!ok);
    assert!(err.contains("T1.flac: not a regular file"), "{err}");
    fs::remove_file(&copy).unwrap();
    sync(&library, &[]);
}

/// Changes the source or the copies while the review is shown, and checks that
/// only the other item is updated.
#[test]
fn changes_after_the_review() {
    for (meanwhile, problem) in [
        ("touch x/1.flac", ""),
        (
            "printf '[item]\\ngenre = \"H\"\\n' > x/.jeeves/overrides.toml",
            "error: x: changed since it was read",
        ),
        ("echo >> ../ipod/A/X/T1.mp3", "A/X/T1.mp3: changed since"),
        ("rm ../ipod/A/X/T4.mp3", "A/X/T4.mp3: changed since"),
        (
            "echo > ../ipod/A/X/cover.jpg",
            "A/X/cover.jpg: changed since",
        ),
        ("echo > ../ipod/A/X/T8.mp3", "A/X/T8.mp3: is in the way"),
    ] {
        let library = synced(MP3);
        library.write(OVERRIDES, "[item]\ngenre = \"G\"\n");
        library.write("y/.jeeves/overrides.toml", "[item]\ngenre = \"G\"\n");
        replace(&library, LOCK, "\"T1\"", "\"T8\"");
        let server = Server::new();
        let before = manifests(&library, "ipod");
        let args = ["-C", "../ipod", "sync"];
        let out = server.type_after(&library, &args, "y\n", meanwhile);
        assert!(out.contains("Sync these files? [y/N] "), "{out}");
        assert!(out.contains(problem), "{meanwhile}: {out}");
        let after = manifests(&library, "ipod");
        assert_ne!(after[1], before[1]);
        if problem.is_empty() {
            assert!(out.contains("synced 2 items"), "{out}");
        } else {
            assert!(out.contains("synced 1 item"), "{out}");
            assert_eq!(after[0], before[0], "{meanwhile}");
            assert!(library.exists("../ipod/A/X/T1.mp3"));
        }
        let foreign = library.root.join("../ipod/A/X/T8.mp3");
        if meanwhile.ends_with("T8.mp3") {
            assert_eq!(fs::read(&foreign).unwrap(), b"\n");
            fs::remove_file(foreign).unwrap();
        }
        sync(&library, &[]);
    }
}

/// Titles that swap, other audio, and a track more and one less.
fn change_everything(library: &Library) {
    replace(library, LOCK, "\"T4\"", "\"T\"");
    replace(library, LOCK, "\"T2\"", "\"T4\"");
    replace(library, LOCK, "\"T\"", "\"T2\"");
    other_audio(library, 1);
    remove(library, 3);
    let lock = library.read(LOCK) + &track(library, "x", 7);
    // It gets the name of the one that is gone.
    library.write(LOCK, lock.replace("\"T7\"", "\"T3\""));
}

fn copy_all(from: &Path, to: &Path) {
    // An encoder can outlive the run that was killed, and add its file.
    for _ in 0..20 {
        if !to.exists() || fs::remove_dir_all(to).is_ok() {
            break;
        }
        std::thread::sleep(Duration::from_millis(50));
    }
    assert!(!to.exists(), "{}", to.display());
    let out = Command::new("cp")
        .arg("-Rp")
        .args([from, to])
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
}

fn kill(library: &Library, at: u32) -> bool {
    let mut command = library.command(&SYNC);
    command.env("JEEVES_CRASH_AT", at.to_string());
    command.env("PATH", counting(library));
    let out = command.output().unwrap();
    if !out.status.success() {
        assert_eq!(out.status.signal(), Some(9), "{at}: {out:?}");
    }
    !out.status.success()
}

fn kills(convert: &str) {
    let library = synced_with(convert, &[1, 2, 3, 4, 8, 9]);
    fs::remove_dir_all(library.root.join("y")).unwrap();
    fs::remove_dir_all(library.root.join("../ipod/A/Y")).unwrap();
    fs::remove_file(library.root.join("../ipod/.jeeves/manifest/2.toml"))
        .unwrap();
    library.write("../ipod/A/X/notes.txt", "mine");
    library.write("../ipod/A/X/cover.jpg", "edited");
    let (ipod, old) =
        (library.root.join("../ipod"), library.root.join("../old"));
    copy_all(&ipod, &old);
    let before = media(&library, "ipod");
    change_everything(&library);
    // Two that only swap names.
    library.write(
        OVERRIDES,
        "[file.\"1-08\".names]\ntitle = \"T9\"\n\
         [file.\"1-09\".names]\ntitle = \"T8\"\n",
    );
    let (line, encodes) = sync(&library, &["A/X/notes.txt"]);
    let (build, made) = match convert {
        "" => ("copy 2 files", 0),
        _ => ("convert 2 files to mp3-v9", 2),
    };
    assert_eq!(
        line,
        format!(
            "A/X: undo changes made here (1 edited): remove 1 file, {build}, \
             change tags of 2 files, rename 4 files, replace cover.jpg"
        )
    );
    assert_eq!(encodes, made);
    let want = media(&library, "ipod");
    let pending = ipod.join(".jeeves/pending/1/manifest.toml");

    let check = |at: u32| {
        let now = media(&library, "ipod");
        // Every file is an old one or a new one, and whole.
        for (path, data) in &now {
            let known = before.values().chain(want.values()).any(|d| d == data);
            assert!(known, "{at}: {path}");
        }
        assert_eq!(now["A/X/notes.txt"], b"mine");
        // Until the item starts to change, it is the old one.
        if !pending.exists() {
            assert!(now == before || now == want, "{at}");
            let manifest = library.read("../ipod/.jeeves/manifest/1.toml");
            for line in manifest.lines() {
                if let Some(name) = line.strip_prefix("name = ") {
                    let name = name.trim_matches('"');
                    assert!(now.contains_key(&format!("A/X/{name}")), "{at}");
                }
            }
        }
        now
    };
    let (mut at, mut begun) = (0, 0);
    loop {
        at += 1;
        copy_all(&old, &ipod);
        if !kill(&library, at) {
            break;
        }
        begun += u32::from(pending.exists());
        // Dying again and again is no different. This also gets to each point
        // of finishing what was begun.
        for again in 0..at % 7 {
            check(at);
            kill(&library, 1 + again % 3);
        }
        let now = check(at);
        // An encoder can still be writing to staging.
        let everything = |library: &Library| {
            let mut files = everything(library);
            files.retain(|(path, _)| {
                let path = path.to_str().unwrap();
                !path.contains("/staging/") && !path.contains("/logs/")
            });
            files
        };
        let unchanged = everything(&library);
        let dry = ["-C", "../ipod", "sync", "--dry-run"];
        let out = library.command(&dry).output().unwrap();
        assert!(out.status.success(), "{at}: {out:?}");
        assert!(everything(&library) == unchanged, "{at}");
        let err = String::from_utf8(out.stderr).unwrap();
        let is_pending = pending.exists();
        assert_eq!(err.contains("was interrupted"), is_pending, "{at}: {err}");

        let (ok, out, err, encodes) = run(&library, &SYNC);
        assert!(ok, "{at}: {err}");
        if is_pending {
            assert_eq!(
                out, "finished interrupted changes: A/X\nno changes\n",
                "{at}"
            );
        }
        // What was finished isn't encoded again.
        let left = if is_pending || now == want { 0 } else { made };
        assert_eq!(encodes, left, "{at}");
        assert!(media(&library, "ipod") == want, "{at}");
        assert_synced(&library);
    }
    assert!(at > 20, "{at}");
    assert!(begun > 10, "{begun}");
}

#[test]
fn a_kill_at_any_point_with_converted_files() {
    kills(MP3);
}

#[test]
fn a_kill_at_any_point_with_copies() {
    kills("");
}

/// Something new that is in the way after a crash only stops that item.
#[test]
fn finishing_can_wait() {
    let library = synced(MP3);
    let (ipod, old) =
        (library.root.join("../ipod"), library.root.join("../old"));
    copy_all(&ipod, &old);
    replace(&library, LOCK, "\"T1\"", "\"T8\"");
    let (want, new) = ("../ipod/A/X/T8.mp3", "../ipod/A/X/T1.mp3");
    let mut stopped = 0;
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(&library, at) {
            break;
        }
        let pending = ipod.join(".jeeves/pending/1/manifest.toml");
        if !pending.exists() || library.exists(want) {
            continue;
        }
        stopped += 1;
        library.write(want, "mine");
        let genre = format!("[item]\ngenre = \"G{at}\"\n");
        library.write("y/.jeeves/overrides.toml", genre);
        for synced in ["synced 1 item\n", "no changes\n"] {
            let (ok, out, err, _) = run(&library, &SYNC);
            assert!(!ok);
            assert!(out.ends_with(synced), "{out}");
            assert_eq!(
                err,
                "error: A/X/T8.mp3: is in the way, since it isn't from \
                 Jeeves, so move or delete it\n"
            );
        }
        assert_eq!(library.read(want), "mine");
        fs::remove_file(library.root.join(want)).unwrap();
        let (line, encoded) = sync(&library, &[]);
        assert_eq!(line, "finished interrupted changes: A/X");
        assert_eq!(encoded, 0);
        assert!(!library.exists(new));
        fs::remove_dir_all(library.root.join("y/.jeeves/x")).ok();
        fs::remove_file(library.root.join("y/.jeeves/overrides.toml")).unwrap();
    }
    assert!(stopped > 1, "{stopped}");
}

#[test]
fn an_error_leaves_the_copy_alone() {
    let library = synced(MP3);
    // An encoder that fails for one of two files, and a source with a problem.
    other_audio(&library, 1);
    other_audio(&library, 2);
    library.write("y/.jeeves/overrides.toml", "[item]\ngenre = \"G\"\n");
    let before = media(&library, "ipod");
    let path = counting(&library);
    let script = library.read("../bin/lame");
    let script =
        script.replace("exec", "[ \"$1\" = --version ] || exit 1\nexec");
    library.write("../bin/lame", script);
    let mut command = library.command(&SYNC);
    let out = command.env("PATH", path).output().unwrap();
    assert_eq!(out.status.code(), Some(1));
    assert!(out.stdout.ends_with(b"synced 1 item\n"), "{out:?}");
    let now = media(&library, "ipod");
    let changed = now.iter().filter(|(path, data)| before[*path] != **data);
    let changed: Vec<_> = changed.map(|(path, _)| &path[..]).collect();
    assert_eq!(changed, ["A/Y/T5.mp3"]);

    fs::rename(library.root.join("x/3.flac"), library.root.join("x/3"))
        .unwrap();
    let (ok, out, err, encoded) = run(&library, &SYNC);
    assert_eq!((ok, &out[..], encoded), (false, "no changes\n", 0));
    assert!(err.contains("missing: 3.flac"), "{err}");
    assert_eq!(media(&library, "ipod"), now);
    fs::rename(library.root.join("x/3"), library.root.join("x/3.flac"))
        .unwrap();
    let (line, encoded) = sync(&library, &[]);
    assert_eq!(line, "A/X: convert 2 files to mp3-v9");
    assert_eq!(encoded, 2);
}

/// Replaces every number by N.
fn masked(text: &str) -> String {
    let mut out = String::new();
    for c in text.chars() {
        match c.is_ascii_digit() {
            true if out.ends_with('N') => {}
            true => out.push('N'),
            false => out.push(c),
        }
    }
    out
}

#[test]
fn the_review() {
    let library = synced(MP3);
    change_everything(&library);
    library.write("x/cover.jpg", jpeg(70, 70, 9));
    library.write("y/.jeeves/overrides.toml", "[item]\ngenre = \"G\"\n");
    let copy = library.root.join("../ipod/A/Y/T5.mp3");
    retitle(&copy, "mine");
    fs::remove_file(library.root.join("../ipod/A/X/T4.mp3")).unwrap();
    album(&library, "z", "Z", &[6]);
    let review = |all: bool| {
        let mut args = vec!["-C", "../ipod", "sync", "--dry-run"];
        args.extend(all.then_some("--all"));
        let out = library.jeeves(&args).unwrap();
        masked(&out)
    };
    let first = "A/X: undo changes made here (N deleted): remove N file, \
                 convert N files to mpN-vN, copy N file, change tags of N \
                 file, rename N file, replace cover.jpg\n  remove: TN.mpN\n  \
                 deleted here: TN.mpN\n";
    let edited = "A/Y: undo changes made here (N edited): change tags of N \
                  file\n  edited here: TN.mpN\n";
    let new = "A/Z: convert N file to mpN-vN\n";
    let rest = "\nN items: undo changes made here (N edited, N deleted): \
                remove N file, convert N files to mpN-vN, copy N file, change \
                tags of N files, rename N file, replace N other file, N.N kB \
                before converting\n[sync] in library.toml: cover_file = true\n";
    let hint = "--all shows the changes to each item field by field\n";
    assert_eq!(review(false), format!("{first}{edited}{new}{rest}{hint}"));
    let all = review(true);
    for text in [
        first,
        "  N-N title:\n    - TN\n    + TN\n",
        "  N-N filename:\n    - TN.mpN\n    + TN.mpN\n",
        &format!("{edited}  genre:\n    + G\n{new}"),
    ] {
        assert!(all.contains(text), "{text}: {all}");
    }
    assert!(all.ends_with(rest), "{all}");
    assert_eq!(all.matches("remove: ").count(), 1);
}

/// What loses something isn't lost among the other items.
#[test]
fn losses_come_first() {
    let library = synced(MP3);
    // Only an edit, in the item that would be last.
    retitle(&library.root.join("../ipod/A/Y/T5.mp3"), "mine");
    let dry = ["-C", "../ipod", "sync", "--dry-run"];
    let edit = "A/Y: undo changes made here (1 edited): change tags of 1 \
                file\n  edited here: T5.mp3\n";
    let out = library.jeeves(&dry).unwrap();
    assert!(out.starts_with(edit), "{out}");
    assert!(!out.contains("--all"), "{out}");

    library.write(OVERRIDES, "[item]\ngenre = \"G\"\n");
    let out = library.jeeves(&dry).unwrap();
    let other = "A/X: change tags of 4 files\n";
    assert!(out.starts_with(&format!("{edit}{other}\n")), "{out}");
    assert_eq!(out.matches("--all shows").count(), 1, "{out}");

    // Only new items, which `--all` says no more about.
    fs::remove_dir_all(library.root.join("../ipod/.jeeves/manifest")).unwrap();
    fs::remove_dir_all(library.root.join("../ipod/A")).unwrap();
    let out = library.jeeves(&dry).unwrap();
    assert!(!out.contains("--all"), "{out}");
}

/// Kills a run at each point after which the album in `ipod` is half changed,
/// and calls `then` with that.
fn each_interruption(library: &Library, mut then: impl FnMut(u32)) {
    let (ipod, old) =
        (library.root.join("../ipod"), library.root.join("../before"));
    copy_all(&ipod, &old);
    let mut count = 0;
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(library, at) {
            break;
        }
        if ipod.join(".jeeves/pending/1/manifest.toml").exists() {
            count += 1;
            then(at);
        }
    }
    assert!(count > 3, "{count}");
}

const NAMES: [&str; 6] = [
    "T1.mp3",
    "T2.mp3",
    "T3.mp3",
    "T4.mp3",
    "T8.mp3",
    "cover.jpg",
];

/// Whatever the user does after a crash, a file of theirs is never replaced or
/// deleted without a review.
#[test]
fn edits_after_a_crash_are_kept() {
    let library = synced(MP3);
    change_everything(&library);
    library.write("x/cover.jpg", jpeg(70, 70, 9));
    replace(&library, LOCK, "\"T1\"", "\"T8\"");
    let album = library.root.join("../ipod/A/X");
    let mine = library.root.join("../mine");
    let server = Server::new();
    let (mut refused, mut finished) = (0, 0);
    each_interruption(&library, |at| {
        // Files of any size, and ones that only have another time.
        for name in NAMES {
            let path = album.join(name);
            let old = fs::read(&path).unwrap_or_default();
            let size = if at % 2 == 0 { old.len() } else { 0 };
            fs::write(&path, vec![b'x'; size.max(7)]).unwrap();
        }
        let before = media(&library, "ipod");
        let own = library.root.join("../ipod/.jeeves");
        let pending = snapshot(&own);
        let args = ["-C", "../ipod", "sync"];
        let out = server.type_into(&library, &args, "n\n");
        assert_eq!(media(&library, "ipod"), before, "{at}: {out}");
        if out.contains("changed since an update of it was interrupted") {
            refused += 1;
            assert_eq!(snapshot(&own), pending, "{at}");
            assert!(out.contains("error: A/X: "), "{out}");
        }

        // What the error says to do works.
        copy_all(&album, &mine);
        for name in NAMES {
            fs::remove_file(album.join(name)).unwrap();
        }
        let (line, encoded) = sync(&library, &[]);
        if line == "finished interrupted changes: A/X" {
            finished += 1;
        }
        // Those that were moved away after they were in place are made again.
        assert!(encoded <= 4, "{at}: {encoded}");
        let kept = snapshot(&mine);
        assert!(kept.values().all(|d| d.iter().all(|b| *b == b'x')));
    });
    assert!(refused > 3 && finished > 3, "{refused} {finished}");
}

/// The error names the files that changed, and only those.
#[test]
fn a_changed_file_is_named() {
    let library = synced(MP3);
    library.write(OVERRIDES, "[item]\ngenre = \"G\"\n");
    let mut refused = 0;
    each_interruption(&library, |at| {
        let new = library.root.join("../ipod/.jeeves/pending/1/new");
        let copy = library.root.join("../ipod/A/X/T2.mp3");
        if !new.join("T2.mp3").exists() {
            return;
        }
        refused += 1;
        retitle(&copy, "mine");
        let mine = fs::read(&copy).unwrap();
        let (ok, _, err, _) = run(&library, &SYNC);
        assert!(!ok);
        assert_eq!(
            err,
            "error: A/X: changed since an update of it was interrupted, so \
             move or delete these files, and sync again to finish the update: \
             T2.mp3\n",
            "{at}"
        );
        assert_eq!(fs::read(&copy).unwrap(), mine);
        fs::remove_file(&copy).unwrap();
        let (line, encoded) = sync(&library, &[]);
        assert_eq!(line, "finished interrupted changes: A/X");
        assert_eq!(encoded, 0);
    });
    assert!(refused > 1, "{refused}");
}

/// FAT keeps times in steps of 2 seconds, which only shows once it is mounted
/// again.
#[test]
fn rounded_times_after_a_crash_are_no_edits() {
    let library = synced(MP3);
    change_everything(&library);
    each_interruption(&library, |at| {
        for name in media(&library, "ipod").keys() {
            let path = library.root.join("../ipod").join(name);
            let time = fs::metadata(&path).unwrap().modified().unwrap();
            let time = time.duration_since(UNIX_EPOCH).unwrap().as_secs();
            let time = UNIX_EPOCH + Duration::from_secs(time / 2 * 2);
            let file = fs::File::options().write(true).open(&path).unwrap();
            file.set_modified(time).unwrap();
        }
        let (line, encoded) = sync(&library, &[]);
        assert_eq!(line, "finished interrupted changes: A/X", "{at}");
        assert_eq!(encoded, 0, "{at}");
    });
}

/// Finishing doesn't need the other library.
#[test]
fn finishing_works_without_the_source() {
    let library = synced(MP3);
    change_everything(&library);
    let away = library.root.parent().unwrap().join("away");
    each_interruption(&library, |at| {
        fs::rename(&library.root, &away).unwrap();
        let ipod = away.with_file_name("ipod");
        let sync = |args: &[&str]| {
            let mut command = library.command(args);
            let out = command.current_dir(&ipod).output().unwrap();
            assert_eq!(out.status.code(), Some(1), "{at}");
            let err = String::from_utf8(out.stderr).unwrap();
            assert!(err.contains("the library to sync from isn't there"));
            (String::from_utf8(out.stdout).unwrap(), err)
        };
        let before = snapshot(&ipod);
        let (out, err) = sync(&["sync", "--dry-run"]);
        assert_eq!(out, "");
        assert!(err.contains("the next `sync` finishes: A/X\n"), "{err}");
        assert_eq!(snapshot(&ipod), before, "{at}");
        let (out, _) = sync(&["sync", "--yes"]);
        assert_eq!(out, "finished interrupted changes: A/X\n", "{at}");
        assert_eq!(sync(&["sync", "--yes"]).0, "", "{at}");
        fs::rename(&away, &library.root).unwrap();
        assert_same_as_new(&library, &[]);
        assert_synced(&library);
    });
}

/// A damaged list of what to do is an error that says how to go on, and doing
/// that loses nothing.
#[test]
fn a_damaged_update_can_be_given_up() {
    let library = synced(MP3);
    change_everything(&library);
    library.write("../ipod/A/X/notes.txt", "mine");
    let ipod = library.root.join("../ipod");
    let (own, album) = (ipod.join(".jeeves/pending/1"), ipod.join("A/X"));
    let (broken, away) = (
        library.root.join("../broken"),
        library.root.join("../moved"),
    );
    let mut count = 0;
    each_interruption(&library, |at| {
        copy_all(&ipod, &broken);
        count += 1;
        // Not every kind at every point, since that takes long.
        for damage in [count % 5, (count + 2) % 5] {
            copy_all(&broken, &ipod);
            let files = own.join("files.toml");
            match damage {
                0 => fs::remove_file(files).unwrap(),
                1 => fs::write(files, "step = \"col").unwrap(),
                2 => fs::write(files, b"\xff\0").unwrap(),
                3 => fs::remove_dir_all(own.join("new")).unwrap(),
                _ => fs::write(own.join("manifest.toml"), "vers").unwrap(),
            }
            let before = snapshot(&ipod);
            // The other item is synced anyway.
            let genre = format!("[item]\ngenre = \"G{at}.{damage}\"\n");
            library.write("y/.jeeves/overrides.toml", genre);
            let (ok, out, err, _) = run(&library, &SYNC);
            assert!(!ok);
            assert!(out.ends_with("synced 1 item\n"), "{out}");
            assert_eq!(
                err,
                "error: A/X: an update of it was interrupted and can't be \
                 finished, since .jeeves/pending/1 is damaged, so move both \
                 folders out of the library, and sync again to make the item \
                 again\n"
            );
            let now = snapshot(&ipod);
            for (path, data) in &before {
                if path.starts_with(&album) || path.starts_with(&own) {
                    assert!(now[path] == *data, "{at}: {}", path.display());
                }
            }

            let _ = fs::remove_dir_all(&away);
            fs::create_dir(&away).unwrap();
            fs::rename(&own, away.join("1")).unwrap();
            fs::rename(&album, away.join("X")).unwrap();
            sync(&library, &[]);
            let notes = away.join("X/notes.txt");
            assert_eq!(fs::read(&notes).unwrap(), b"mine");
        }
    });
    assert!(count >= 5, "{count}");
}

/// A copy with another time is read to its end, since a damaged FLAC still
/// has the hash that it should.
#[test]
fn damage_of_the_same_size_is_undone() {
    for (convert, name, steps) in [
        ("", "T1.flac", "copy 1 file"),
        ("", "T4.mp3", "copy 1 file"),
        (MP3, "T1.mp3", "convert 1 file to mp3-v9"),
    ] {
        let library = synced(convert);
        let path = library.root.join("../ipod/A/X").join(name);
        let good = fs::read(&path).unwrap();
        let mut data = good.clone();
        let start = data.len() * 9 / 10;
        data[start..].fill(0);
        fs::write(&path, data).unwrap();
        let (line, _) = sync(&library, &[]);
        let want = format!("A/X: undo changes made here (1 edited): {steps}");
        assert_eq!(line, want, "{name}");
        assert!(fs::read(&path).unwrap() == good, "{name}");

        // One that is whole is only recorded.
        fs::write(&path, &good).unwrap();
        assert_eq!(sync(&library, &[]).0, "no changes");
    }

    // Without `flac`, nobody can tell, so it isn't taken for damaged.
    let library = synced("");
    let path = library.root.join("../ipod/A/X/T1.flac");
    let good = fs::read(&path).unwrap();
    fs::write(&path, &good).unwrap();
    let mut command = library.command(&SYNC);
    let out = command.env("PATH", "/nonexistent").output().unwrap();
    let err = String::from_utf8(out.stderr).unwrap();
    assert_eq!(out.stdout, b"no changes\n");
    assert!(err.contains("T1.flac: can't find `flac` on PATH"), "{err}");
    assert_eq!(out.status.code(), Some(1));
    assert_eq!(sync(&library, &[]).0, "no changes");
}

/// Tracks whose audio is swapped during the review are the same set of audio,
/// but not what was approved.
#[test]
fn audio_that_swaps_after_the_review() {
    let library = synced("");
    library.write(OVERRIDES, "[item]\ngenre = \"G\"\n");
    let lock = library.read(LOCK);
    let hashes = lock.lines().filter(|line| line.starts_with("hash"));
    let hashes: Vec<_> = hashes.collect();
    let swapped = lock.replace(hashes[0], "@");
    let swapped = swapped.replace(hashes[1], hashes[0]);
    library.write("../swapped.toml", swapped.replace('@', hashes[1]));
    let before = (media(&library, "ipod"), manifests(&library, "ipod"));
    let meanwhile = "mv x/1.flac x/t; mv x/2.flac x/1.flac; \
                     mv x/t x/2.flac; cp ../swapped.toml x/.jeeves/lock.toml";
    let args = ["-C", "../ipod", "sync"];
    let out = Server::new().type_after(&library, &args, "y\n", meanwhile);
    assert!(out.contains("error: x: changed since it was read"), "{out}");
    assert!(out.contains("synced 0 items"), "{out}");
    let after = (media(&library, "ipod"), manifests(&library, "ipod"));
    assert!(after == before);
    sync(&library, &[]);
}
