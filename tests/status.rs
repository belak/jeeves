//! `status` in a synced library.

mod common;

use std::fs::{self, File};

use common::synced::*;
use common::{Library, everything, jpeg};

/// Runs `status` in the synced library, which must not write anything. Returns
/// whether it worked, its output, and its errors.
fn status(library: &Library, args: &[&str]) -> (bool, String, String) {
    let before = everything(library);
    let args = [&["-C", "../ipod", "status"], args].concat();
    let mut command = library.command(&args);
    let out = command.output().unwrap();
    assert!(everything(library) == before, "status wrote something");
    (
        out.status.success(),
        String::from_utf8(out.stdout).unwrap(),
        String::from_utf8(out.stderr).unwrap(),
    )
}

fn text(all: (bool, &str, &str)) -> (bool, String, String) {
    (all.0, all.1.to_owned(), all.2.to_owned())
}

#[test]
fn says_what_sync_would_do() {
    let library = four(MP3);
    assert_eq!(status(&library, &[]), text((true, "4 items\n", "")));

    genre(&library, "x", "Jazz");
    name(&library, "y", "New");
    rm(&library, "z");
    album(&library, "v", "V", &[4]);
    library.write("../ipod/A/X/T1.mp3", "mine");
    library.write("../ipod/A/Z/mine.txt", "mine");
    let want = "A/Z: remove this item with 1 file\n\
                A/X: undo changes made here (1 edited): convert 1 file to \
                mp3-v9, change tags of 1 file\n\
                A/V: copy 1 file\n\
                A/Y: move to A/New\n";
    let warning = "warning: the folder A/Z stays, since other files are in it: \
                   mine.txt\n";
    let all = format!("{want}5 items, 4 out of date\n");
    assert_eq!(status(&library, &[]), text((true, &all, warning)));
    let (_, out, _, _) = run(&library, &["-C", "../ipod", "sync", "--dry-run"]);
    let mut review = review(&out);
    review.retain(|line| !line.starts_with("  "));
    assert_eq!(review.join("\n") + "\n", want);

    // Only what is in a folder, or the item that the folder is in.
    fs::create_dir(ipod_of(&library).join("A/Y/scans")).unwrap();
    let want = "A/Y: move to A/New\n1 item, 1 out of date\n";
    for path in ["A/Y", "A/Y/scans"] {
        assert_eq!(status(&library, &[path]), text((true, want, "")));
    }
    let want = "1 item\n";
    assert_eq!(status(&library, &["A/W"]), text((true, want, "")));
    let (ok, _, err) = status(&library, &["A", "../library"]);
    assert!(!ok && err.contains("not in the library"), "{err}");

    // Neither needs the program that converts.
    let mut command = library.command(&["-C", "../ipod", "status", "A/X"]);
    command.env("PATH", "/nonexistent");
    let out = command.output().unwrap();
    assert!(out.status.success(), "{out:?}");

    library.jeeves(&SYNC).unwrap();
    assert_eq!(status(&library, &[]), text((true, "4 items\n", "")));
}

#[test]
fn errors_and_kept_items() {
    let library = four("");
    fs::remove_file(library.root.join("x/1.flac")).unwrap();
    fs::remove_file(library.root.join("z/.jeeves/lock.toml")).unwrap();
    fs::remove_dir(library.root.join("z/.jeeves")).unwrap();
    let notes = library.read("../ipod/.jeeves/failed.toml");
    let (ok, out, err) = status(&library, &[]);
    assert!(!ok);
    assert_eq!(out, "4 items, 1 error\n");
    assert_eq!(library.read("../ipod/.jeeves/failed.toml"), notes);
    assert!(err.contains("files don't match the lockfile: x"), "{err}");
    assert!(err.contains("isn't an item any more: A/Z"), "{err}");
    assert_eq!(status(&library, &["A/Y"]), text((true, "1 item\n", "")));
    assert!(!status(&library, &["A/X"]).0);
    let (ok, _, err) = status(&library, &["A/Z"]);
    assert!(
        ok && err.contains("A/Z") && !err.contains("lockfile"),
        "{err}"
    );
}

/// The user can't name a path for these.
#[test]
fn errors_of_items_that_are_not_here_yet() {
    let library = four("");
    // One that is in the way, and one whose folder is known from its source.
    album(&library, "v", "V", &[7]);
    library.write("../ipod/A/V/mine.txt", "mine");
    let (ok, out, err) = status(&library, &["A/Y"]);
    assert!(!ok);
    assert_eq!(out, "1 item, 1 error\n");
    assert!(err.starts_with("error: A/V: is in the way"), "{err}");
    fs::remove_file(library.root.join("v/7.flac")).unwrap();
    let (ok, out, err) = status(&library, &["A/Y"]);
    assert!(!ok);
    assert_eq!(out, "1 item, 1 error\n");
    assert!(err.contains("files don't match the lockfile: v"), "{err}");
    rm(&library, "v");

    // Those of others that are here aren't, whatever is wrong with them.
    genre(&library, "x", "Jazz");
    let file = ipod_of(&library).join("A/X/T1.flac");
    fs::remove_file(&file).unwrap();
    fs::create_dir(&file).unwrap();
    assert_eq!(status(&library, &["A/Y"]), text((true, "1 item\n", "")));
    let (ok, _, err) = status(&library, &["A/X"]);
    assert!(!ok && err.contains("not a regular file"), "{err}");
}

