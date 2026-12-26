//! A synced library that loses items by itself, as on a failing disk, and a device
//! that is synced from it: `library` to `../ipod` to `../dap`.

mod common;

use std::fs;
use std::path::PathBuf;

use common::musicbrainz::Server;
use common::synced::*;
use common::{Library, snapshot};

const DAP: [&str; 4] = ["-C", "../dap", "sync", "--yes"];
const NOTES: &str = "../ipod/.jeeves/failed.toml";
const GONE: &str = "warning: its manifest is gone";
const UNSURE: &str = "failed.toml is missing or damaged";

/// Four albums, with a device that has all of them.
fn chain() -> Library {
    let library = four("");
    device(&library);
    library
}

fn device(library: &Library) {
    configure(library, "dap", "", "");
    let old = format!("\"{}\"", library.root.display());
    let new = format!("\"{}\"", ipod_of(library).display());
    replace(library, "../dap/.jeeves/library.toml", &old, &new);
    library.jeeves(&DAP).unwrap();
}

/// Deletes an album's manifest and its folder, so that nothing else tells.
fn lose(library: &Library, album: &str) {
    let ipod = ipod_of(library);
    let text = format!("path = \"A/{album}\"");
    let found = snapshot(&ipod.join(".jeeves/manifest"))
        .into_iter()
        .find(|(_, data)| String::from_utf8_lossy(data).contains(&text));
    fs::remove_file(found.unwrap().0).unwrap();
    fs::remove_dir_all(ipod.join("A").join(album)).unwrap();
}

/// Checks that the device can't be synced, and says why.
fn refused(library: &Library, problem: &str) {
    let before = media(library, "dap");
    for args in [&DAP[..], &["-C", "../dap", "status"]] {
        let err = library.jeeves(args).unwrap_err();
        assert!(err.contains(problem), "{err}");
        assert!(
            err.contains("run `jeeves sync` there first, without --yes"),
            "{err}"
        );
    }
    assert!(media(library, "dap") == before);
}

/// Checks that `sync --yes`, a dry run, and `status` of the middle one warn, as
/// often as they are run, and that the device stays refused. Returns the output
/// of the first one.
fn warns(library: &Library, warning: &str, problem: &str) -> String {
    let mut first = None;
    for args in [
        &SYNC[..],
        &SYNC[..],
        &["-C", "../ipod", "sync", "--dry-run"],
        &["-C", "../ipod", "status"],
    ] {
        let (_, out, err, _) = run(library, args);
        assert!(err.contains(warning), "{args:?}: {err}");
        first.get_or_insert(out);
        refused(library, problem);
    }
    first.unwrap()
}

/// Checks that nothing is lost any more, and returns what the device does.
fn settled(library: &Library) -> String {
    let (ok, out, err, _) = run(library, &SYNC);
    assert_eq!((ok, &out[..], &err[..]), (true, "no changes\n", ""));
    let (ok, _, err, _) = run(library, &["-C", "../ipod", "status"]);
    assert!(ok && err.is_empty(), "{err}");
    let out = library.jeeves(&DAP).unwrap();
    assert_eq!(library.jeeves(&DAP).unwrap(), "no changes\n");
    out
}

/// Answers the questions of `sync` in the middle one.
fn answer(library: &Library, answers: &str) -> String {
    Server::new().type_into(library, &SYNC[..3], answers)
}

#[test]
fn a_loss_while_a_disk_of_the_archive_is_away() {
    for has_notes in [false, true] {
        let library = four("");
        mv(&library, "z", "disk/z");
        library.jeeves(&SYNC).unwrap();
        device(&library);
        let away = library.root.with_file_name("away");
        let disk = library.root.join("disk/z");
        fs::rename(&disk, &away).unwrap();
        if has_notes {
            library.write("disk/z/notes.txt", "");
        }
        lose(&library, "Z");
        refused(&library, "the manifest of A/Z is gone");
        let out = warns(&library, GONE, "the manifest of A/Z is gone");
        assert_eq!(out, "no changes\n");
        // Other changes don't make it forget.
        genre(&library, "x", "Jazz");
        warns(&library, GONE, "the manifest of A/Z is gone");
        // Neither does a no, or just Enter.
        for no in ["n\n", "\n"] {
            let out = answer(&library, no);
            assert!(out.contains("Forget 1 lost item"), "{out}");
            refused(&library, "the manifest of A/Z is gone");
        }
        assert!(library.exists("../dap/A/Z/T5.flac"));

        let _ = fs::remove_dir_all(&disk);
        fs::rename(&away, &disk).unwrap();
        let (ok, out, err, _) = run(&library, &SYNC);
        assert!(ok && err.contains(GONE), "{err}");
        assert!(out.contains("synced 1 item"), "{out}");
        assert!(!settled(&library).contains("remove"));
        assert!(library.exists("../dap/A/Z/T5.flac"));
    }
}

