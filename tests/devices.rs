//! Synced libraries on SD cards and such, whose filesystems know less, and
//! which can be full or unplugged.

mod common;

use std::collections::BTreeMap;
use std::fs::{self, File, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::thread;
use std::time::{Duration, Instant, UNIX_EPOCH};

use common::musicbrainz::Server;
use common::synced::*;
use common::{Library, MUSIC, everything, image, snapshot};

/// Changes the times of all copies, given in nanoseconds.
fn change_times(library: &Library, dir: &str, change: impl Fn(u128) -> u128) {
    let root = library.root.with_file_name(dir);
    for path in snapshot(&root).into_keys() {
        if path.starts_with(root.join(".jeeves")) {
            continue;
        }
        let file = File::options().write(true).open(&path).unwrap();
        let time = file.metadata().unwrap().modified().unwrap();
        let time = time.duration_since(UNIX_EPOCH).unwrap().as_nanos();
        let time = Duration::from_nanos(change(time).try_into().unwrap());
        file.set_modified(UNIX_EPOCH + time).unwrap();
    }
}

/// As FAT and exFAT have them.
const STEPS: [u128; 2] = [2_000_000_000, 10_000_000];

/// The manifests as they are.
fn records(library: &Library, dir: &str) -> BTreeMap<PathBuf, Vec<u8>> {
    snapshot(&library.root.join("..").join(dir).join(".jeeves/manifest"))
}

/// Runs a sync that can't read any FLAC, with all libraries on FAT. Returns its
/// output and errors.
fn unread(library: &Library, dir: &str) -> (String, String) {
    unread_on(library, dir, "")
}

/// The same with only this folder on FAT.
fn unread_on(library: &Library, dir: &str, fat: &str) -> (String, String) {
    let args = ["-C", &format!("../{dir}"), "sync", "--yes"];
    let mut command = library.command(&args);
    command.env("JEEVES_FAT", library.root.with_file_name(fat));
    let out = command.env("PATH", "/nonexistent").output().unwrap();
    let text = |bytes| String::from_utf8(bytes).unwrap();
    (text(out.stdout), text(out.stderr))
}

const NOTHING: (&str, &str) = ("no changes\n", "");

fn assert_nothing((out, err): (String, String)) {
    assert_eq!((&out[..], &err[..]), NOTHING);
}

#[test]
fn rounded_times_arent_edits() {
    let library = synced("");
    let before = records(&library, "ipod");
    for step in STEPS.into_iter().rev() {
        change_times(&library, "ipod", |time| time - time % step);
        assert_nothing(unread_on(&library, "ipod", "ipod"));
        assert!(records(&library, "ipod") == before);
    }
    // Nothing else rounds them, so it has to look. The source's filesystem
    // doesn't matter.
    let (_, err) = unread_on(&library, "ipod", "library");
    assert!(err.contains("`flac`"), "{err}");
    library.jeeves(&SYNC).unwrap();
    assert!(records(&library, "ipod") != before);
}

#[test]
fn shifted_times_are_read_once() {
    let library = synced("");
    let before = records(&library, "ipod");
    let hour = 3_600_000_000_000;
    change_times(&library, "ipod", |time| time - time % STEPS[0] + hour);
    // It can't tell without reading them.
    let (_, err) = unread(&library, "ipod");
    assert!(err.contains("`flac`"), "{err}");
    assert_eq!(library.jeeves(&SYNC).unwrap(), "no changes\n");
    assert!(records(&library, "ipod") != before);
    assert_nothing(unread(&library, "ipod"));
}

#[test]
fn a_middle_library_can_be_on_fat() {
    let library = synced("");
    configure(&library, "dap", "", "");
    let old = format!("\"{}\"", library.root.display());
    let ipod = ipod_of(&library);
    let new = format!("\"{}\"", ipod.display());
    replace(&library, "../dap/.jeeves/library.toml", &old, &new);
    for step in STEPS.into_iter().rev() {
        change_times(&library, "ipod", |time| time - time % step);
        let _ = fs::remove_dir_all(library.root.join("../dap/A"));
        let (_, err) = unread_on(&library, "dap", "dap");
        assert!(err.contains("so run `jeeves sync` there first"), "{err}");
        let mut command = library.command(&["-C", "../dap", "sync", "--yes"]);
        let out = command.env("JEEVES_FAT", &ipod).output().unwrap();
        assert!(out.status.success(), "{out:?}");
        assert_eq!(media(&library, "dap").len(), 5);
        assert_nothing(unread_on(&library, "dap", "ipod"));
    }
    // A shift needs one run there first, as the error says.
    change_times(&library, "ipod", |time| time + 3_600_000_000_000);
    let (_, err) = unread(&library, "dap");
    assert!(err.contains("so run `jeeves sync` there first"), "{err}");
    library.jeeves(&SYNC).unwrap();
    assert_nothing(unread(&library, "dap"));
}

/// Without inodes, change times, or exact times, everything still works.
#[test]
fn fat_can_do_it_all() {
    let library = four("");
    let base = library.root.parent().unwrap().to_owned();
    let sync = || {
        let mut command = library.command(&SYNC);
        let out = command.env("JEEVES_FAT", &base).output().unwrap();
        let text = |bytes| String::from_utf8(bytes).unwrap();
        let (out, err) = (text(out.stdout), text(out.stderr));
        assert_eq!(err, "", "{out}");
        out
    };
    assert_eq!(sync(), "no changes\n");
    genre(&library, "x", "G");
    name(&library, "y", "YY");
    rm(&library, "z");
    album(&library, "v", "V", &[7]);
    let out = sync();
    assert!(out.ends_with("removed 1 item\nsynced 3 items\n"), "{out}");
    assert_eq!(sync(), "no changes\n");
    // Those that were written have the times that are left after mounting it.
    let written = records(&library, "ipod").into_values().filter(|text| {
        let text = String::from_utf8_lossy(text);
        let mut names = ["album = \"X\"\n", "album = \"V\"\n"].iter();
        names.any(|name| text.contains(name)) && {
            let times = text.lines().filter(|l| l.starts_with("modified = "));
            times.into_iter().all(|line| line.ends_with(", 0]"))
        }
    });
    assert_eq!(written.count(), 2);
    assert_same_as_new(&library, &[]);
}

#[test]
fn junk_isnt_the_users() {
    let library = four("");
    let junk = |dir: &str| {
        for name in [".DS_Store", "._T1.flac", "Thumbs.db", "desktop.ini"] {
            library.write(&format!("../ipod/{dir}/{name}"), "junk");
        }
    };
    // In the folder of an item that is removed, one that moves, and one that
    // stays, and in place of a new one.
    for dir in ["A/X", "A/Y", "A/Z", "A/V"] {
        junk(dir);
    }
    rm(&library, "x");
    library.write(
        "y/.jeeves/overrides.toml",
        "[names]\nalbumartist = \"B\"\nalbum = \"Y\"\n",
    );
    album(&library, "v", "V", &[7]);
    let out = library.jeeves(&SYNC).unwrap();
    assert!(out.ends_with("removed 1 item\nsynced 2 items\n"), "{out}");
    assert_eq!(names(&library, "../ipod/A"), ["V", "W", "Z"]);
    assert_eq!(names(&library, "../ipod/A/V"), ["T7.flac"]);
    // It goes along with the folder.
    assert_eq!(names(&library, "../ipod/B/Y").len(), 6);
    assert_eq!(names(&library, "../ipod/A/Z").len(), 5);
    assert_nothing(unread(&library, "ipod"));

    // With a file of the user, all of it stays.
    library.write("../ipod/A/Z/notes.txt", "mine");
    rm(&library, "z");
    let (ok, _, err, _) = run(&library, &SYNC);
    assert!(ok);
    assert_eq!(
        err,
        "warning: the folder A/Z stays, since other files are in it: \
         notes.txt\n"
    );
    assert_eq!(names(&library, "../ipod/A/Z").len(), 5);

    // The folders above are the same.
    for dir in ["A/V", "A/W", "A"] {
        junk(dir);
    }
    fs::remove_dir_all(library.root.join("../ipod/A/Z")).unwrap();
    for folder in ["v", "w"] {
        let text = "[names]\nalbumartist = \"C\"\n";
        library.write(&format!("{folder}/.jeeves/overrides.toml"), text);
    }
    library.jeeves(&SYNC).unwrap();
    assert_eq!(names(&library, "../ipod"), ["B", "C"]);
}

/// `fix` has the same rule.
#[test]
fn fix_removes_folders_with_junk() {
    let library = Library::new(MUSIC);
    album(&library, "old/x", "X", &[1]);
    library.write("old/.DS_Store", "junk");
    library.jeeves(&["fix", "--yes"]).unwrap();
    assert!(library.exists("A/X") && !library.exists("old"));
}

/// Runs a sync that has to stop, and returns its only error.
fn stops(library: &Library, env: &[(&str, &str)]) -> String {
    let mut command = library.command(&SYNC);
    let out = command.envs(env.iter().copied()).output().unwrap();
    assert_eq!(out.status.code(), Some(1), "{out:?}");
    let err = String::from_utf8(out.stderr).unwrap();
    let lines = err.lines().filter(|line| line.starts_with("error: "));
    assert_eq!(lines.count(), 1, "{err}");
    err
}

/// What a run needs all kinds of steps for.
fn change_all(library: &Library) {
    genre(library, "x", "G");
    name(library, "y", "YY");
    rm(library, "z");
    for n in 1..6 {
        album(library, &format!("n{n}"), &format!("N{n}"), &[10 + n]);
    }
}

#[test]
fn a_full_or_missing_disk_stops_everything() {
    let library = four("");
    change_all(&library);
    let ipod = ipod_of(&library);
    let saved = library.root.with_file_name("saved");
    copy_all(&ipod, &saved);
    for (code, problem) in [
        ("28", "the disk is full, so `sync` stopped"),
        (
            "5",
            "can't be written to any more, as when its disk is unplugged",
        ),
    ] {
        let mut stopped = 0;
        for at in 1.. {
            copy_all(&saved, &ipod);
            let fail = format!("{at}:{code}");
            let mut command = library.command(&SYNC);
            let out = command.env("JEEVES_FAIL_AT", &fail).output().unwrap();
            let err = String::from_utf8(out.stderr).unwrap();
            if out.status.success() {
                break;
            }
            stopped += 1;
            assert_eq!(err.lines().count(), 1, "{at}: {err}");
            assert!(err.contains(problem), "{at}: {err}");
            // What was finished isn't done again, and the rest is.
            let out = library.jeeves(&SYNC).unwrap();
            assert!(!out.contains("undo changes"), "{at}: {out}");
            // Comparing with a new library each time takes long.
            if at % 7 == 0 {
                assert_same_as_new(&library, &[]);
            }
            assert_nothing(unread(&library, "ipod"));
            assert!(!library.exists("../ipod/.jeeves/syncing"));
        }
        assert!(stopped > 20, "{stopped}");
    }
}

/// Puts a `lame` first on the PATH that does something else.
fn other_lame(library: &Library, script: &str) -> String {
    let path = counting(library);
    let text = library.read("../bin/lame");
    let text = text.replacen("exec ", &format!("{script}\nexec "), 1);
    library.write("../bin/lame", text);
    let lame = library.root.join("../bin/lame");
    fs::set_permissions(lame, Permissions::from_mode(0o755)).unwrap();
    path
}

/// Waits until a path exists, but not forever.
fn wait_for(path: &Path) {
    let start = Instant::now();
    while !path.exists() {
        let waited = start.elapsed();
        assert!(waited < Duration::from_secs(60), "no {}", path.display());
        thread::sleep(Duration::from_millis(10));
    }
}

#[test]
fn an_unplugged_disk_is_one_error() {
    for (which, problem) in [
        ("ipod", "can't be written to any more"),
        ("library", "isn't there any more"),
    ] {
        let library = Library::new(MUSIC);
        for n in 1..9 {
            album(&library, &format!("{n}"), &format!("N{n}"), &[10 + n]);
        }
        configure(&library, "ipod", MP3, "");
        let base = library.root.parent().unwrap().to_owned();
        let dir = base.join(which).display().to_string();
        // The folder that it was mounted at stays. Only one encoder does this,
        // in the background, since Jeeves can kill one that takes long.
        let script = format!(
            "[ \"$1\" = --version ] || {{ if mkdir '{dir}.swap'; then \
             {{ mv '{dir}' '{dir}.gone' && mkdir '{dir}' && \
             mkdir '{dir}.swapped'; }} & fi; \
             until [ -d '{dir}.swapped' ]; do sleep 0.05; done; \
             exit 1; }} 2>/dev/null"
        );
        let path = other_lame(&library, &script);
        let mut command = library.command(&["-C", "ipod", "sync", "--yes"]);
        command.current_dir(&base).env("PATH", path);
        let out = command.output().unwrap();
        wait_for(&base.join(format!("{which}.swapped")));
        let err = String::from_utf8(out.stderr).unwrap();
        assert_eq!(err.lines().count(), 1, "{err}");
        assert!(err.contains(problem), "{err}");
        // Nothing is written to that folder.
        assert_eq!(fs::read_dir(&dir).unwrap().count(), 0);
        fs::remove_dir(&dir).unwrap();
        fs::rename(format!("{dir}.gone"), &dir).unwrap();
        sync(&library, &[]);
    }
}

#[test]
fn space_is_checked_before_asking() {
    let library = Library::new(MUSIC);
    configure(&library, "ipod", "", "");
    for n in 1..6 {
        album(&library, &format!("n{n}"), &format!("N{n}"), &[10 + n]);
    }
    let before = everything(&library);
    let err = stops(&library, &[("JEEVES_FREE", "1000")]);
    assert!(
        err.contains("doesn't have enough space for this, so nothing was"),
        "{err}"
    );
    assert!(everything(&library) == before);

    // A device that is almost full can still be updated, one item at a time,
    // and what is removed counts.
    library.jeeves(&SYNC).unwrap();
    let mut largest = 0;
    for n in 1..6 {
        genre(&library, &format!("n{n}"), "G");
        let path = library.root.join(format!("../ipod/A/N{n}/T1{n}.flac"));
        largest = largest.max(fs::metadata(path).unwrap().len());
    }
    let run = |free: u64| {
        let mut command = library.command(&SYNC);
        let out = command.env("JEEVES_FREE", free.to_string()).output();
        out.unwrap()
    };
    assert_eq!(run(100).status.code(), Some(1));
    let out = run(largest);
    assert!(out.status.success() && out.stderr.is_empty(), "{out:?}");
    // Only the audio is certain, since tags and pictures can get smaller.
    for n in 1..6 {
        genre(&library, &format!("n{n}"), "H");
    }
    let out = run(largest - 1000);
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(err.starts_with("warning: the disk may not"), "{err}");

    rm(&library, "n1");
    album(&library, "m", "M", &[16]);
    let out = run(4000);
    assert!(out.status.success() && out.stderr.is_empty(), "{out:?}");
}

/// How large converted files get is only known afterwards.
#[test]
fn an_estimate_only_warns() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[1, 2, 3]);
    configure(&library, "ipod", MP3, "");
    let dry = ["-C", "../ipod", "sync", "--dry-run"];
    let run = |free: &str| {
        let mut command = library.command(&dry);
        let out = command.env("JEEVES_FREE", free).output().unwrap();
        (out.status.success(), String::from_utf8(out.stderr).unwrap())
    };
    assert_eq!(run("1000000"), (true, String::new()));
    let (ok, err) = run("3000");
    assert!(ok && err.starts_with("warning: the disk may not"), "{err}");
    let (ok, err) = run("100");
    assert!(!ok && err.starts_with("error: "), "{err}");
}

