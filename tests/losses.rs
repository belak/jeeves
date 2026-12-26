//! What `sync` does when it can't be sure that something is gone from the
//! source, and that nothing here is lost then.

mod common;

use std::fs::{self, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::process::Command;

use common::musicbrainz::Server;
use common::synced::*;
use common::{Library, MUSIC, everything, snapshot};

const X: &str = "A/X: remove this item with 2 files";

fn lock(folder: &str) -> String {
    format!("{folder}/.jeeves/lock.toml")
}

/// Replaces an album.
fn renew(library: &Library, folder: &str, name: &str, tracks: &[i16]) {
    rm(library, folder);
    album(library, folder, name, tracks);
}

/// Makes a folder unreadable while `run` is called.
fn unreadable<T>(library: &Library, dir: &str, run: impl FnOnce() -> T) -> T {
    let dir = library.root.join(dir);
    fs::create_dir_all(&dir).unwrap();
    fs::set_permissions(&dir, Permissions::from_mode(0o0)).unwrap();
    let out = run();
    fs::set_permissions(&dir, Permissions::from_mode(0o755)).unwrap();
    out
}

/// An item with an error in the folder of another one could be any.
#[test]
fn an_error_in_a_folder_that_is_used_again() {
    let library = four(MP3);
    rm(&library, "x");
    mv(&library, "y", "x");
    let text = library.read(LOCK);
    library.write(LOCK, "x");
    let err = keeps(&library, false);
    assert!(
        err.contains(
            "warning: no items are removed, since this one has an error and \
             could be one of those that seem to be gone: x\n"
        ),
        "{err}"
    );
    library.write(LOCK, text);

    // What a damaged one holds is known, from its lockfile and its files. So
    // others can still go.
    let audio = library.root.join("x/3.flac");
    let real = fs::read(&audio).unwrap();
    library.flac("x/3.flac", 77, &[]);
    rm(&library, "z");
    let (ok, out, err, _) = run(&library, &SYNC);
    assert!(!ok);
    assert_eq!(review(&out), ["A/Z: remove this item with 1 file"]);
    let kept = "warning: kept, since x has an error, and some of the same \
                content: A/Y\n";
    assert!(err.starts_with(kept), "{err}");
    for path in ["X/T1", "X/T2", "Y/T3", "Y/T4"] {
        assert!(library.exists(&format!("../ipod/A/{path}.mp3")), "{path}");
    }
    fs::write(audio, real).unwrap();
    assert_eq!(moved(&library, &[]), [X]);
}

/// Without a lockfile, a folder isn't an item any more, but could still be any.
#[test]
fn a_moved_item_without_a_lockfile() {
    for to in ["x", "n", "n/deep"] {
        let library = four(MP3);
        rm(&library, "x");
        mv(&library, "y", to);
        let text = library.read(&lock(to));
        fs::remove_file(library.root.join(lock(to))).unwrap();
        let err = keeps(&library, false);
        let why = format!(
            "warning: no items are removed, since this one has an error and \
             could be one of those that seem to be gone: {to}\n\
             error: {to}: has a .jeeves folder without a lock.toml, so nobody \
             knows what it holds\n"
        );
        assert_eq!(err, why);
        library.write(&lock(to), text);
        assert_eq!(moved(&library, &[]), [X]);
    }
}

/// Some tracks that go count as much as whole items, also if the error is only
/// there by the time of the answer.
#[test]
fn a_track_that_could_be_in_an_item_with_an_error() {
    let library = four(MP3);
    remove(&library, 2);
    renew(&library, "y", "Y", &[2, 3, 4]);
    let text = library.read(&lock("y"));
    for meanwhile in ["echo x > y/.jeeves/lock.toml", "rm y/.jeeves/lock.toml"]
    {
        let before = snapshot(&ipod_of(&library));
        let args = ["-C", "../ipod", "sync"];
        let out = Server::new().type_after(&library, &args, "y\n", meanwhile);
        assert!(out.contains("A/X: remove 1 file"), "{out}");
        assert!(out.contains("changed since it was read"), "{out}");
        assert!(snapshot(&ipod_of(&library)) == before, "{out}");

        let err = keeps(&library, false);
        let why = "error: x: would remove some of what is in A/X, which could \
                   still be in the source, since y has an error, and could be \
                   that\n";
        assert!(err.contains(why), "{err}");
        library.write(&lock("y"), &text);
    }
    sync(&library, &[]);
}

/// Also if that one holds all that the other does, so that no track would go.
#[test]
fn a_swap_with_an_item_that_holds_more() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[1]);
    album(&library, "y", "Y", &[1, 2]);
    configure(&library, "ipod", MP3, COVER_FILE);
    library.jeeves(&SYNC).unwrap();
    mv(&library, "x", "t");
    mv(&library, "y", "x");
    mv(&library, "t", "y");
    let text = library.read(&lock("y"));
    library.write(&lock("y"), "x");
    let before = manifests(&library, "ipod");
    let err = keeps(&library, false);
    let why = "error: x: can't be synced while A/X is here";
    assert!(err.contains(why), "{err}");
    assert_eq!(manifests(&library, "ipod"), before);
    library.write(&lock("y"), text);
    assert!(moved(&library, &[]).is_empty());
}