#[test]
fn a_loss_that_is_confirmed() {
    let library = chain();
    rm(&library, "z");
    lose(&library, "Z");
    warns(&library, GONE, "the manifest of A/Z is gone");
    // It counts whatever happens to the other changes.
    genre(&library, "x", "Jazz");
    let out = answer(&library, "y\nn\n");
    assert!(out.contains("nothing was changed"), "{out}");
    let out = library.jeeves(&DAP).unwrap();
    assert!(out.contains("A/Z: remove this item"), "{out}");
    library.jeeves(&SYNC).unwrap();
    assert!(!settled(&library).contains("remove"));
    assert!(!library.exists("../dap/A/Z"));
    assert!(library.exists("../dap/A/W/T6.flac"));
}

/// What a new manifest has to be to count as the lost one.
#[test]
fn a_lost_item_that_changed_since() {
    let library = chain();
    // The one that is made again has another folder and name, and the other has
    // the lost one's.
    lose(&library, "X");
    mv(&library, "x", "x2");
    name(&library, "x2", "New");
    album(&library, "x", "X", &[7]);
    library.jeeves(&SYNC).unwrap();
    let out = settled(&library);
    assert!(!out.contains("remove"), "{out}");
    assert!(library.exists("../dap/A/New/T1.flac"));

    // Another one in its folder isn't it.
    lose(&library, "Z");
    rm(&library, "z");
    album(&library, "z", "Z", &[8]);
    let out = warns(&library, GONE, "the manifest of A/Z is gone");
    assert!(out.contains("synced 1 item"), "{out}");
    let out = answer(&library, "y\n");
    assert!(out.contains("no changes"), "{out}");
    settled(&library);

    // Only one of two duplicates is made again.
    album(&library, "z1", "Z1", &[8]);
    library.jeeves(&SYNC).unwrap();
    library.jeeves(&DAP).unwrap();
    lose(&library, "Z");
    lose(&library, "Z1");
    let away = library.root.with_file_name("away");
    fs::rename(library.root.join("z"), &away).unwrap();
    warns(&library, GONE, "the manifest of A/Z is gone");
    fs::rename(&away, library.root.join("z")).unwrap();
    library.jeeves(&SYNC).unwrap();
    assert_eq!(settled(&library), "no changes\n");
}

#[test]
fn all_manifests_are_lost() {
    let library = chain();
    let problem = "4 of its manifests are gone, such as that of A/";
    fs::remove_dir_all(ipod_of(&library).join(".jeeves/manifest")).unwrap();
    // Their folders are in the way at first.
    let (ok, _, err, _) = run(&library, &SYNC);
    assert_eq!((ok, err.matches(GONE).count()), (false, 4), "{err}");
    assert_eq!(err.matches("is in the way").count(), 4, "{err}");
    refused(&library, problem);
    fs::remove_dir_all(ipod_of(&library).join("A")).unwrap();
    rm(&library, "z");
    let out = warns(&library, GONE, "the manifest of A/Z is gone");
    assert!(out.contains("synced 3 items"), "{out}");
    answer(&library, "y\n");
    assert!(settled(&library).contains("removed 1 item"));
}

