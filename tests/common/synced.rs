//! A library with albums of a few tracks, and a synced one in `../ipod`.

use std::collections::BTreeMap;
use std::fs::{self, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::os::unix::process::ExitStatusExt;
use std::path::Path;
use std::process::Command;
use std::time::Duration;

use super::{Library, MUSIC, everything, jpeg, md5, snapshot};

pub const SYNC: [&str; 4] = ["-C", "../ipod", "sync", "--yes"];
pub const LOCK: &str = "x/.jeeves/lock.toml";
pub const OVERRIDES: &str = "x/.jeeves/overrides.toml";

/// Adds a track to an album. The last one is an MP3, which is always copied.
pub fn track(library: &Library, folder: &str, n: i16) -> String {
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
pub fn mp3_hash(path: &Path) -> String {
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

pub fn album(library: &Library, folder: &str, name: &str, tracks: &[i16]) {
    let mut lock = format!(
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"{name}\"\n\
         albumartist = \"A\"\n"
    );
    for n in tracks {
        lock += &track(library, folder, *n);
    }
    library.write(&format!("{folder}/.jeeves/lock.toml"), lock);
}

pub fn configure(library: &Library, dir: &str, convert: &str, sync: &str) {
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

pub const MP3: &str = "convert = \"mp3-v9\"";
pub const COVER_FILE: &str = "cover_file = true";

/// An album of three FLACs and an MP3 that is synced, and another one.
pub fn synced(convert: &str) -> Library {
    synced_with(convert, &[1, 2, 3, 4])
}

pub fn synced_with(convert: &str, tracks: &[i16]) -> Library {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", tracks);
    album(&library, "y", "Y", &[5]);
    library.write("x/cover.jpg", jpeg(90, 90, 1));
    configure(&library, "ipod", convert, COVER_FILE);
    library.jeeves(&SYNC).unwrap();
    library
}

pub fn replace(library: &Library, path: &str, from: &str, to: &str) {
    let text = library.read(path);
    assert!(text.contains(from), "{from}: {text}");
    library.write(path, text.replacen(from, to, 1));
}

/// Removes a track from the album.
pub fn remove(library: &Library, n: i16) {
    let lock = library.read(LOCK);
    let start = lock.find(&format!("[file.\"1-0{n}\"]")).unwrap();
    let end = lock[start + 1..].find("[file.");
    let end = end.map_or(lock.len(), |end| start + 1 + end);
    library.write(LOCK, lock[..start].to_owned() + &lock[end..]);
    fs::remove_file(library.root.join(format!("x/{n}.flac"))).unwrap();
}

/// Replaces the audio of a track in the source.
pub fn other_audio(library: &Library, n: i16) {
    let lock = library.read(LOCK);
    let path = format!("x/{n}.flac");
    let start = lock.find(&format!("name = \"{n}.flac\"")).unwrap();
    let old = lock[start..].split('"').nth(3).unwrap().to_owned();
    let new = library.flac(&path, n + 100, &[]);
    library.write(LOCK, lock.replace(&old, &format!("flac-md5:{new}")));
}

/// The files in a synced library, by relative path.
pub fn media(library: &Library, dir: &str) -> BTreeMap<String, Vec<u8>> {
    let root = library.root.join("..").join(dir).canonicalize().unwrap();
    let files = snapshot(&root).into_iter().map(|(path, data)| {
        let path = path.strip_prefix(&root).unwrap().to_str().unwrap();
        (path.to_owned(), data)
    });
    files.filter(|(p, _)| !p.starts_with(".jeeves")).collect()
}

/// What the manifests say, apart from what differs for each copy.
pub fn manifests(library: &Library, dir: &str) -> Vec<String> {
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
pub fn content(library: &Library, dir: &str) -> Vec<(String, Vec<String>)> {
    let describe = |(path, data): (String, Vec<u8>)| {
        let full = format!("../{dir}/{path}");
        let seen = match path.rsplit_once('.').unwrap().1 {
            "mp3" | "flac" => {
                let mut seen = library.tags(&full);
                seen.extend(library.covers(&full));
                seen
            }
            _ => vec![md5(&data)],
        };
        (path, seen)
    };
    media(library, dir).into_iter().map(describe).collect()
}

/// Puts a `lame` first on the PATH that logs when it encodes.
pub fn counting(library: &Library) -> String {
    let path = std::env::var("PATH").unwrap();
    let real = std::env::split_paths(&path).map(|dir| dir.join("lame"));
    let real = real.into_iter().find(|path| path.exists()).unwrap();
    // Not the same one as before, since an encoder can outlive the run that
    // was killed.
    let used = |n: &u32| library.exists(&format!("../logs/{n}"));
    let n = (0..).find(|n| !used(n)).unwrap();
    library.write(&format!("../logs/{n}"), "");
    let log = library.root.join(format!("../logs/{n}"));
    // A shell from a killed run can still be reading the last one.
    let _ = fs::remove_file(library.root.join("../bin/lame"));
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
pub fn encoded(library: &Library) -> usize {
    let exists = |n: &u32| library.exists(&format!("../logs/{n}"));
    let last = (0..).take_while(exists).last().unwrap();
    library.read(&format!("../logs/{last}")).lines().count()
}

/// Runs a sync. Returns whether it worked, its output, its errors, and how many
/// files it encoded.
pub fn run(library: &Library, args: &[&str]) -> (bool, String, String, usize) {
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
pub fn assert_synced(library: &Library) {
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
pub fn sync(library: &Library, foreign: &[&str]) -> (String, usize) {
    let source = snapshot(&library.root);
    let (ok, out, err, encoded) = run(library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(err, "");
    assert_same_as_new(library, foreign);
    assert_synced(library);
    assert_eq!(snapshot(&library.root), source, "the source changed");
    (out.lines().next().unwrap().to_owned(), encoded)
}

pub fn assert_same_as_new(library: &Library, foreign: &[&str]) {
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
    // Their numbers can differ.
    let sorted = |dir| {
        let mut texts = manifests(library, dir);
        texts.sort();
        texts
    };
    assert_eq!(sorted("ipod"), sorted("new"));
}

pub fn copy_all(from: &Path, to: &Path) {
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

pub fn kill(library: &Library, at: u32) -> bool {
    let mut command = library.command(&SYNC);
    command.env("JEEVES_CRASH_AT", at.to_string());
    command.env("PATH", counting(library));
    let out = command.output().unwrap();
    if !out.status.success() {
        assert_eq!(out.status.signal(), Some(9), "{at}: {out:?}");
    }
    !out.status.success()
}

/// Four albums that are synced: X and Y with two tracks, and Z and W.
pub fn four(convert: &str) -> Library {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[1, 2]);
    album(&library, "y", "Y", &[3, 4]);
    album(&library, "z", "Z", &[5]);
    album(&library, "w", "W", &[6]);
    configure(&library, "ipod", convert, COVER_FILE);
    library.jeeves(&SYNC).unwrap();
    library
}

/// Names an album's folder in the synced library, without changing its tags.
pub fn name(library: &Library, folder: &str, album: &str) {
    let text = format!("[names]\nalbum = \"{album}\"\n");
    library.write(&format!("{folder}/.jeeves/overrides.toml"), text);
}

pub fn genre(library: &Library, folder: &str, genre: &str) {
    let text = format!("[item]\ngenre = \"{genre}\"\n");
    library.write(&format!("{folder}/.jeeves/overrides.toml"), text);
}

/// Renames a folder in the source.
pub fn mv(library: &Library, from: &str, to: &str) {
    let to = library.root.join(to);
    fs::create_dir_all(to.parent().unwrap()).unwrap();
    fs::rename(library.root.join(from), to).unwrap();
}

pub fn rm(library: &Library, folder: &str) {
    fs::remove_dir_all(library.root.join(folder)).unwrap();
}

/// The lines of the review about items, and what is below them.
pub fn review(out: &str) -> Vec<&str> {
    let lines = out.lines().take_while(|line| !line.is_empty());
    lines.filter(|line| *line != "no changes").collect()
}

/// Syncs without encoding anything, and checks the result like `sync`. Returns
/// the review.
pub fn moved(library: &Library, foreign: &[&str]) -> Vec<String> {
    let source = snapshot(&library.root);
    let (ok, out, err, encoded) = run(library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!((&err[..], encoded), ("", 0), "{out}");
    assert_synced(library);
    assert_same_as_new(library, foreign);
    assert_eq!(snapshot(&library.root), source, "the source changed");
    review(&out).into_iter().map(str::to_owned).collect()
}

/// Names in a folder, as they are spelled on the disk.
pub fn names(library: &Library, dir: &str) -> Vec<String> {
    let dir = fs::read_dir(library.root.join(dir)).unwrap();
    let names = dir.map(|e| e.unwrap().file_name().into_string().unwrap());
    let mut names: Vec<_> =
        names.filter(|name| !name.starts_with(".jeeves")).collect();
    names.sort();
    names
}

/// Runs a sync that must not remove anything, and returns its errors.
pub fn keeps(library: &Library, ok: bool) -> String {
    let before = media(library, "ipod");
    let (now_ok, out, err, _) = run(library, &SYNC);
    assert_eq!(now_ok, ok, "{out}{err}");
    let now = media(library, "ipod");
    for (path, data) in &before {
        assert!(now.get(path) == Some(data), "{path}: {err}");
    }
    err
}

pub fn ipod_of(library: &Library) -> std::path::PathBuf {
    library.root.with_file_name("ipod")
}