/// One that is kept because of an error found late also keeps its folder in the
/// source, since no two manifests can have the same.
#[test]
fn a_kept_item_keeps_its_folder_in_the_source() {
    let library = four(MP3);
    rm(&library, "x");
    mv(&library, "y", "x");
    album(&library, "n", "N", &[1]);
    library.write("../ipod/A/N/mine", "mine");
    for _ in 0..2 {
        let err = keeps(&library, false);
        assert!(err.contains("same content: A/X\n"), "{err}");
        assert!(
            err.contains("error: x: can't be synced while A/X is here"),
            "{err}"
        );
    }
    rm(&library, "../ipod/A/N");
    let (line, encoded) = sync(&library, &[]);
    assert_eq!((&line[..], encoded), (X, 1));
}

/// A new item in the folder of one that moved doesn't replace that one's copy
/// while it has an error.
#[test]
fn a_new_item_in_the_folder_of_one_with_an_error() {
    // Also if they have a track in common.
    for (tracks, what) in
        [(&[8][..], "replace what"), (&[3, 8], "remove some of what")]
    {
        let library = four(MP3);
        mv(&library, "y", "n");
        name(&library, "n", "M");
        album(&library, "y", "N", tracks);
        let text = library.read(&lock("n"));
        library.write(&lock("n"), "x");
        let err = keeps(&library, false);
        let why = format!(
            "error: y: would {what} is in A/Y, which could still be in the \
             source, since n has an error, and could be that\n"
        );
        assert!(err.contains(&why), "{err}");
        library.write(&lock("n"), text);
        let audio = library.root.join("n/4.mp3");
        let real = fs::read(&audio).unwrap();
        library.mp3("n/4.mp3", 77, &[]);
        let err = keeps(&library, false);
        let why = "since n has an error, and some of the same content\n";
        assert!(err.contains(why), "{err}");
        fs::write(audio, real).unwrap();
        let (_, encoded) = sync(&library, &[]);
        assert_eq!(encoded, tracks.len());
        assert!(library.exists("../ipod/A/M/T3.mp3"));
    }
}

/// The names of folders don't make it the right library.
#[test]
fn another_library_with_the_same_folders() {
    let library = four(MP3);
    let old = library.root.with_file_name("old");
    fs::rename(&library.root, &old).unwrap();
    library.write(".jeeves/library.toml", MUSIC);
    album(&library, "x", "P", &[11]);
    album(&library, "y", "X", &[12]);
    album(&library, "k", "K", &[13]);
    let before = everything(&library);
    let out = library.command(&SYNC).output().unwrap();
    let err = String::from_utf8(out.stderr).unwrap();
    assert_eq!(out.status.code(), Some(1));
    assert!(err.contains("so it may be the wrong library"), "{err}");
    assert_eq!(everything(&library), before);
}