#[test]
fn interrupted_runs() {
    let library = four("");
    let (ipod, old) = (ipod_of(&library), library.root.with_file_name("old"));
    copy_all(&ipod, &old);
    genre(&library, "x", "Jazz");
    name(&library, "y", "New");
    rm(&library, "z");
    let away = library.root.with_file_name("away");
    let (mut updates, mut moves, mut unsaid) = (0, 0, 0);
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(&library, at) {
            break;
        }
        let pending = ipod.join(".jeeves/pending");
        let marked = ipod.join(".jeeves/syncing").exists();
        let is_moving = pending.join("moves/moves.toml").exists();
        let is_changing = ["1", "2", "3", "4"]
            .iter()
            .any(|id| pending.join(id).join("manifest.toml").exists());
        for is_there in [true, false] {
            if !is_there {
                fs::rename(&library.root, &away).unwrap();
                fs::create_dir(&library.root).unwrap();
            }
            let (ok, _, err) = status(&library, &[]);
            if !is_there {
                fs::remove_dir(&library.root).unwrap();
                fs::rename(&away, &library.root).unwrap();
            }
            assert!(ok, "{at}: {err}");
            let said = err.contains("the last `sync` here was interrupted");
            assert_eq!(said, marked, "{at}: {err}");
            let said = err.contains("interrupted while changing it");
            assert_eq!(said, is_moving || is_changing, "{at}: {err}");
        }
        moves += u32::from(is_moving);
        updates += u32::from(is_changing);
        unsaid += u32::from(!marked);
    }
    assert!(
        updates > 3 && moves > 3 && unsaid < 9,
        "{updates} {moves} {unsaid}"
    );
}

#[test]
fn without_the_source() {
    let library = synced("");
    library.jeeves(&SYNC).unwrap();
    library.write("../ipod/A/X/T1.flac", "mine");
    fs::remove_file(ipod_of(&library).join("A/X/T2.flac")).unwrap();
    library.write("../ipod/A/X/cover.jpg", jpeg(9, 9, 9));
    // Only touched.
    let same = fs::read(ipod_of(&library).join("A/Y/T5.flac")).unwrap();
    library.write("../ipod/A/Y/T5.flac", same);
    let away = library.root.with_file_name("away");
    fs::rename(&library.root, &away).unwrap();
    fs::create_dir(&library.root).unwrap();
    let warning = format!(
        "warning: only checked for changes made here, since this can't be \
         compared with the library it is from: {}\n",
        library.root.display()
    );
    let want = "A/X: changes made here (2 edited, 1 deleted)\n  \
                edited here: T1.flac\n  edited here: cover.jpg\n  \
                deleted here: T2.flac\n2 items, 1 out of date\n";
    assert_eq!(status(&library, &[]), text((true, want, &warning)));
    assert_eq!(
        status(&library, &["A/Y"]),
        text((true, "1 item\n", &warning))
    );

    // What `sync` would refuse is an error.
    fs::remove_file(ipod_of(&library).join("A/Y/T5.flac")).unwrap();
    fs::create_dir(ipod_of(&library).join("A/Y/T5.flac")).unwrap();
    let (ok, out, err) = status(&library, &[]);
    assert!(!ok);
    assert!(out.ends_with("2 items, 1 out of date, 1 error\n"), "{out}");
    assert!(err.contains("not a regular file"), "{err}");

    // The source is there, but can't be used.
    library.write(".jeeves/library.toml", "?");
    let (ok, out, err) = status(&library, &["A/X"]);
    assert!(!ok);
    assert!(
        out.contains("changes made here (2 edited, 1 deleted)"),
        "{out}"
    );
    assert!(err.contains("library.toml"), "{err}");
}

#[test]
fn while_sync_runs() {
    let library = synced("");
    let lock = File::open(ipod_of(&library).join(".jeeves")).unwrap();
    lock.lock().unwrap();
    let (ok, out, err) = status(&library, &[]);
    assert!(!ok && out.is_empty());
    assert!(err.contains("`sync` is running here"), "{err}");
    lock.unlock().unwrap();
    // One that only reads doesn't matter.
    lock.lock_shared().unwrap();
    assert!(status(&library, &[]).0);
}

/// `status` and `fix` of an ordinary library name folders without a lockfile.
#[test]
fn folders_without_a_lockfile() {
    let library = synced("");
    library.jeeves(&["fix", "--yes"]).unwrap();
    fs::create_dir_all(library.root.join("lost/.jeeves")).unwrap();
    library.write("other/.jeeves/library.toml", "");
    let want = "warning: left out, since its .jeeves folder has no lock.toml: \
                lost\n";
    for command in ["status", "fix"] {
        for (dir, want) in [(".", want), ("lost", want), ("A", "")] {
            let out = library.command(&[command, dir]).output().unwrap();
            assert!(out.status.success(), "{out:?}");
            assert_eq!(String::from_utf8(out.stderr).unwrap(), want);
        }
    }
}