/// Covers don't count for what is certain, since they can get smaller.
#[test]
fn large_covers_dont_refuse_a_run() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[1, 2]);
    let cover = image(900, 900, 1, image::ImageFormat::Png);
    library.write("x/cover.png", &cover);
    library.jeeves(&["fix", "--yes"]).unwrap();
    configure(&library, "ipod", "", "cover_size = 64");
    let size = |dir: &str| -> u64 {
        media(&library, dir)
            .values()
            .map(|data| data.len() as u64)
            .sum()
    };
    let before = size("library");
    let run = |free: u64| {
        let mut command = library.command(&SYNC);
        let out = command.env("JEEVES_FREE", free.to_string()).output();
        let out = out.unwrap();
        (out.status.success(), String::from_utf8(out.stderr).unwrap())
    };
    let (ok, err) = run(100);
    assert!(!ok && err.contains("doesn't have enough space"), "{err}");
    // Under half of what is read.
    let free = before * 2 / 5;
    let (ok, err) = run(free);
    assert!(ok && err.starts_with("warning: the disk may not"), "{err}");
    assert!(size("ipod") < free, "{} {free}", size("ipod"));
}

#[test]
fn unknown_space_doesnt_stop_anything() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[1]);
    configure(&library, "ipod", "", "");
    let mut command = library.command(&SYNC);
    let out = command.env("JEEVES_FREE", "unknown").output().unwrap();
    assert!(out.status.success() && out.stderr.is_empty(), "{out:?}");
    let out = String::from_utf8(out.stdout).unwrap();
    assert!(!out.contains("space"), "{out}");
}