/// An item that only keeps its folder is as good as removed.
#[test]
fn items_with_other_content() {
    let library = four(MP3);
    renew(&library, "x", "X", &[21, 22]);
    library.write("../ipod/A/X/notes.txt", "mine");
    let args = ["-C", "../ipod", "sync"];
    let out = Server::new().type_into(&library, &args, "\n");
    assert!(
        out.contains(
            "A/X: replace all of this item (2 files), convert 2 files to \
             mp3-v9"
        ),
        "{out}"
    );
    assert!(out.contains("Replace 1 item? [y/N]"), "{out}");
    renew(&library, "y", "Y", &[23]);
    rm(&library, "z");
    let before = everything(&library);
    let out = library.command(&SYNC).output().unwrap();
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(
        err.contains("isn't enough to remove more than half"),
        "{err}"
    );
    assert_eq!(everything(&library), before);
    genre(&library, "w", "G");
    let out = Server::new().type_into(&library, &args, "y\n");
    assert!(
        out.contains("Remove 1 item, replace 2 items and sync the others?"),
        "{out}"
    );
    assert!(out.contains("removed 1 item\nsynced 3 items"), "{out}");
    assert_synced(&library);
    assert_same_as_new(&library, &["A/X/notes.txt"]);
}

/// The number of a manifest that is still in `.jeeves/pending` isn't used again.
#[test]
fn numbers_of_interrupted_items() {
    let library = four(MP3);
    let numbers = || names(&library, "../ipod/.jeeves/manifest");
    let old = numbers();
    // The last one is X or Y, whatever order they were made in.
    let last = old.iter().max().unwrap().clone();
    let text = library.read(&format!("../ipod/.jeeves/manifest/{last}"));
    let folder = text.lines().find(|line| line.starts_with("source = "));
    let folder = folder.unwrap().split('"').nth(1).unwrap().to_owned();
    let copy = format!("../ipod/A/{}", folder.to_uppercase());
    rm(&library, &folder);
    let (ipod, before) =
        (ipod_of(&library), library.root.with_file_name("before"));
    copy_all(&ipod, &before);
    let mut count = 0;
    for at in 1.. {
        copy_all(&before, &ipod);
        if !kill(&library, at) {
            break;
        }
        let own = last.strip_suffix(".toml").unwrap();
        let pending = format!("../ipod/.jeeves/pending/{own}/manifest.toml");
        if !library.exists(&pending) || numbers().contains(&last) {
            continue;
        }
        count += 1;
        // It can't be finished while this is a file.
        let _ = fs::remove_dir_all(library.root.join(&copy));
        library.write(&copy, "mine");
        album(&library, "n", "N", &[9]);
        let (ok, _, err, _) = run(&library, &SYNC);
        assert!(!ok);
        assert!(err.contains("needs a folder where something"), "{err}");
        assert!(library.exists("../ipod/A/N/T9.mp3"));
        assert!(!numbers().contains(&last), "{:?}", numbers());
        fs::remove_file(library.root.join(&copy)).unwrap();
        let (ok, _, err, _) = run(&library, &SYNC);
        assert!(ok, "{err}");
        assert_synced(&library);
        assert_same_as_new(&library, &[]);
        rm(&library, "n");
    }
    assert!(count > 0);
}

/// Items with exactly the same content come before those that only share some.
#[test]
fn swaps_of_items_that_share_a_track() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X", &[1, 2]);
    album(&library, "y", "Y", &[1, 3]);
    configure(&library, "ipod", MP3, COVER_FILE);
    library.jeeves(&SYNC).unwrap();
    library.write("../ipod/A/X/notes.txt", "mine");
    mv(&library, "x", "t");
    mv(&library, "y", "x");
    mv(&library, "t", "y");
    assert!(moved(&library, &["A/X/notes.txt"]).is_empty());
    // Only one of them is left, in the folder of the other.
    album(&library, "z", "Z", &[5]);
    sync(&library, &["A/X/notes.txt"]);
    rm(&library, "x");
    mv(&library, "y", "x");
    let lines = moved(&library, &["A/X/notes.txt"]);
    assert_eq!(lines, ["A/Y: remove this item with 2 files"]);
}

