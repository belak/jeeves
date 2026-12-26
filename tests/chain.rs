//! A device that is synced from a synced library: `library` to `../ipod` to
//! `../dap`.

mod common;

use std::fs::{self, File, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::process::{Command, Stdio};
use std::time::{Duration, SystemTime};

use lofty::file::TaggedFileExt;

use common::musicbrainz::Server;
use common::synced::*;
use common::{Library, MUSIC, everything, jpeg, snapshot};

const DAP: [&str; 4] = ["-C", "../dap", "sync", "--yes"];

/// Makes a library in `dir` that is synced from `from`, with names of its own.
fn link(library: &Library, dir: &str, from: &str, convert: &str, sync: &str) {
    configure(library, dir, convert, sync);
    let path = format!("../{dir}/.jeeves/library.toml");
    let base = library.root.parent().unwrap();
    let old = format!("\"{}\"", library.root.display());
    let new = format!("\"{}\"", base.join(from).display());
    replace(library, &path, &old, &new);
    replace(
        library,
        &path,
        "\"{{ title }}\"",
        "\"{{ number }} {{ title }}\"",
    );
}

/// Runs a sync of the device while the archive isn't there.
fn dap(library: &Library, args: &[&str]) -> (bool, String, String, usize) {
    let away = library.root.with_file_name("away");
    fs::rename(&library.root, &away).unwrap();
    // Commands start there.
    fs::create_dir(&library.root).unwrap();
    let result = run(library, args);
    fs::remove_dir(&library.root).unwrap();
    fs::rename(&away, &library.root).unwrap();
    result
}

/// Syncs the device, and checks that it is the same as a new one, that doing it
/// again does nothing, and that the middle library stays as it is. Returns the
/// review.
fn follow(library: &Library) -> Vec<String> {
    let middle = snapshot(&ipod_of(library));
    let (ok, out, err, _) = dap(library, &DAP);
    assert!(ok, "{err}");
    assert_eq!(err, "");
    assert_eq!(snapshot(&ipod_of(library)), middle);

    let before = everything(library);
    let (_, again, err, _) = dap(library, &DAP);
    assert_eq!((&again[..], &err[..]), ("no changes\n", ""));
    assert_eq!(
        library
            .jeeves(&["-C", "../dap", "status"])
            .unwrap()
            .lines()
            .count(),
        1
    );
    let now = everything(library);
    let logs = |(path, _): &(std::path::PathBuf, _)| {
        !["logs", "bin"]
            .iter()
            .any(|dir| path.starts_with(library.root.with_file_name(dir)))
    };
    let state = |all: Vec<_>| all.into_iter().filter(logs).collect::<Vec<_>>();
    assert!(state(now) == state(before), "it wrote something");

    let new = library.root.with_file_name("dap2");
    let _ = fs::remove_dir_all(&new);
    let settings = library.read("../dap/.jeeves/library.toml");
    library.write("../dap2/.jeeves/library.toml", settings);
    library.jeeves(&["-C", "../dap2", "sync", "--yes"]).unwrap();
    assert_eq!(content(library, "dap"), content(library, "dap2"));
    let sorted = |dir| {
        let mut texts = manifests(library, dir);
        texts.sort();
        texts
    };
    assert_eq!(sorted("dap"), sorted("dap2"));
    review(&out).into_iter().map(str::to_owned).collect()
}

#[test]
fn a_device_is_the_same_as_one_synced_directly() {
    let library = synced(MP3);
    library.write(
        OVERRIDES,
        "[item]\ngenre = \"Jazz\"\n[names]\nalbum = \"Short\"\n\
         [file.\"1-02\".names]\ntitle = \"Two\"\n",
    );
    library.jeeves(&SYNC).unwrap();
    link(&library, "dap", "ipod", MP3, COVER_FILE);
    link(&library, "direct", "library", MP3, COVER_FILE);
    let (_, _, err, encoded) = dap(&library, &DAP);
    assert_eq!((&err[..], encoded), ("", 0));
    library
        .jeeves(&["-C", "../direct", "sync", "--yes"])
        .unwrap();
    let got = content(&library, "dap");
    assert_eq!(got, content(&library, "direct"));
    let files: Vec<_> = got.iter().map(|(path, _)| &path[..]).collect();
    let want = [
        "A/Short/1 T1.mp3",
        "A/Short/2 Two.mp3",
        "A/Short/3 T3.mp3",
        "A/Short/4 T4.mp3",
        "A/Short/cover.jpg",
        "A/Y/5 T5.mp3",
    ];
    assert_eq!(files, want);
    assert!(got[0].1.iter().any(|tag| tag.contains("Jazz")), "{got:?}");
    assert!(got[0].1.iter().any(|tag| tag.contains("REPLAYGAIN")));
    // Apart from the folders in the source, even the manifests are.
    let texts = |dir| {
        let texts = manifests(&library, dir).into_iter().map(|text| {
            text.lines()
                .filter(|l| {
                    !l.starts_with("source = \"A/")
                        && !l.starts_with("source = \"x")
                        && !l.starts_with("source = \"y")
                })
                .collect::<Vec<_>>()
                .join("\n")
        });
        let mut texts: Vec<_> = texts.collect();
        texts.sort();
        texts
    };
    assert_eq!(texts("dap"), texts("direct"));
    follow(&library);

    // So it can also change over to the archive, and back.
    let files = media(&library, "dap");
    for from in ["../library", "../ipod"] {
        let args = [&DAP[..], &["--from", from]].concat();
        let (_, out, err, encoded) = run(&library, &args);
        assert_eq!((&out[..], &err[..], encoded), ("no changes\n", "", 0));
        assert!(media(&library, "dap") == files);
    }
}

#[test]
fn changes_pass_down() {
    let library = synced(MP3);
    link(&library, "dap", "ipod", "", COVER_FILE);
    assert_eq!(
        follow(&library),
        ["A/X: copy 4 files, add cover.jpg", "A/Y: copy 1 file"]
    );
    let step = |change: &dyn Fn(), want: &[&str]| {
        change();
        // Nothing gets here before it is in the middle one.
        let (ok, out, _, _) = dap(&library, &DAP);
        assert!(ok);
        assert_eq!(out, "no changes\n");
        library.jeeves(&SYNC).unwrap();
        assert_eq!(follow(&library), want);
    };
    step(
        &|| genre(&library, "x", "Jazz"),
        &["A/X: change tags of 4 files"],
    );
    // The archive's folder alone changes nothing further down.
    step(&|| mv(&library, "x", "z/x"), &[]);
    step(&|| mv(&library, "z/x", "x"), &[]);
    step(
        &|| name(&library, "x", "Z"),
        &["A/X: move to A/Z, change tags of 4 files"],
    );
    step(
        &|| replace(&library, LOCK, "\"T2\"", "\"T9\""),
        &["A/Z: change tags of 1 file, rename 1 file"],
    );
    step(
        &|| other_audio(&library, 1),
        &["A/Z: convert"].map(|_| "A/Z: copy 1 file"),
    );
    step(
        &|| library.write("x/cover.jpg", jpeg(80, 80, 3)),
        &["A/Z: change tags of 4 files, replace cover.jpg"],
    );
    step(
        &|| remove(&library, 3),
        &[
            "A/Z: remove 1 file, change tags of 3 files",
            "  remove: 3 T3.mp3",
        ],
    );
    step(&|| album(&library, "w", "W", &[6]), &["A/W: copy 1 file"]);
    step(
        &|| rm(&library, "y"),
        &["A/Y: remove this item with 1 file"],
    );

    // Folders that swap.
    step(
        &|| {
            name(&library, "x", "W");
            name(&library, "w", "Z");
        },
        &["A/Z: move to A/W", "A/W: move to A/Z"],
    );

    // Another format in the middle is another file.
    step(
        &|| {
            let path = "../ipod/.jeeves/library.toml";
            replace(&library, path, "mp3-v9", "mp3-v5");
            library
                .jeeves(&["-C", "../ipod", "sync", "--dry-run"])
                .unwrap();
        },
        &["A/W: copy 2 files", "A/Z: copy 1 file"],
    );
}

/// LAME of another version makes other files from the same ones, but none of
/// them have to be copied again.
#[test]
fn a_middle_library_that_is_made_again() {
    let library = synced(MP3);
    link(&library, "dap", "ipod", "", "");
    library.jeeves(&DAP).unwrap();
    let before = media(&library, "dap");
    let made = media(&library, "ipod");
    let settings = library.read("../ipod/.jeeves/library.toml");
    fs::remove_dir_all(ipod_of(&library)).unwrap();
    library.write("../ipod/.jeeves/library.toml", settings);
    let err = library.jeeves(&DAP).unwrap_err();
    assert!(err.contains("has no items"), "{err}");

    let path = counting(&library);
    replace(&library, "../bin/lame", "\"$@\"", "--lowpass 5 \"$@\"");
    replace(&library, "../bin/lame", "' --lowpass 5", "' $low");
    replace(
        &library,
        "../bin/lame",
        "exec",
        "[ \"$1\" = --version ] || low='--lowpass 5'\nexec",
    );
    let mut command = library.command(&SYNC);
    let out = command.env("PATH", path).output().unwrap();
    assert!(out.status.success(), "{out:?}");
    assert!(media(&library, "ipod")["A/X/T1.mp3"] != made["A/X/T1.mp3"]);
    let (ok, out, err, _) = dap(&library, &DAP);
    assert!(ok, "{err}");
    assert_eq!(out, "no changes\n");
    assert!(media(&library, "dap") == before);

    // One that has to be made again gets what is there now.
    fs::remove_file(library.root.join("../dap/A/X/1 T1.mp3")).unwrap();
    let (ok, _, err, _) = dap(&library, &DAP);
    assert!(ok, "{err}");
    let now = media(&library, "dap");
    assert!(now["A/X/1 T1.mp3"] != before["A/X/1 T1.mp3"]);
    assert!(now["A/X/2 T2.mp3"] == before["A/X/2 T2.mp3"]);
    assert_eq!(library.jeeves(&DAP).unwrap(), "no changes\n");
}

#[test]
fn copies_that_are_converted_later() {
    let library = synced("");
    link(&library, "dap", "ipod", MP3, "");
    link(&library, "direct", "library", MP3, "");
    let (ok, out, err, encoded) = dap(&library, &DAP);
    assert!(ok, "{err}");
    assert_eq!((&err[..], encoded), ("", 4), "{out}");
    library
        .jeeves(&["-C", "../direct", "sync", "--yes"])
        .unwrap();
    assert_eq!(content(&library, "dap"), content(&library, "direct"));
    assert_eq!(follow(&library), [""; 0]);

    // The middle one makes the same from now on.
    let path = "../ipod/.jeeves/library.toml";
    replace(
        &library,
        path,
        "\n\n[sync]",
        "\nconvert = \"mp3-v9\"\n[sync]",
    );
    library.jeeves(&SYNC).unwrap();
    assert_eq!(follow(&library), [""; 0]);
}

#[test]
fn settings_that_the_source_decides() {
    let library = synced(MP3);
    link(
        &library,
        "dap",
        "ipod",
        "convert = \"mp3-v0\"",
        "cover_size = 64",
    );
    let (ok, out, err, encoded) = dap(&library, &DAP);
    assert!(ok, "{err}");
    let from = ipod_of(&library).display().to_string();
    let want = format!(
        "warning: files that are mp3-v9 in {from} stay that, since converted \
         files aren't converted again to mp3-v0\n"
    );
    assert_eq!((err, encoded), (want, 0));
    assert!(!out.contains("`convert` isn't set"), "{out}");
    let cover = |dir: &str| library.covers(&format!("../{dir}/A/X/1 T1.mp3"));
    link(&library, "direct", "library", MP3, "cover_size = 64");
    library
        .jeeves(&["-C", "../direct", "sync", "--yes"])
        .unwrap();
    // The cover is under 1024 pixels, so both scale the same one.
    assert_eq!(cover("dap"), cover("direct"));

    // Never larger than what is there.
    let path = "../ipod/.jeeves/library.toml";
    replace(&library, path, COVER_FILE, "cover_size = 70");
    library.jeeves(&SYNC).unwrap();
    link(
        &library,
        "dap",
        "ipod",
        "",
        "cover_size = 80\ncover_file = true",
    );
    let (ok, out, err, _) = dap(&library, &DAP);
    assert!(ok, "{err}");
    let want = format!(
        "warning: `cover_file` has nothing to copy, since it isn't set in \
         {from}\n"
    );
    assert_eq!(err, want);
    assert!(out.starts_with("A/X: change tags of 4 files\n"), "{out}");
    assert_eq!(cover("dap"), library.covers("../ipod/A/X/T1.mp3"));
    assert!(!library.exists("../dap/A/X/cover.jpg"));
    let (_, out, _, _) = dap(&library, &DAP);
    assert_eq!(out, "no changes\n");

    // A cover that someone put there isn't the item's.
    library.write("../ipod/A/Y/cover.jpg", jpeg(50, 50, 1));
    let (_, out, _, _) = dap(&library, &DAP);
    assert_eq!(out, "no changes\n");
}

/// A picture is only compressed again if it has to be smaller here.
#[test]
fn covers_that_are_small_already() {
    let library = synced(MP3);
    library.write("x/cover.jpg", jpeg(900, 700, 1));
    library.jeeves(&SYNC).unwrap();
    let file = |dir: &str| media(&library, dir).remove("A/X/cover.jpg");
    let track = |dir: &str| {
        let name = if dir == "ipod" { "T1" } else { "1 T1" };
        library.covers(&format!("../{dir}/A/X/{name}.mp3"))
    };
    let size = |dir: &str| {
        let image = image::load_from_memory(&file(dir).unwrap()).unwrap();
        (image.width(), image.height())
    };
    assert_eq!(size("ipod"), (500, 389));
    // Also if it would be larger from the archive.
    for (convert, size) in [
        (MP3, ""),
        ("", ""),
        ("", "cover_size = 500"),
        (MP3, "cover_size = 800"),
    ] {
        let settings = format!("{size}\n{COVER_FILE}");
        link(&library, "dap", "ipod", convert, &settings);
        follow(&library);
        assert!(file("dap") == file("ipod"), "{convert} {size}");
        assert_eq!(track("dap"), track("ipod"), "{convert} {size}");
    }
    link(&library, "dap", "ipod", MP3, COVER_FILE);
    link(&library, "direct", "library", MP3, COVER_FILE);
    let args = ["-C", "../direct", "sync", "--yes"];
    library.jeeves(&args).unwrap();
    follow(&library);
    assert_eq!(content(&library, "dap"), content(&library, "direct"));

    let settings = format!("cover_size = 90\n{COVER_FILE}");
    link(&library, "dap", "ipod", MP3, &settings);
    let lines = follow(&library);
    assert_eq!(lines, ["A/X: change tags of 4 files, replace cover.jpg"]);
    assert_eq!(size("dap"), (90, 70));
}

/// Covers are then made smaller twice, once in each library.
#[test]
fn a_middle_library_with_larger_covers() {
    let library = synced(MP3);
    library.write("x/cover.jpg", jpeg(1200, 900, 1));
    let path = "../ipod/.jeeves/library.toml";
    let larger = format!("cover_size = 800\n{COVER_FILE}");
    replace(&library, path, COVER_FILE, &larger);
    library.jeeves(&SYNC).unwrap();
    let sizes = |dir: &str, track: &str| {
        let size = |image: &[u8]| {
            let image = image::load_from_memory(image).unwrap();
            (image.width(), image.height())
        };
        let track = ipod_of(&library).with_file_name(dir).join(track);
        let track = lofty::read_from_path(track).unwrap();
        let embedded = track.primary_tag().unwrap().pictures()[0].data();
        let file = &media(&library, dir)["A/X/cover.jpg"];
        (size(embedded), size(file))
    };
    assert_eq!(sizes("ipod", "A/X/T1.mp3"), ((800, 600), (800, 600)));
    for (size, want) in [
        ("", (500, 375)),
        ("cover_size = 300", (300, 225)),
        // The middle library has no larger ones.
        ("cover_size = 1000", (800, 600)),
    ] {
        let settings = format!("{size}\n{COVER_FILE}");
        link(&library, "dap", "ipod", MP3, &settings);
        follow(&library);
        assert_eq!(sizes("dap", "A/X/1 T1.mp3"), (want, want), "{size}");
    }
}

/// Its size and time are right, so `sync` doesn't notice in the middle one.
#[test]
fn a_damaged_cover_file_in_the_middle() {
    let library = synced(MP3);
    let path = ipod_of(&library).join("A/X/cover.jpg");
    let time = fs::metadata(&path).unwrap().modified().unwrap();
    let mut data = fs::read(&path).unwrap();
    let half = data.len() / 2;
    data[half..].fill(0);
    fs::write(&path, data).unwrap();
    let file = File::options().write(true).open(&path).unwrap();
    file.set_modified(time).unwrap();
    link(&library, "dap", "ipod", MP3, COVER_FILE);
    let (ok, out, err, _) = dap(&library, &DAP);
    assert!(!ok && out.contains("synced 1 item"), "{out}");
    assert!(err.contains("A/X: can't read the cover cover.jpg"), "{err}");
    assert!(!library.exists("../dap/A/X"));
}

/// Runs a sync of the device that must not change anything, and returns its
/// errors.
fn refused(library: &Library) -> String {
    let state = || {
        let mut all = snapshot(&library.root.with_file_name("dap"));
        // What it couldn't get is noted.
        all.retain(|path, _| !path.ends_with(".jeeves/failed.toml"));
        all
    };
    let before = state();
    let (ok, out, err, _) = dap(library, &DAP);
    assert!(!ok, "{out}");
    let now = state();
    assert!(now == before, "{out}{err}");
    err
}

#[test]
fn a_middle_library_that_was_changed() {
    let library = synced(MP3);
    link(&library, "dap", "ipod", "", COVER_FILE);
    library.jeeves(&DAP).unwrap();
    let old = library.root.with_file_name("old");
    let ipod = ipod_of(&library);
    copy_all(&ipod, &old);
    let track = ipod.join("A/X/T1.mp3");
    let later = SystemTime::now() + Duration::from_secs(9);
    type Change<'a> = &'a dyn Fn();
    let changes: [(Change, &str); 5] = [
        (&|| fs::remove_file(&track).unwrap(), "missing: T1.mp3"),
        (&|| fs::write(&track, "x").unwrap(), "changed: T1.mp3"),
        (
            &|| {
                let file = File::options().write(true).open(&track).unwrap();
                file.set_modified(later).unwrap();
            },
            "changed: T1.mp3",
        ),
        (
            &|| fs::remove_file(ipod.join("A/X/cover.jpg")).unwrap(),
            "missing: cover.jpg",
        ),
        (
            &|| {
                let to = ipod.join("A/other");
                fs::rename(ipod.join("A/X"), to).unwrap();
            },
            "missing: T1.mp3, T2.mp3, T3.mp3, T4.mp3, cover.jpg",
        ),
    ];
    for (change, problem) in changes {
        change();
        // Other items go on.
        genre(&library, "y", problem);
        let err = refused(&library);
        let want = format!(
            "error: A/X: isn't as it was synced to {}, so run `jeeves sync` \
             there first ({problem})\n",
            ipod.display()
        );
        assert_eq!(err, want);
        let status = ["-C", "../dap", "status"];
        assert_eq!(library.jeeves(&status).unwrap_err(), want);
        library.jeeves(&SYNC).unwrap();
        library.jeeves(&DAP).unwrap();
        assert_eq!(library.jeeves(&DAP).unwrap(), "no changes\n");
        copy_all(&old, &ipod);
        library.jeeves(&SYNC).unwrap();
        library.jeeves(&DAP).unwrap();
    }

    // Damage that only reading it shows. It has the same size and time.
    let time = fs::metadata(&track).unwrap().modified().unwrap();
    let mut data = fs::read(&track).unwrap();
    let last = data.len() - 200;
    data[last] ^= 0xff;
    fs::write(&track, data).unwrap();
    File::options()
        .write(true)
        .open(&track)
        .unwrap()
        .set_modified(time)
        .unwrap();
    fs::remove_file(library.root.join("../dap/A/X/1 T1.mp3")).unwrap();
    let err = refused(&library);
    assert!(
        err.contains("A/X/T1.mp3: is damaged, so delete it"),
        "{err}"
    );
    fs::remove_file(&track).unwrap();
    library.jeeves(&SYNC).unwrap();
    follow(&library);
}

/// What a synced library says that it couldn't get.
fn failures(library: &Library, dir: &str) -> String {
    let notes = library.read(&format!("../{dir}/.jeeves/failed.toml"));
    let start = notes.find("[[failed]]").unwrap_or(notes.len());
    let end = notes.find("\n[[item]]").unwrap_or(notes.len());
    notes[start.min(end)..end].to_owned()
}

/// Syncs the device, which keeps A/Z because of its folder in the middle.
fn kept_there(library: &Library) {
    let before = media(library, "dap");
    let (ok, out, err, _) = dap(library, &DAP);
    assert!(ok, "{err}");
    assert_eq!(out, "no changes\n");
    assert!(err.contains("isn't an item any more: A/Z"), "{err}");
    assert!(media(library, "dap") == before);
}

/// Makes the middle library again from nothing. Returns its errors.
fn rebuild(library: &Library) -> String {
    let settings = library.read("../ipod/.jeeves/library.toml");
    fs::remove_dir_all(ipod_of(library)).unwrap();
    library.write("../ipod/.jeeves/library.toml", settings);
    run(library, &SYNC).2
}

/// What the middle one can't read in the archive isn't gone, also if it never
/// knew what was in there.
#[test]
fn an_unreadable_folder_with_a_rebuilt_middle() {
    let library = four(MP3);
    mv(&library, "z", "disk/z");
    library.jeeves(&SYNC).unwrap();
    link(&library, "dap", "ipod", "", "");
    link(&library, "dap3", "dap", "", "");
    let last = ["-C", "../dap3", "sync", "--yes"];
    library.jeeves(&DAP).unwrap();
    library.jeeves(&last).unwrap();
    let before = media(&library, "dap");
    let disk = library.root.join("disk");
    let own = library.root.join("lost+found");
    fs::create_dir(&own).unwrap();
    for dir in [&disk, &own] {
        fs::set_permissions(dir, Permissions::from_mode(0o0)).unwrap();
    }
    let err = rebuild(&library);
    let list = failures(&library, "ipod");
    // It still knows that when only something else changes.
    genre(&library, "x", "Jazz");
    library.jeeves(&SYNC).unwrap();
    let again = failures(&library, "ipod");
    for dir in [&disk, &own] {
        fs::set_permissions(dir, Permissions::from_mode(0o755)).unwrap();
    }
    assert!(err.contains("can't be read: disk"), "{err}");
    assert!(!library.exists("../ipod/A/Z"));
    assert_eq!(list, "[[failed]]\nitem = \"disk\"\nfolder = true\n");
    assert_eq!(list, again);

    // Nothing is removed, but a track that is gone from an item is.
    remove(&library, 1);
    fs::set_permissions(&disk, Permissions::from_mode(0o0)).unwrap();
    let synced = library.jeeves(&SYNC);
    fs::set_permissions(&disk, Permissions::from_mode(0o755)).unwrap();
    synced.unwrap();
    let warning = "warning: no items are removed, since this can't be read \
                   and could hold one of those that seem to be gone: disk\n";
    for (args, dir) in [(&DAP, "dap"), (&last, "dap3")] {
        let (ok, out, err, _) = dap(&library, args);
        assert!(ok, "{err}");
        assert_eq!(err, warning);
        assert!(out.contains("A/X: remove 1 file"), "{out}");
        assert!(!out.contains("remove this item"), "{out}");
        assert_eq!(failures(&library, dir), list);
        let now = media(&library, dir);
        assert!(now["A/Z/5 T5.mp3"] == before["A/Z/5 T5.mp3"]);

        // The next one can't know from this one what was there.
        let settings = library.read("../dap/.jeeves/library.toml");
        if dir == "dap" {
            fs::remove_dir_all(library.root.join("../dap")).unwrap();
            library.write("../dap/.jeeves/library.toml", settings);
            library.jeeves(&DAP).unwrap();
            assert!(!library.exists("../dap/A/Z"));
        }
    }

    fs::remove_dir(own).unwrap();
    library.jeeves(&SYNC).unwrap();
    assert_eq!(failures(&library, "ipod"), "");
    library.jeeves(&DAP).unwrap();
    assert_eq!(follow(&library), [""; 0]);
}

/// An item whose `.jeeves` folder is gone is only known by its files.
#[test]
fn an_item_without_its_folder_with_a_rebuilt_middle() {
    let library = four(MP3);
    link(&library, "dap", "ipod", "", "");
    library.jeeves(&DAP).unwrap();
    let away = library.root.with_file_name("lost");
    fs::rename(library.root.join("z/.jeeves"), &away).unwrap();
    // Leftovers that say nothing about any item, and never block anything.
    fs::create_dir(library.root.join("empty")).unwrap();
    library.write("notes/log.txt", "x");
    library.write("damaged/1.flac", "x");
    library.write("damaged/2.mp3", "x");
    library.flac("new/1.flac", 50, &[]);
    rm(&library, "w");
    rebuild(&library);
    let list = failures(&library, "ipod");
    assert_eq!(list.matches("[[failed]]").count(), 2, "{list}");
    assert!(
        list.contains("item = \"z\"") && list.contains("item = \"new\""),
        "{list}"
    );
    let z = media(&library, "dap")["A/Z/5 T5.mp3"].clone();
    let (ok, out, err, _) = dap(&library, &DAP);
    assert!(ok, "{err}");
    assert_eq!(
        err,
        "warning: kept, since z isn't an item, but has some of the same \
         content: A/Z\n"
    );
    assert_eq!(review(&out), ["A/W: remove this item with 1 file"]);
    assert!(media(&library, "dap")["A/Z/5 T5.mp3"] == z);

    // A file that can't be read could be anything.
    let audio = library.root.join("new/1.flac");
    fs::set_permissions(&audio, Permissions::from_mode(0o0)).unwrap();
    rm(&library, "y");
    library.jeeves(&SYNC).unwrap();
    let err = {
        let (ok, out, err, _) = dap(&library, &DAP);
        assert!(ok, "{err}");
        assert_eq!(out, "no changes\n");
        err
    };
    assert!(err.contains("no items are removed"), "{err}");
    fs::set_permissions(&audio, Permissions::from_mode(0o644)).unwrap();
    library.jeeves(&SYNC).unwrap();

    fs::rename(&away, library.root.join("z/.jeeves")).unwrap();
    library.jeeves(&SYNC).unwrap();
    assert_eq!(follow(&library), ["A/Y: remove this item with 2 files"]);
}

#[test]
fn a_middle_library_that_lost_a_manifest() {
    let library = four(MP3);
    link(&library, "dap", "ipod", "", "");
    library.jeeves(&DAP).unwrap();
    let dir = ipod_of(&library).join(".jeeves/manifest");
    let (path, _) = snapshot(&dir)
        .into_iter()
        .find(|(_, text)| {
            String::from_utf8_lossy(text).contains("path = \"A/Z\"")
        })
        .unwrap();
    fs::remove_file(path).unwrap();
    let err = refused(&library);
    assert!(err.contains("the manifest of A/Z is gone"), "{err}");
    // The middle one can't make it again while its folder is in the way.
    let (ok, _, err, _) = run(&library, &SYNC);
    assert!(!ok && err.contains("A/Z: is in the way"), "{err}");
    let err = refused(&library);
    assert!(err.contains("the manifest of A/Z is gone"), "{err}");
    fs::remove_dir_all(ipod_of(&library).join("A/Z")).unwrap();
    library.jeeves(&SYNC).unwrap();
    assert_eq!(follow(&library), [""; 0]);
}

#[test]
fn a_read_only_middle_library() {
    let library = synced(MP3);
    link(&library, "dap", "ipod", "", COVER_FILE);
    let ipod = ipod_of(&library);
    let mode = |mode: &str| {
        let mut chmod = Command::new("chmod");
        chmod.args(["-R", mode]).arg(&ipod);
        assert!(chmod.status().unwrap().success());
    };
    let before = snapshot(&ipod);
    mode("a-w");
    assert!(File::create(ipod.join("x")).is_err(), "it can be written");
    let first = dap(&library, &DAP);
    let status = dap(&library, &["-C", "../dap", "status"]);
    fs::remove_file(library.root.join("../dap/A/X/1 T1.mp3")).unwrap();
    let again = dap(&library, &DAP);
    mode("u+w");
    assert!(first.0 && first.2.is_empty(), "{first:?}");
    assert_eq!((status.0, &status.1[..]), (true, "2 items\n"));
    assert!(again.0 && again.1.contains("synced 1 item"), "{again:?}");
    assert!(snapshot(&ipod) == before);
    follow(&library);
}

/// Each waits in its encoder for the other one to get there, too.
#[test]
fn two_devices_at_once() {
    let library = synced("");
    let path = counting(&library);
    replace(
        &library,
        "../bin/lame",
        "exec",
        "if [ \"$1\" != --version ]; then\n\
         touch \"$MEET/$SELF\"\nn=0\n\
         until [ -e \"$MEET/dap\" ] && [ -e \"$MEET/dap3\" ]; do\n\
         n=$((n + 1)); [ $n -lt 300 ] || exit 1; sleep 0.1\ndone\nfi\nexec",
    );
    let meet = library.root.with_file_name("meet");
    fs::create_dir(&meet).unwrap();
    let before = snapshot(&ipod_of(&library));
    let runs = ["dap", "dap3"].map(|dir| {
        link(&library, dir, "ipod", MP3, "");
        let to = format!("../{dir}");
        let mut command = library.command(&["-C", &to, "sync", "--yes"]);
        command
            .env("PATH", &path)
            .env("SELF", dir)
            .env("MEET", &meet);
        command.stdout(Stdio::piped()).stderr(Stdio::piped());
        command.spawn().unwrap()
    });
    for run in runs {
        let out = run.wait_with_output().unwrap();
        assert!(out.status.success() && out.stderr.is_empty(), "{out:?}");
    }
    assert!(snapshot(&ipod_of(&library)) == before);
    assert_eq!(content(&library, "dap"), content(&library, "dap3"));
    follow(&library);
}

/// The cache can be in any library of the chain, and isn't written there.
#[test]
fn a_cache_inside_a_library() {
    let library = synced("");
    library.write("../ipod/.jeeves/cache/x", "");
    for (dir, is_cached) in [
        ("library", false),
        ("ipod/cache", false),
        ("ipod/.jeeves/cache", false),
        ("dap/cache", false),
        ("elsewhere", true),
    ] {
        let _ = fs::remove_dir_all(library.root.with_file_name("dap"));
        link(&library, "dap", "ipod", MP3, "cover_size = 64");
        let cache = library.root.with_file_name("x").join("..").join(dir);
        let _ = fs::create_dir(library.root.with_file_name("x"));
        for command in ["status", "sync"] {
            let mut args = vec!["-C", "../dap", command];
            args.extend((command == "sync").then_some("--yes"));
            let mut command = library.command(&args);
            command.env("XDG_CACHE_HOME", &cache);
            let out = command.output().unwrap();
            assert!(out.status.success(), "{out:?}");
            assert_eq!(cache.join("jeeves").exists(), is_cached, "{dir}");
        }
        assert!(library.exists("../dap/A/X/1 T1.mp3"));
    }
}

#[test]
fn removals_are_guarded_as_with_an_archive() {
    let library = four(MP3);
    link(&library, "dap", "ipod", "", "");
    library.jeeves(&DAP).unwrap();
    // The folder is still there, with files of the user.
    let left = ipod_of(&library).join("A/Z");
    library.write("../ipod/A/Z/scans/mine.txt", "mine");
    rm(&library, "z");
    library.jeeves(&SYNC).unwrap();
    // Any media could be what is left of an item whose manifest was lost.
    for path in ["scans/deep/x.mp3", "T5.mp3"] {
        library.write(&format!("../ipod/A/Z/{path}"), "x");
        kept_there(&library);
        fs::remove_file(left.join(path)).unwrap();
    }
    // So could what can't be read, or is somewhere else.
    let scans = left.join("scans");
    fs::set_permissions(&scans, Permissions::from_mode(0o0)).unwrap();
    let (ok, out, err, _) = dap(&library, &DAP);
    fs::set_permissions(&scans, Permissions::from_mode(0o755)).unwrap();
    assert!(ok, "{err}");
    assert_eq!(out, "no changes\n");
    assert!(err.contains("A/Z"), "{err}");
    let link = left.join("link");
    std::os::unix::fs::symlink("/nonexistent", &link).unwrap();
    kept_there(&library);
    fs::remove_file(link).unwrap();
    let args = ["-C", "../dap", "sync", "--dry-run"];
    let (ok, out, err, _) = dap(&library, &args);
    assert!(ok && err.is_empty(), "{err}");
    assert_eq!(review(&out), ["A/Z: remove this item with 1 file"]);

    // An item with an error that holds the same keeps it.
    album(&library, "v", "V", &[5]);
    library.jeeves(&SYNC).unwrap();
    fs::remove_file(ipod_of(&library).join("A/V/T5.mp3")).unwrap();
    let err = refused(&library);
    assert!(err.contains("missing: T5.mp3"), "{err}");
    assert!(err.contains("some of the same content: A/Z"), "{err}");
    library.jeeves(&SYNC).unwrap();
    assert_eq!(
        follow(&library),
        ["A/Z: move to A/V, change tags of 1 file"]
    );

    // Too much for --yes.
    for folder in ["v", "w", "x"] {
        rm(&library, folder);
    }
    Server::new().type_into(&library, &SYNC[..3], "y\n");
    assert!(!library.exists("../ipod/A/X"));
    let err = refused(&library);
    assert!(err.contains("--yes isn't enough"), "{err}");
    let args = ["-C", "../dap", "sync", "--dry-run"];
    assert!(
        dap(&library, &args)
            .1
            .contains("A/X: remove this item with 2 files")
    );

    // A library that has nothing in common.
    let other = Library::new(MUSIC);
    album(&other, "x", "X", &[7]);
    configure(&other, "ipod", MP3, "");
    other.jeeves(&SYNC).unwrap();
    let from = ipod_of(&other).display().to_string();
    let args = [&DAP[..], &["--from", &from]].concat();
    let err = library.jeeves(&args).unwrap_err();
    assert!(err.contains("may be the wrong library"), "{err}");
}

/// What the middle one couldn't make isn't gone.
#[test]
fn a_middle_library_that_lacks_an_item() {
    let library = four(MP3);
    link(&library, "dap", "ipod", "", "");
    library.jeeves(&DAP).unwrap();
    let settings = library.read("../ipod/.jeeves/library.toml");
    let list = "../ipod/.jeeves/failed.toml";
    assert_eq!(failures(&library, "ipod"), "");
    // An error that is found before the review, one while converting, and one
    // of an item that could be anything.
    let lock = library.read("w/.jeeves/lock.toml");
    let (one, two) = ("z/5.flac", "y/3.flac");
    let good = [one, two].map(|p| fs::read(library.root.join(p)).unwrap());
    library.write(one, &good[1]);
    let mut bad = good[1].clone();
    let last = bad.len() - 100;
    bad[last] ^= 0xff;
    library.write(two, bad);
    for unknown in [false, true] {
        fs::remove_dir_all(ipod_of(&library)).unwrap();
        library.write("../ipod/.jeeves/library.toml", &settings);
        if unknown {
            fs::remove_file(library.root.join("w/.jeeves/lock.toml")).unwrap();
        }
        let (ok, _, err, _) = run(&library, &SYNC);
        assert!(!ok && !library.exists("../ipod/.jeeves/syncing"), "{err}");
        assert!(
            !library.exists("../ipod/A/Y") && !library.exists("../ipod/A/Z")
        );
        let before = media(&library, "dap");
        let state = snapshot(&ipod_of(&library));
        let (ok, out, err, _) = dap(&library, &DAP);
        assert!(ok, "{err}");
        assert_eq!(out, "no changes\n");
        assert!(media(&library, "dap") == before);
        assert!(snapshot(&ipod_of(&library)) == state);
        match unknown {
            false => {
                for (item, from) in [("Y", "y"), ("Z", "z")] {
                    let want = format!(
                        "kept, since {from} has an error, and some of the same \
                         content: A/{item}\n"
                    );
                    assert!(err.contains(&want), "{err}");
                }
            }
            true => assert!(err.contains("no items are removed"), "{err}"),
        }
        // It is passed on.
        assert_eq!(failures(&library, "ipod"), failures(&library, "dap"));
    }
    library.write("w/.jeeves/lock.toml", lock);
    library.write(one, &good[0]);
    library.write(two, &good[1]);
    library.jeeves(&SYNC).unwrap();
    assert_eq!(failures(&library, "ipod"), "");
    assert_eq!(follow(&library), [""; 0]);
    assert_eq!(failures(&library, "dap"), "");

    // A list that can't be read could hide something.
    library.write(list, "version = 1\nfailed = 1\n");
    assert!(refused(&library).contains("failed.toml is missing or damaged"));
    Server::new().type_into(&library, &SYNC[..3], "y\n");
    library.jeeves(&DAP).unwrap();
}

/// Whatever is left of a killed sync in the middle, nothing is lost here.
#[test]
fn an_interrupted_middle_library() {
    let library = four("");
    link(&library, "dap", "ipod", "", "");
    library.jeeves(&DAP).unwrap();
    let (ipod, dap_dir) =
        (ipod_of(&library), library.root.with_file_name("dap"));
    let (old, old_dap) = (
        library.root.with_file_name("old"),
        library.root.with_file_name("old2"),
    );
    copy_all(&dap_dir, &old_dap);
    let settings = library.read("../ipod/.jeeves/library.toml");
    let server = Server::new();
    let interrupted = "its own last sync was interrupted";
    // Once from nothing, and once with changes of every kind.
    for is_new in [true, false] {
        if is_new {
            copy_all(&ipod, &old);
            fs::remove_dir_all(&ipod).unwrap();
            library.write("../ipod/.jeeves/library.toml", &settings);
        } else {
            genre(&library, "x", "Jazz");
            name(&library, "y", "New");
            rm(&library, "z");
        }
        let start = library.root.with_file_name("start");
        copy_all(&ipod, &start);
        let mut stopped = 0;
        for at in 1.. {
            copy_all(&start, &ipod);
            copy_all(&old_dap, &dap_dir);
            let was_killed = kill(&library, at);
            if !was_killed {
                break;
            }
            if !library.exists("../ipod/.jeeves/syncing") {
                continue;
            }
            stopped += 1;
            // A run that finishes what it can, and then isn't approved.
            if at % 3 == 0 {
                server.type_into(&library, &SYNC[..3], "n\n");
            }
            if library.exists("../ipod/.jeeves/syncing") {
                let err = refused(&library);
                assert!(err.contains(interrupted), "{at}: {err}");
            }
            if at % 5 == 0 {
                library.jeeves(&SYNC).unwrap();
                let lost = library.jeeves(&DAP).unwrap();
                assert_eq!(lost.contains("remove"), !is_new, "{lost}");
                assert_eq!(library.jeeves(&DAP).unwrap(), "no changes\n");
            }
        }
        assert!(stopped > 20, "{stopped}");
        assert!(!library.exists("../ipod/.jeeves/syncing"));
        follow(&library);
        if is_new {
            copy_all(&old, &ipod);
        }
    }
}

#[test]
fn a_middle_library_that_is_being_synced() {
    let library = synced("");
    link(&library, "dap", "ipod", "", "");
    let lock = File::open(ipod_of(&library).join(".jeeves")).unwrap();
    lock.lock().unwrap();
    let err = refused(&library);
    assert!(err.contains("is being synced itself"), "{err}");
    drop(lock);

    // During the review it can be, which is noticed.
    let args = ["-C", "../dap", "sync"];
    let exe = env!("CARGO_BIN_EXE_jeeves");
    let script = format!(
        "printf '[item]\\ngenre = \"New\"\\n' > x/.jeeves/overrides.toml; \
         {exe} -C ../ipod sync --yes"
    );
    let out = Server::new().type_after(&library, &args, "y\n", &script);
    assert!(out.contains("A/X: changed since it was read"), "{out}");
    assert!(out.contains("synced 1 item"), "{out}");
    follow(&library);
}