/// Its folders can still be listed then, as when only the system remembers them.
#[test]
fn a_source_that_cant_be_read_any_more() {
    let library = four("");
    let ipod = ipod_of(&library);
    let settings = library.root.join(".jeeves/library.toml");
    let mode = |mode| {
        fs::set_permissions(&settings, Permissions::from_mode(mode)).unwrap();
    };
    let gone = "isn't there any more, or can't be read";
    // With a removal, and with only new items that change in the meantime.
    for removes in [true, false] {
        match removes {
            true => rm(&library, "z"),
            false => {
                for n in 7..10 {
                    album(&library, &format!("v{n}"), &format!("V{n}"), &[n]);
                }
            }
        }
        let before = snapshot(&ipod);
        let script = match removes {
            true => "chmod 0 .jeeves/library.toml",
            false => {
                "chmod 0 .jeeves/library.toml; \
                 for n in 7 8 9; do rm v$n/$n.flac; done"
            }
        };
        let out = Server::new().type_after(&library, &SYNC[..3], "y\n", script);
        mode(0o644);
        if removes {
            assert!(out.contains("remove this item"), "{out}");
            assert_eq!(out.matches("error: ").count(), 1, "{out}");
            assert!(out.contains(gone), "{out}");
            assert!(snapshot(&ipod) == before, "{out}");
            library.jeeves(&SYNC).unwrap();
        } else {
            // It was found out while making them.
            assert_eq!(out.matches("error: ").count(), 1, "{out}");
            assert!(out.contains(gone), "{out}");
            assert_eq!(names(&library, "../ipod/A"), ["W", "X", "Y"]);
        }
    }
}