/// A disk that isn't mounted leaves an empty folder.
#[test]
fn an_empty_folder_above() {
    let library = four(MP3);
    mv(&library, "x", "disk/x");
    mv(&library, "y", "disk/in/y");
    assert!(moved(&library, &[]).is_empty());
    // The last item can still move out of a folder.
    mv(&library, "disk/in/y", "disk/y");
    assert!(library.exists("disk/in"));
    assert!(moved(&library, &[]).is_empty());
    rm(&library, "disk");
    library.write("disk/.DS_Store", "");
    let kept = |name: &str| {
        format!(
            "warning: kept, since disk is still in the library it is from, but \
             empty, as when a disk isn't mounted. Delete that folder if the \
             item is gone: A/{name}\n"
        )
    };
    let want = kept("X") + &kept("Y");
    let mut lines: Vec<_> = want.lines().collect();
    let err = keeps(&library, true);
    let mut got: Vec<_> = err.lines().collect();
    lines.sort();
    got.sort();
    assert_eq!(got, lines);
    // Neither is a link that leads nowhere.
    rm(&library, "disk");
    let link = library.root.join("disk");
    std::os::unix::fs::symlink("/nonexistent", &link).unwrap();
    keeps(&library, true);
    fs::remove_file(link).unwrap();
    let lines = moved(&library, &[]);
    assert_eq!(lines, [X, "A/Y: remove this item with 2 files"]);
}

/// Items can have moved to a folder that can't be read.
#[test]
fn unreadable_folders_stop_removals() {
    let library = four(MP3);
    let gone = library.root.with_file_name("gone");
    fs::rename(library.root.join("x"), &gone).unwrap();
    for dir in ["d", "e/lost+found"] {
        let err = unreadable(&library, dir, || keeps(&library, true));
        assert_eq!(
            err,
            format!(
                "warning: no items are removed, since this can't be read and \
                 could hold one of those that seem to be gone: {dir}\n\
                 warning: left out, since it can't be read: {dir}\n"
            )
        );
    }
    // That goes for all that an item holds, too, but not for less.
    renew(&library, "y", "Y", &[8]);
    let err = unreadable(&library, "d", || keeps(&library, false));
    let why = "since d can't be read, and could hold it\n";
    assert!(err.contains(why), "{err}");
    renew(&library, "y", "Y", &[3]);
    // A disk has one of these.
    let (ok, out, err, _) =
        unreadable(&library, "lost+found", || run(&library, &SYNC));
    assert!(ok, "{err}");
    let lines = review(&out);
    assert_eq!(lines[0], X);
    assert_eq!(lines[1], "A/Y: remove 1 file, change tags of 1 file");
}

/// Whatever is in the folders of the source by the time of the answer counts.
#[test]
fn what_items_hold_is_read_again() {
    let args = ["-C", "../ipod", "sync"];
    let changed = "changed since it was read";
    for meanwhile in [
        // X is back where it was, and Y is gone.
        "rm -r x && mv ../gone x",
        // X is in the folder of one that nothing is done about.
        "rm -r z && mv ../gone z",
        // It could be anything now.
        "echo > w/.jeeves/lock.toml",
    ] {
        let library = four(MP3);
        mv(&library, "x", "../gone");
        mv(&library, "y", "x");
        let before = snapshot(&ipod_of(&library));
        let out = Server::new().type_after(&library, &args, "y\n", meanwhile);
        assert!(out.contains("Remove 1 item?"), "{out}");
        assert!(out.contains(changed), "{meanwhile}: {out}");
        assert!(!out.contains("removed"), "{meanwhile}: {out}");
        assert!(snapshot(&ipod_of(&library)) == before, "{meanwhile}");
    }
    // One that is replaced depends on the others in the same way.
    let library = four(MP3);
    fs::rename(library.root.join("y"), library.root.with_file_name("gone"))
        .unwrap();
    album(&library, "y", "N", &[8]);
    let before = media(&library, "ipod");
    let meanwhile = "rm -r z && mv ../gone z";
    let out = Server::new().type_after(&library, &args, "y\n", meanwhile);
    assert!(out.contains("Replace 1 item?"), "{out}");
    assert!(out.contains(changed), "{out}");
    assert!(media(&library, "ipod") == before);
}

/// Kills a sync at each point where `is_wanted`, and calls `then`.
fn interrupted(
    library: &Library,
    is_wanted: impl Fn() -> bool,
    mut then: impl FnMut(u32),
) {
    let ipod = ipod_of(library);
    let before = library.root.with_file_name("before");
    copy_all(&ipod, &before);
    let mut count = 0;
    for at in 1.. {
        copy_all(&before, &ipod);
        if !kill(library, at) {
            break;
        }
        if is_wanted() {
            count += 1;
            then(at);
        }
    }
    assert!(count > 0);
}