#[test]
fn notes_that_are_lost_too() {
    let library = chain();
    rm(&library, "z");
    let notes = library.read(NOTES);
    let cut = notes.rfind("[[item]]").unwrap();
    let all = [None, Some("?"), Some(""), Some(&notes[..cut])];
    for (i, text) in all.into_iter().enumerate() {
        match text {
            Some(text) => library.write(NOTES, text),
            None => fs::remove_file(library.root.join(NOTES)).unwrap(),
        }
        if library.exists("../ipod/A/Z") {
            lose(&library, "Z");
        }
        warns(&library, UNSURE, UNSURE);
        // Also if there is something else to do.
        genre(&library, "x", &format!("G{i}"));
        warns(&library, UNSURE, UNSURE);
        let out = answer(&library, "n\n");
        assert!(out.contains("Go on as if no items were lost"), "{out}");
        refused(&library, UNSURE);
        let gone = library.exists("../dap/A/Z");
        answer(&library, "y\n");
        assert_eq!(settled(&library).contains("removed 1 item"), gone);
    }
    assert!(library.exists("../dap/A/W/T6.flac"));
}

/// Wherever a run stops that removes, moves, updates, and adds items, that is no
/// loss, but a manifest that goes missing then is one.
#[test]
fn losses_around_a_crash() {
    let library = chain();
    genre(&library, "x", "Jazz");
    name(&library, "y", "New");
    rm(&library, "z");
    album(&library, "v", "V", &[7]);
    let dirs = ["ipod", "dap"].map(|dir| library.root.with_file_name(dir));
    let olds = ["o1", "o2"].map(|dir| library.root.with_file_name(dir));
    let away = library.root.with_file_name("away");
    let restore = |from: &[PathBuf; 2], to: &[PathBuf; 2]| {
        for (from, to) in from.iter().zip(to) {
            copy_all(from, to);
        }
    };
    restore(&dirs, &olds);
    let (mut last, mut stops) = (0, 0);
    for at in 1.. {
        restore(&olds, &dirs);
        if !kill(&library, at) {
            break;
        }
        stops += 1;
        // The new notes are there, and the run still counts as interrupted.
        let marked = library.exists("../ipod/.jeeves/syncing");
        if marked && library.read(NOTES).contains("path = \"A/V\"") {
            last += 1;
        }
        let status = ["-C", "../ipod", "status"];
        let (_, _, err, _) = run(&library, &status);
        assert!(!err.contains("is gone"), "{at}: {err}");

        // One that the run had nothing to do with, or the last one it made.
        let album = match library.exists("../ipod/A/V/T7.flac") && at % 2 == 0 {
            true => "V",
            false => "W",
        };
        let folder = library.root.join(album.to_lowercase());
        let is_noted =
            album == "W" || library.read(NOTES).contains("path = \"A/V\"");
        lose(&library, album);
        fs::rename(&folder, &away).unwrap();
        // A new one doesn't get its number.
        common::synced::album(&library, "u", "U", &[8]);
        for _ in 0..2 {
            let (ok, _, err, _) = run(&library, &SYNC);
            assert!(ok, "{at}: {err}");
            assert_eq!(err.contains(GONE), is_noted, "{at}: {err}");
            assert_eq!(err.matches(GONE).count(), usize::from(is_noted));
            if is_noted {
                let problem = format!("the manifest of A/{album} is gone");
                refused(&library, &problem);
            }
        }
        rm(&library, "u");
        fs::rename(&away, &folder).unwrap();
        library.jeeves(&SYNC).unwrap();
        settled(&library);
        assert!(library.exists("../dap/A/W/T6.flac"), "{at}");
        assert!(library.exists("../dap/A/V/T7.flac"), "{at}");
        assert!(!library.exists("../dap/A/Z"), "{at}");
    }
    assert!(stops > 20 && last > 0, "{stops} {last}");
}

/// The number of a lost item stays taken while a run is interrupted.
#[test]
fn a_new_item_while_one_is_lost() {
    let library = chain();
    let dir = ipod_of(&library).join(".jeeves/manifest");
    let text =
        String::from_utf8(fs::read(dir.join("4.toml")).unwrap()).unwrap();
    let line = text.lines().find(|line| line.starts_with("path")).unwrap();
    let album = line.split('"').nth(1).unwrap().strip_prefix("A/").unwrap();
    lose(&library, album);
    rm(&library, &album.to_lowercase());
    common::synced::album(&library, "v", "V", &[7]);
    let (ipod, old) = (ipod_of(&library), library.root.with_file_name("old"));
    copy_all(&ipod, &old);
    let problem = format!("the manifest of A/{album} is gone");
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(&library, at) {
            break;
        }
        library.jeeves(&SYNC).unwrap();
        refused(&library, &problem);
    }
    refused(&library, &problem);
}