/// One bad file is an error of its item, and only if it is needed.
#[test]
fn a_bad_file_doesnt_mean_that_the_source_is_gone() {
    let run = |library: &Library, args: &[&str], bad: &str| {
        let mut command = library.command(args);
        let out = command.env("JEEVES_BAD", bad).output().unwrap();
        let text = |data| String::from_utf8(data).unwrap();
        (out.status.success(), text(out.stdout), text(out.stderr))
    };
    let library = four("");
    configure(&library, "dap", "", "");
    let from = format!("\"{}\"", library.root.display());
    let to = format!("\"{}\"", ipod_of(&library).display());
    replace(&library, "../dap/.jeeves/library.toml", &from, &to);
    let dap = ["-C", "../dap", "sync", "--yes"];
    library.jeeves(&dap).unwrap();
    let tracks = [("w", 6), ("x", 1), ("x", 2), ("y", 3), ("z", 5)];
    for (i, (item, n)) in tracks.into_iter().enumerate() {
        let nothing = (true, "no changes\n".into(), String::new());
        let bad = format!("{item}/{n}.flac");
        assert_eq!(run(&library, &SYNC, &bad), nothing, "{bad}");
        let other = if item == "x" { "y" } else { "x" };
        genre(&library, other, &format!("G{i}"));
        let (ok, out, err) = run(&library, &SYNC, &bad);
        assert!(ok && out.contains("synced 1 item"), "{bad}: {out}{err}");

        // The device needs the other one too.
        let bad = format!("A/{}/T{n}.flac", item.to_uppercase());
        let (ok, out, err) = run(&library, &dap, &bad);
        assert!(ok && out.contains("synced 1 item"), "{bad}: {out}{err}");
        assert_eq!(run(&library, &dap, &bad), nothing, "{bad}");
    }

    // Here it is needed.
    genre(&library, "x", "Last");
    fs::remove_dir_all(ipod_of(&library).join("A/W")).unwrap();
    let (ok, out, err) = run(&library, &SYNC, "w/6.flac");
    assert!(!ok && out.ends_with("synced 1 item\n"), "{out}{err}");
    let want = format!("error: {}: ", library.root.join("w/6.flac").display());
    assert!(err.starts_with(&want), "{err}");
    assert_eq!(err.lines().count(), 1, "{err}");

    // None can be read.
    let all = "1.flac:2.flac:3.flac:4.mp3:5.flac:6.flac";
    let before = snapshot(&ipod_of(&library));
    let (ok, _, err) = run(&library, &SYNC, all);
    assert!(!ok && err.contains("isn't there any more"), "{err}");
    assert!(err.contains("tried 3 of its files: w/6.flac"), "{err}");
    assert!(snapshot(&ipod_of(&library)) == before);
}