/// The manifest of an item, by its folder in the source.
fn manifest_of(library: &Library, source: &str) -> String {
    let dir = "../ipod/.jeeves/manifest";
    let names = names(library, dir).into_iter();
    let mut paths = names.map(|name| format!("{dir}/{name}"));
    let line = format!("source = \"{source}\"\n");
    paths
        .find(|path| library.read(path).contains(&line))
        .unwrap()
}

/// Without its manifest, an item whose folder was moving is made again, once the
/// user has done what the error says. The others go on.
#[test]
fn a_manifest_that_is_lost_while_moving() {
    let library = four(MP3);
    name(&library, "x", "Y");
    name(&library, "y", "X");
    let own = manifest_of(&library, "x");
    let list = "../ipod/.jeeves/pending/moves/moves.toml";
    interrupted(
        &library,
        || library.exists(list),
        |at| {
            match at % 3 {
                0 => fs::remove_file(library.root.join(&own)).unwrap(),
                1 => library.write(&own, "broken"),
                _ => library.write(&own, b"\xff\0"),
            }
            genre(&library, "z", &format!("G{at}"));
            let dry = ["-C", "../ipod", "sync", "--dry-run"];
            let (_, _, err, _) = run(&library, &dry);
            assert!(!err.contains("TOML"), "{at}: {err}");

            // Where the folder of X was going, or where it is if it didn't yet.
            let (ok, out, err, _) = run(&library, &SYNC);
            assert!(!ok);
            assert!(out.ends_with("synced 1 item\n"), "{at}: {out}{err}");
            assert!(
            err.contains(
                "error: A/Y: its manifest was damaged or deleted while this \
                 folder was moving, so move or delete the folder, and sync \
                 again to make the item again\n"
            ),
            "{at}: {err}"
        );
            assert!(library.exists("../ipod/A/Y/T1.mp3"), "{at}");
            assert!(library.exists("../ipod/A/X/T3.mp3"), "{at}");
            let (ok, _, err, _) = run(&library, &SYNC);
            assert!(!ok);
            assert!(err.contains("error: A/Y: is in the way"), "{at}: {err}");
            rm(&library, "../ipod/A/Y");
            let (ok, _, err, encoded) = run(&library, &SYNC);
            assert_eq!((ok, encoded), (true, 2), "{at}: {err}");
            assert!(err.contains("its manifest is gone"), "{at}: {err}");
            sync(&library, &[]);
        },
    );
}

/// Once the files of a removed item are out of the way and its manifest is
/// deleted, nothing else is needed to finish.
#[test]
fn a_removal_whose_list_is_damaged() {
    let library = four(MP3);
    rm(&library, "x");
    let own = manifest_of(&library, "x");
    let id = own
        .rsplit('/')
        .next()
        .unwrap()
        .strip_suffix(".toml")
        .unwrap();
    let work = format!("../ipod/.jeeves/pending/{id}");
    let record = format!("{work}/manifest.toml");
    let (mut early, mut late) = (0, 0);
    interrupted(
        &library,
        || library.exists(&record),
        |at| {
            let ipod = ipod_of(&library);
            let broken = library.root.with_file_name("broken");
            copy_all(&ipod, &broken);
            let files = &format!("{work}/files.toml");
            for damaged in [vec![files], vec![&record], vec![files, &record]] {
                copy_all(&broken, &ipod);
                for path in &damaged {
                    library.write(path, "broken");
                }
                genre(&library, "z", &format!("G{at}.{}", damaged.len()));
                let dry = ["-C", "../ipod", "sync", "--dry-run"];
                let (_, _, err, _) = run(&library, &dry);
                assert!(!err.contains("TOML"), "{at}: {err}");
                let is_late = !library.exists(&own);
                let (ok, out, err, _) = run(&library, &SYNC);
                assert!(!out.contains("no changes"), "{at}: {out}{err}");
                if is_late && damaged.len() == 1 {
                    late += 1;
                    assert!(ok, "{at}: {err}");
                    assert!(!library.exists(&work), "{at}");
                    // The name of its folder can be what is damaged.
                    if damaged == [files] {
                        assert_synced(&library);
                        assert_same_as_new(&library, &[]);
                    }
                    continue;
                }
                early += 1;
                assert!(!ok, "{at}");
                assert!(err.contains("is damaged, so "), "{at}: {err}");
                assert_eq!(err.lines().count(), 1, "{at}: {err}");
                rm(&library, &work);
                if !is_late {
                    assert!(
                        err.contains("move both folders out"),
                        "{at}: {err}"
                    );
                    let _ = fs::remove_dir_all(ipod.join("A/X"));
                }
                let (ok, _, err, _) = run(&library, &SYNC);
                assert!(ok, "{at}: {err}");
                assert_synced(&library);
            }
        },
    );
    assert!(early > 0 && late > 0, "{early} {late}");
}

/// Nothing behind a link is removed, and nothing is begun either.
#[test]
fn links_are_found_before_the_review() {
    for path in ["../ipod/A/X", "../ipod/A"] {
        let library = four(MP3);
        let (link, real) =
            (library.root.join(path), library.root.with_file_name("real"));
        fs::rename(&link, &real).unwrap();
        std::os::unix::fs::symlink(&real, &link).unwrap();
        rm(&library, "x");
        let before = everything(&library);
        let (ok, out, err, _) = run(&library, &SYNC);
        assert_eq!((ok, &out[..]), (false, "no changes\n"));
        assert!(err.contains("needs a folder where something"), "{err}");
        let own = library.root.join("../logs");
        fs::remove_dir_all(own).unwrap();
        fs::remove_dir_all(library.root.join("../bin")).unwrap();
        assert_eq!(everything(&library), before);
        fs::remove_file(&link).unwrap();
        fs::rename(&real, &link).unwrap();
        assert_eq!(moved(&library, &[]), [X]);
    }
}

/// Writes a FLAC with six channels, and returns its lines for a lockfile.
fn surround(library: &Library, folder: &str) -> String {
    let path = library.root.join(folder).join("9.flac");
    let raw = library.root.join("../raw");
    fs::write(&raw, [1, 0].repeat(6 * 20_000)).unwrap();
    let out = Command::new("flac")
        .args(["--silent", "--force-raw-format", "--sign=signed"])
        .args(["--endian=little", "--channels=6", "--bps=16"])
        .args(["--sample-rate=44100", "-o"])
        .args([&path, &raw])
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    fs::remove_file(raw).unwrap();
    let md5 = common::metaflac(&path, &["--show-md5sum"]);
    format!(
        "[file.\"1-09\"]\nname = \"9.flac\"\nhash = \"flac-md5:{}\"\n\
         title = \"T9\"\ndisc = 1\nnumber = 9\n",
        md5.trim()
    )
}

/// An item that can't be converted is no reason to keep all others.
#[test]
fn an_error_whose_content_is_known() {
    let library = four(MP3);
    // One track of X is in there, wherever it is.
    for folder in ["s", "y"] {
        let _ = fs::remove_dir_all(library.root.join(folder));
        album(&library, folder, "S", &[2]);
        let more = surround(&library, folder);
        let text = library.read(&lock(folder)) + &more;
        library.write(&lock(folder), text);
        let _ = fs::remove_dir_all(library.root.join("x"));
        let gone = if folder == "s" { "z" } else { "w" };
        rm(&library, gone);
        if folder == "y" {
            album(&library, "v", "V", &[7]);
        }
        let (ok, out, err, _) = run(&library, &SYNC);
        assert!(!ok);
        let name = gone.to_uppercase();
        let line = format!("A/{name}: remove this item with 1 file");
        assert_eq!(review(&out)[0], line);
        let kept = "has an error, and some of the same content: A/X\n";
        assert!(err.contains(kept), "{err}");
        assert!(err.contains("has 6 channels"), "{err}");
        assert!(library.exists("../ipod/A/X/T1.mp3"));
        assert!(library.exists("../ipod/A/Y/T3.mp3"));
    }

    // If a file is missing, nobody knows what the item holds.
    let library = four(MP3);
    rm(&library, "z");
    fs::remove_file(library.root.join("w/6.flac")).unwrap();
    let err = keeps(&library, false);
    assert!(err.contains("that seem to be gone: w\n"), "{err}");
}
