//! `sync` when items move to other folders in either library, or are gone from
//! the source.

mod common;

use std::collections::BTreeMap;
use std::fs::{self, Permissions};
use std::os::unix::fs::PermissionsExt;
use std::path::Path;

use common::musicbrainz::Server;
use common::synced::*;
use common::{Library, MUSIC, everything, snapshot};

const CONFIG: &str = "../ipod/.jeeves/library.toml";

fn each_move(convert: &str) {
    let library = four(convert);
    // The user's files go along.
    let foreign = |dir: &str| [format!("{dir}/notes.txt")];
    library.write("../ipod/A/X/notes.txt", "mine");
    let check = |at: &str, want: &[&str]| {
        let foreign = foreign(at);
        assert_eq!(moved(&library, &[&foreign[0]]), want);
        assert_eq!(library.read(&format!("../ipod/{}", foreign[0])), "mine");
    };

    // With other changes, and without.
    replace(&library, LOCK, "\"X\"", "\"Q\"");
    check("A/Q", &["A/X: move to A/Q, change tags of 2 files"]);
    name(&library, "x", "X");
    check("A/X", &["A/Q: move to A/X"]);
    name(&library, "x", "x");
    check("A/x", &["A/X: move to A/x"]);
    assert_eq!(names(&library, "../ipod/A"), ["W", "Y", "Z", "x"]);

    // A swap, and a chain into a folder that another item leaves.
    name(&library, "x", "Y");
    name(&library, "y", "X");
    check("A/Y", &["A/x: move to A/Y", "A/Y: move to A/X"]);
    name(&library, "x", "Z");
    name(&library, "z", "W");
    name(&library, "w", "Ö");
    check(
        "A/Z",
        &["A/W: move to A/Ö", "A/Y: move to A/Z", "A/Z: move to A/W"],
    );

    // Everything at once: the folder above, its letter case, and templates with
    // more or fewer folders, one of which is that of an item before.
    let set = |from: &str, to: &str| replace(&library, CONFIG, from, to);
    set("[names]", "[names]\nascii = true");
    check("A/Z", &["A/Ö: move to A/O"]);
    let artist = "\"{{ albumartist }}\"";
    set(artist, "\"Artist\"");
    let lines = moved(&library, &["Artist/Z/notes.txt"]);
    assert_eq!(lines.len(), 4);
    assert_eq!(names(&library, "../ipod"), ["Artist"]);
    set("\"Artist\"", "\"ARTIST\"");
    let lines = moved(&library, &["ARTIST/Z/notes.txt"]);
    assert_eq!(lines.len(), 4);
    assert_eq!(names(&library, "../ipod"), ["ARTIST"]);
    set("  \"ARTIST\",\n", "");
    let lines = moved(&library, &["Z/notes.txt"]);
    assert_eq!(lines.len(), 4);
    assert_eq!(names(&library, "../ipod"), ["O", "W", "X", "Z"]);
    // X becomes X/X, and the others go below it.
    set("path = [\n", "path = [\n  \"X\",\n");
    let lines = moved(&library, &["X/Z/notes.txt"]);
    assert_eq!(lines.len(), 4);
    assert_eq!(names(&library, "../ipod"), ["X"]);
    set("  \"X\",\n", "");
    let lines = moved(&library, &["Z/notes.txt"]);
    assert_eq!(lines.len(), 4);
    assert_eq!(names(&library, "../ipod"), ["O", "W", "X", "Z"]);
}

#[test]
fn moves_of_converted_items() {
    each_move(MP3);
}

#[test]
fn moves_of_copies() {
    each_move("");
}

/// Moves in the source only change what the manifests say.
#[test]
fn moves_in_the_source() {
    let library = four(MP3);
    let none: [&str; 0] = [];
    let copies = media(&library, "ipod");
    let check = || {
        assert_eq!(moved(&library, &[]), none);
        assert!(media(&library, "ipod") == copies);
    };
    mv(&library, "x", "a/b/x");
    check();
    // A swap, and a chain.
    mv(&library, "a/b/x", "t");
    mv(&library, "y", "a/b/x");
    mv(&library, "t", "y");
    check();
    mv(&library, "z", "zz");
    mv(&library, "w", "z");
    mv(&library, "y", "w");
    check();
    // All of them, and then only their letter case or Unicode form.
    mv(&library, "a", "é");
    mv(&library, "w", "é/w");
    mv(&library, "z", "é/z");
    mv(&library, "zz", "é/zz");
    check();
    mv(&library, "é", "t");
    mv(&library, "t", "É");
    check();
    mv(&library, "É", "t");
    mv(&library, "t", "E\u{301}");
    check();
    // Into a folder below the old one, whose folder is then still there.
    mv(&library, "E\u{301}/w", "t");
    mv(&library, "t", "E\u{301}/w/w");
    check();

    // One that also changes in other ways: X is in E/w/w, and Y in E/b/x.
    mv(&library, "E\u{301}/w/w", "x");
    mv(&library, "E\u{301}/b/x", "y");
    replace(&library, LOCK, "\"X\"", "\"Y\"");
    replace(&library, "y/.jeeves/lock.toml", "\"Y\"", "\"X\"");
    let lines = moved(&library, &[]);
    assert_eq!(
        lines,
        [
            "A/X: move to A/Y, change tags of 2 files",
            "A/Y: move to A/X, change tags of 2 files"
        ]
    );
    // Other audio in one folder isn't a move.
    let before = library.read(LOCK);
    let md5 = library.flac("x/1.flac", 50, &[]);
    let old = before.split("flac-md5:").nth(1).unwrap();
    let old = old.split('"').next().unwrap();
    replace(&library, LOCK, old, &md5);
    let (line, encoded) = sync(&library, &[]);
    assert_eq!(line, "A/Y: convert 1 file to mp3-v9");
    assert_eq!(encoded, 1);
}

/// `fix` renames the folder in the source.
#[test]
fn moves_by_fix() {
    let library = four(MP3);
    let copies = media(&library, "ipod");
    library.jeeves(&["fix", "--yes"]).unwrap();
    assert!(library.exists("A/X/.jeeves"));
    // Some copies get the ReplayGain that they have already.
    assert!(moved(&library, &[]).is_empty());
    assert!(media(&library, "ipod") == copies);
}

/// Other albums with the same audio aren't taken for one another.
#[test]
fn duplicates_are_not_guessed() {
    let library = four(MP3);
    let copy = |from: &str, to: &str| {
        copy_all(&library.root.join(from), &library.root.join(to));
    };
    // The other one is new, whatever its folder is called.
    copy("x", "dup");
    name(&library, "dup", "Copy");
    let (ok, out, err, encoded) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(review(&out), ["A/Copy: convert 2 files to mp3-v9"]);
    assert_eq!(encoded, 2);
    assert_synced(&library);

    // Which one is which can't be told, so both are made again.
    library.write("../ipod/A/Copy/notes.txt", "mine");
    mv(&library, "x", "x2");
    mv(&library, "dup", "dup2");
    let args = ["-C", "../ipod", "sync", "--dry-run"];
    let (ok, _, err, _) = run(&library, &args);
    // The folder with the file from the user can't be used again.
    assert!(!ok);
    assert_eq!(
        err,
        "warning: kept, since dup2 has an error, and some of the same content: \
         A/Copy\n\
         warning: kept, since dup2 has an error, and some of the same content: \
         A/X\n\
         error: A/Copy: is still needed by the files from others in it, \
         although its item is removed, so move or delete those\n\
         error: x2: would be at A/X, which is still taken by x\n"
    );
    fs::remove_file(library.root.join("../ipod/A/Copy/notes.txt")).unwrap();
    let (ok, out, err, encoded) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(
        review(&out),
        [
            "A/Copy: remove this item with 2 files",
            "A/X: remove this item with 2 files",
            "A/Copy: convert 2 files to mp3-v9",
            "A/X: convert 2 files to mp3-v9",
        ]
    );
    assert_eq!(encoded, 4);
    assert_synced(&library);
    assert_same_as_new(&library, &[]);
}

#[test]
fn removals() {
    let library = four(MP3);
    library.write("../ipod/A/X/notes.txt", "mine");
    library.write("../ipod/A/X/sub/T1.mp3", "mine");
    library.write("../ipod/A/X/T2.mp3", "edited");
    rm(&library, "x");
    rm(&library, "z");
    replace(&library, "y/.jeeves/lock.toml", "\"T3\"", "\"T8\"");
    let before = everything(&library);
    let dry = ["-C", "../ipod", "sync", "--dry-run"];
    let out = library.command(&dry).output().unwrap();
    assert!(out.status.success());
    let out = String::from_utf8(out.stdout).unwrap();
    let want = [
        "A/X: remove this item with 2 files",
        "  edited here: T2.mp3",
        "A/Z: remove this item with 1 file",
        "A/Y: change tags of 1 file, rename 1 file",
    ];
    assert_eq!(review(&out), want);
    assert_eq!(everything(&library), before);

    let server = Server::new();
    let args = ["-C", "../ipod", "sync"];
    let out = server.type_into(&library, &args, "\n");
    assert!(
        out.contains("Remove 2 items and sync the others? [y/N] "),
        "{out}"
    );
    assert_eq!(everything(&library), before);

    let (ok, out, err, encoded) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(encoded, 0);
    assert_eq!(review(&out), want);
    assert!(out.ends_with("removed 2 items\nsynced 1 item\n"), "{out}");
    assert_eq!(
        err,
        "warning: the folder A/X stays, since other files are in it: \
         notes.txt, sub\n"
    );
    assert_eq!(names(&library, "../ipod/A"), ["W", "X", "Y"]);
    assert_eq!(names(&library, "../ipod/A/X"), ["notes.txt", "sub"]);
    assert_synced(&library);
    assert_same_as_new(&library, &["A/X/notes.txt", "A/X/sub/T1.mp3"]);

    // The folder isn't in a synced item any more, so it is in the way of one.
    name(&library, "y", "X");
    let (ok, out, err, _) = run(&library, &SYNC);
    assert_eq!((ok, &out[..]), (false, "no changes\n"));
    assert!(err.contains("error: A/X: is in the way"), "{err}");
    rm(&library, "../ipod/A/X");
    assert_eq!(moved(&library, &[]), ["A/Y: move to A/X"]);

    // Folders above are removed when nothing is left in them, but not others.
    fs::create_dir(library.root.join("../ipod/Empty")).unwrap();
    album(&library, "v", "V", &[7]);
    replace(&library, "v/.jeeves/lock.toml", "\"A\"", "\"B\"");
    sync(&library, &[]);
    assert_eq!(names(&library, "../ipod"), ["A", "B", "Empty"]);
    rm(&library, "v");
    let (line, _) = sync(&library, &[]);
    assert_eq!(line, "B/V: remove this item with 1 file");
    assert_eq!(names(&library, "../ipod"), ["A", "Empty"]);
}

/// Items go into the folder of one that is removed, and of others that move.
#[test]
fn moves_into_the_place_of_a_removed_item() {
    let library = four(MP3);
    rm(&library, "x");
    name(&library, "y", "X");
    name(&library, "z", "Y");
    album(&library, "n", "Z", &[8]);
    let (ok, out, err, encoded) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(
        review(&out),
        [
            "A/X: remove this item with 2 files",
            "A/Z: convert 1 file to mp3-v9",
            "A/Y: move to A/X",
            "A/Z: move to A/Y",
        ]
    );
    assert_eq!(encoded, 1);
    assert_synced(&library);
    assert_same_as_new(&library, &[]);

    // The item in the source's old folder can also be another one.
    rm(&library, "w");
    mv(&library, "z", "w");
    let (line, encoded) = sync(&library, &[]);
    assert_eq!(
        (&line[..], encoded),
        ("A/W: remove this item with 1 file", 0)
    );
}

#[test]
fn guards_on_removals() {
    let library = four(MP3);
    let base = library.root.parent().unwrap().to_owned();
    let refused = |problem: &str| {
        let before = snapshot(&base.join("ipod"));
        let mut command = library.command(&["sync", "--yes"]);
        let out = command.current_dir(base.join("ipod")).output().unwrap();
        assert_eq!(out.status.code(), Some(1));
        let err = String::from_utf8(out.stderr).unwrap();
        assert!(err.contains(problem), "{err}");
        assert_eq!(snapshot(&base.join("ipod")), before);
    };

    // A source that isn't mounted, is empty, or is another library.
    fs::rename(&library.root, base.join("away")).unwrap();
    refused("the library to sync from isn't there");
    fs::create_dir(&library.root).unwrap();
    refused("not the root of a library");
    library.write(".jeeves/library.toml", MUSIC);
    refused("has no items, so there is nothing to sync");
    album(&library, "q", "Q", &[9]);
    refused("has none of the items that were synced before");
    library.write("e/.jeeves/lock.toml", "x");
    refused("has none of the items that were synced before");
    library.write(
        ".jeeves/library.toml",
        "version = 1\nkind = \"books\"\n[names]\npath = [\"{{ title }}\"]\n\
         file = \"{{ title }}\"\n",
    );
    refused("is a library of books, not music");
    fs::remove_dir_all(&library.root).unwrap();
    fs::rename(base.join("away"), &library.root).unwrap();
    assert_synced(&library);

    // A folder that can't be read, or that is still there.
    mv(&library, "x", "d/x");
    sync(&library, &[]);
    let dir = library.root.join("d");
    fs::set_permissions(&dir, Permissions::from_mode(0o0)).unwrap();
    let err = keeps(&library, true);
    fs::set_permissions(&dir, Permissions::from_mode(0o755)).unwrap();
    assert_eq!(err, "warning: left out, since it can't be read: d\n");
    fs::remove_file(library.root.join("z/.jeeves/lock.toml")).unwrap();
    let err = keeps(&library, false);
    let why = "error: z: has a .jeeves folder without a lock.toml, so nobody \
               knows what it holds\n";
    assert_eq!(err, why);
    let kept = "warning: kept, since its folder is still in the library it is \
                from, but isn't an item any more: A/Z\n";
    fs::remove_dir(library.root.join("z/.jeeves")).unwrap();
    assert_eq!(keeps(&library, true), kept);
    // It also keeps its place.
    name(&library, "w", "Z");
    let err = keeps(&library, false);
    assert!(err.contains("w: would be at A/Z, which is still taken by z"));
}

/// An item with an error is kept, and so is every other one that it could be.
#[test]
fn errors_stop_removals() {
    let library = four(MP3);
    let lock = library.read("z/.jeeves/lock.toml");
    library.write("z/.jeeves/lock.toml", "x");
    let err = keeps(&library, false);
    assert!(err.contains("z/.jeeves/lock.toml: TOML"), "{err}");
    assert!(!err.contains("warning"), "{err}");
    // Its folder could be used again, by any that seem to be gone.
    rm(&library, "x");
    let err = keeps(&library, false);
    assert!(err.contains("that seem to be gone: z\n"), "{err}");
    library.write("z/.jeeves/lock.toml", lock);
    let lines = moved(&library, &[]);
    assert_eq!(lines, ["A/X: remove this item with 2 files"]);

    // One that is new could be the one that is gone.
    mv(&library, "y", "y2");
    let lock = library.read("y2/.jeeves/lock.toml");
    library.write("y2/.jeeves/lock.toml", "x");
    let err = keeps(&library, false);
    assert!(
        err.contains(
            "warning: no items are removed, since this one has an error and \
             could be one of those that seem to be gone: y2\n"
        ),
        "{err}"
    );
    library.write("y2/.jeeves/lock.toml", lock);
    assert!(moved(&library, &[]).is_empty());

    // Also if it is only that it can't have its folder, but then it is known
    // what it holds.
    library.write("../ipod/A/N/mine", "mine");
    album(&library, "n", "N", &[9, 5]);
    rm(&library, "z");
    rm(&library, "w");
    let (ok, out, err, _) = run(&library, &SYNC);
    assert!(!ok);
    assert_eq!(review(&out), ["A/W: remove this item with 1 file"]);
    assert_eq!(
        err,
        "warning: kept, since n has an error, and some of the same content: \
         A/Z\nerror: A/N: is in the way, since it isn't from Jeeves, so move \
         or delete it\n"
    );
    assert!(library.exists("../ipod/A/Z/T5.mp3"));
}

/// A folder in the source can be that of another item by now, while the one that
/// was there can't be removed.
#[test]
fn a_folder_in_the_source_that_is_used_again() {
    let library = four(MP3);
    rm(&library, "y");
    mv(&library, "x", "y");
    library.write("n/.jeeves/lock.toml", "x");
    let before = manifests(&library, "ipod");
    let err = keeps(&library, false);
    assert!(
        err.contains(
            "error: y: can't be synced while A/Y is here, which was in that \
             folder before\n"
        ),
        "{err}"
    );
    assert_eq!(manifests(&library, "ipod"), before);
    rm(&library, "n");
    let lines = moved(&library, &[]);
    assert_eq!(lines, ["A/Y: remove this item with 2 files"]);
}

/// Without being asked, only up to half of the items are removed.
#[test]
fn most_items_are_only_removed_when_asked() {
    let library = four(MP3);
    rm(&library, "x");
    rm(&library, "y");
    rm(&library, "z");
    let before = everything(&library);
    let out = library.command(&SYNC).output().unwrap();
    assert_eq!(out.status.code(), Some(1));
    let err = String::from_utf8(out.stderr).unwrap();
    assert!(
        err.contains("--yes isn't enough to remove more than half"),
        "{err}"
    );
    assert_eq!(everything(&library), before);
    let args = ["-C", "../ipod", "sync"];
    let out = Server::new().type_into(&library, &args, "y\n");
    assert!(out.contains("Remove 3 items? [y/N] "), "{out}");
    assert!(out.contains("removed 3 items"), "{out}");
    assert_synced(&library);
    assert_same_as_new(&library, &[]);
}

/// Changes something while the review is shown.
#[test]
fn moves_and_removals_are_checked_again() {
    for (meanwhile, problem) in [
        ("true", ""),
        // Whatever is different in the source stops everything.
        ("mv ../gone x", "library: changed since it was read"),
        ("mkdir x", "library: changed since it was read"),
        ("mv ../library/w ../w", "library: changed since it was read"),
        (
            "rm .jeeves/library.toml",
            "library: changed since it was read",
        ),
        ("mv ../library ../unmounted", "ibrary"),
        // A copy or a folder in the way only stops its item.
        ("echo > ../ipod/A/X/T1.mp3", "A/X/T1.mp3: changed since"),
        ("echo > ../ipod/A/Y/T3.mp3", "A/Y/T3.mp3: changed since"),
        ("mkdir ../ipod/A/N", "A/N: is in the way"),
        (
            "printf '[names]\\nalbum = \"M\"\\n' > y/.jeeves/overrides.toml",
            "y: changed since it was read",
        ),
    ] {
        let library = four(MP3);
        mv(&library, "x", "../gone");
        name(&library, "y", "N");
        genre(&library, "z", "G");
        let before = media(&library, "ipod");
        let args = ["-C", "../ipod", "sync"];
        let out = Server::new().type_after(&library, &args, "y\n", meanwhile);
        assert!(out.contains("Remove 1 item and sync the others?"), "{out}");
        assert!(out.contains(problem), "{meanwhile}: {out}");
        let unmounted = library.root.with_file_name("unmounted");
        if unmounted.exists() {
            fs::rename(unmounted, &library.root).unwrap();
        }
        let now = media(&library, "ipod");
        let has = |path: &str| now.contains_key(path);
        if problem.contains("ibrary") {
            assert!(now == before, "{meanwhile}");
            assert!(!out.contains("synced"), "{out}");
            continue;
        }
        assert_ne!(now["A/Z/T5.mp3"], before["A/Z/T5.mp3"], "{meanwhile}");
        assert_eq!(has("A/X/T2.mp3"), problem.starts_with("A/X"));
        let stays = problem.starts_with("A/Y")
            || problem.starts_with("A/N")
            || problem.starts_with("y:");
        assert_eq!(has("A/Y/T3.mp3"), stays, "{meanwhile}");
        assert_eq!(has("A/N/T3.mp3"), !stays, "{meanwhile}");
        let _ = fs::remove_dir(library.root.join("../ipod/A/N"));
        let (ok, _, err, encoded) = run(&library, &SYNC);
        assert!(ok, "{meanwhile}: {err}");
        assert_eq!(encoded, usize::from(meanwhile.contains("T3.mp3")));
        assert_synced(&library);
        assert_same_as_new(&library, &[]);
    }
}

/// A folder in the way stops its item and those that need its place, and no
/// others.
#[test]
fn folders_from_others_are_never_touched() {
    let library = four(MP3);
    library.write("../ipod/A/N/T1.mp3", "mine");
    name(&library, "x", "N");
    name(&library, "y", "X");
    name(&library, "z", "V");
    let (ok, out, err, encoded) = run(&library, &SYNC);
    assert!(!ok);
    assert_eq!(review(&out), ["A/Z: move to A/V"]);
    assert_eq!(
        err,
        "error: A/N: is in the way, since it isn't from Jeeves, so move or \
         delete it\n\
         error: y: would be at A/X, which is still taken by x\n"
    );
    assert_eq!(encoded, 0);
    assert_eq!(library.read("../ipod/A/N/T1.mp3"), "mine");
    rm(&library, "../ipod/A/N");
    assert_eq!(moved(&library, &[]).len(), 2);

    // A folder above that has files from others keeps its spelling, if that is
    // the same folder.
    library.write("../ipod/A/mine.txt", "mine");
    replace(&library, CONFIG, "\"{{ albumartist }}\"", "\"a\"");
    let (ok, _, err, encoded) = run(&library, &SYNC);
    assert!(ok, "{err}");
    assert_eq!(encoded, 0);
    assert_synced(&library);
    assert_eq!(library.read("../ipod/A/mine.txt"), "mine");
    assert_eq!(library.read("../ipod/a/../A/mine.txt"), "mine");
}

/// Items that spell the folder above them in different ways don't rename it back
/// and forth.
#[test]
fn items_that_disagree_on_spelling() {
    let library = four(MP3);
    let artist = |folder: &str, artist: &str| {
        library.write(
            &format!("{folder}/.jeeves/overrides.toml"),
            format!("[names]\nalbumartist = \"{artist}\"\n"),
        );
    };
    let check = || {
        let (ok, _, err, encoded) = run(&library, &SYNC);
        assert!(ok, "{err}");
        assert_eq!(encoded, 0);
        assert_synced(&library);
    };
    artist("x", "Bb");
    artist("y", "BB");
    check();
    artist("z", "bb");
    check();
    artist("x", "bb");
    check();
    artist("y", "bb");
    check();
    assert_same_as_new(&library, &[]);
    assert_eq!(names(&library, "../ipod"), ["A", "bb"]);
}

/// Everything at once: a swap, a chain, a removal, updates, and a new item.
fn change_all(library: &Library) {
    // X and Y swap, Z takes the place of W, which moves on, and V is gone.
    replace(library, LOCK, "\"X\"", "\"Y\"");
    replace(library, "y/.jeeves/lock.toml", "\"Y\"", "\"X\"");
    name(library, "z", "W");
    name(library, "w", "U");
    rm(library, "v");
    genre(library, "s", "G");
    album(library, "n", "V", &[8]);
    // In the source too.
    mv(library, "x", "t");
    mv(library, "y", "x");
    mv(library, "t", "y");
    mv(library, "z", "zz");
}

fn six(convert: &str) -> Library {
    let library = four(convert);
    album(&library, "v", "V", &[7]);
    album(&library, "s", "S", &[9]);
    library.jeeves(&SYNC).unwrap();
    library.write("../ipod/A/X/notes.txt", "mine");
    library.write("../ipod/A/S/notes.txt", "mine too");
    library
}

/// Every item that isn't being changed is where its manifest says.
fn assert_whole(library: &Library, at: &str) {
    let ipod = library.root.join("../ipod");
    let pending = ipod.join(".jeeves/pending");
    assert!(!pending.join("moves").exists(), "{at}");
    for text in manifests(library, "ipod") {
        let value = |line: &str| line.split('"').nth(1).unwrap().to_owned();
        let path = text.lines().find(|line| line.starts_with("path = "));
        let path = value(path.unwrap());
        for line in text.lines().filter(|line| line.starts_with("name = ")) {
            let file = ipod.join(&path).join(value(line));
            assert!(file.exists(), "{at}: {}", file.display());
        }
    }
}

fn kills(convert: &str) {
    let library = six(convert);
    let base = library.root.parent().unwrap().to_owned();
    let (ipod, old, away) =
        (base.join("ipod"), base.join("old"), base.join("away"));
    copy_all(&ipod, &old);
    let before = media(&library, "ipod");
    change_all(&library);
    let foreign = ["A/Y/notes.txt", "A/S/notes.txt"];
    let (_, encodes) = sync(&library, &foreign);
    assert_eq!(encodes, usize::from(!convert.is_empty()));
    let want = media(&library, "ipod");

    // With the source unplugged, only what was begun is finished.
    let unplugged = |at: Option<u32>| {
        fs::rename(&library.root, &away).unwrap();
        let mut command = library.command(&["sync", "--yes"]);
        command.current_dir(&ipod);
        if let Some(at) = at {
            command.env("JEEVES_CRASH_AT", at.to_string());
        }
        let out = command.output().unwrap();
        fs::rename(&away, &library.root).unwrap();
        out
    };
    let mut seen = BTreeMap::new();
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(&library, at) {
            break;
        }
        let own = ipod.join(".jeeves/pending");
        let dirs = ["moves/moves.toml", "3", "4", "5", "6"];
        for dir in dirs.iter().filter(|dir| own.join(dir).exists()) {
            *seen.entry(*dir).or_insert(0) += 1;
        }
        // Dying again and again is no different.
        for again in 0..at % 4 {
            unplugged(Some(1 + (at + again) % 5));
        }
        // An encoder can still be writing to staging.
        let everything = || {
            let mut files = snapshot(&ipod);
            files.retain(|p, _| !p.starts_with(ipod.join(".jeeves/staging")));
            files
        };
        let every = everything();
        let notes = every.values().filter(|data| data.starts_with(b"mine"));
        assert_eq!(notes.count(), 2, "{at}");
        let dry = ["-C", "../ipod", "sync", "--dry-run"];
        let out = library.command(&dry).output().unwrap();
        // The new item needs the folder of the one that is being removed.
        let err = String::from_utf8(out.stderr).unwrap();
        let waits = err.contains("A/V\n") && err.contains("error: ");
        assert!(out.status.success() || waits, "{at}: {err}");
        assert!(everything() == every, "{at}");

        let out = unplugged(None);
        let err = String::from_utf8(out.stderr).unwrap();
        assert!(err.contains("isn't there"), "{at}: {err}");
        assert_eq!(err.lines().count(), 1, "{at}: {err}");
        assert_whole(&library, &at.to_string());
        // Every file is whole.
        for (path, data) in media(&library, "ipod") {
            let known = before.values().chain(want.values());
            assert!(known.into_iter().any(|d| *d == data), "{at}: {path}");
        }

        let is_made = media(&library, "ipod").contains_key("A/V/T8.mp3");
        let (ok, _, err, encoded) = run(&library, &SYNC);
        assert!(ok, "{at}: {err}");
        assert_eq!(encoded, if is_made { 0 } else { encodes }, "{at}");
        assert!(media(&library, "ipod") == want, "{at}");
        assert_synced(&library);
    }
    assert!(seen["moves/moves.toml"] > 10, "{seen:?}");
    assert!(seen.len() > 2, "{seen:?}");
}

#[test]
fn a_kill_at_any_point_with_converted_files() {
    kills(MP3);
}

#[test]
fn a_kill_at_any_point_with_copies() {
    kills("");
}

/// Kills a run at each point, and calls `then` if folders are half moved.
fn each_interruption(library: &Library, mut then: impl FnMut(u32)) {
    let ipod = library.root.join("../ipod");
    let old = library.root.join("../before");
    copy_all(&ipod, &old);
    let mut count = 0;
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(library, at) {
            break;
        }
        if ipod.join(".jeeves/pending/moves/moves.toml").exists() {
            count += 1;
            then(at);
        }
    }
    assert!(count > 5, "{count}");
}

/// Something new in the place of a folder that was moving is never touched.
#[test]
fn folders_in_the_way_after_a_crash() {
    let library = four(MP3);
    library.write("../ipod/A/X/notes.txt", "mine");
    name(&library, "x", "Y");
    name(&library, "y", "X");
    name(&library, "w", "V");
    let (mut stuck, mut free) = (0, 0);
    each_interruption(&library, |at| {
        let mut mine = Vec::new();
        for path in ["A/X", "A/Y"] {
            if !library.exists(&format!("../ipod/{path}")) {
                library.write(&format!("../ipod/{path}/T1.mp3"), "new");
                mine.push(path);
            }
        }
        for _ in 0..2 {
            let (ok, _, err, encoded) = run(&library, &SYNC);
            assert_eq!(ok, mine.is_empty(), "{at}: {err}");
            assert_eq!(encoded, 0, "{at}");
            for path in &mine {
                let text = library.read(&format!("../ipod/{path}/T1.mp3"));
                assert_eq!(text, "new", "{at}");
            }
            // The others go on.
            assert!(library.exists("../ipod/A/V/T6.mp3"), "{at}: {err}");
            let kept = library.root.join("../ipod/.jeeves/pending/moves");
            match err.contains("until `sync` can put it in its place") {
                true => stuck += 1,
                false => {
                    free += 1;
                    assert!(!kept.exists(), "{at}: {err}");
                }
            }
        }
        for path in mine {
            rm(&library, &format!("../ipod/{path}"));
        }
        let (ok, _, err, encoded) = run(&library, &SYNC);
        assert!(ok, "{at}: {err}");
        assert_eq!(encoded, 0, "{at}");
        assert_synced(&library);
        assert_same_as_new(&library, &["A/Y/notes.txt"]);
    });
    assert!(stuck > 0 && free > 0, "{stuck} {free}");
}

/// Files that were changed after a crash aren't deleted with their item, and
/// edits to one that was moving are for the next review.
#[test]
fn edits_after_a_crash() {
    let library = four(MP3);
    rm(&library, "x");
    let ipod = library.root.join("../ipod");
    let old = library.root.join("../before");
    copy_all(&ipod, &old);
    let copy = "../ipod/A/X/T1.mp3";
    let mut refused = 0;
    for at in 1.. {
        copy_all(&old, &ipod);
        if !kill(&library, at) {
            break;
        }
        if !ipod.join(".jeeves/pending/2/manifest.toml").exists()
            || !library.exists(copy)
        {
            continue;
        }
        refused += 1;
        library.write(copy, "mine");
        genre(&library, "y", &format!("G{at}"));
        let (ok, out, err, _) = run(&library, &SYNC);
        assert!(!ok);
        assert!(out.ends_with("synced 1 item\n"), "{out}");
        assert_eq!(
            err,
            "error: A/X: changed since its removal was interrupted, so move or \
             delete these files, and sync again to finish the removal: T1.mp3\n"
        );
        assert_eq!(library.read(copy), "mine");
        fs::remove_file(library.root.join(copy)).unwrap();
        let (line, _) = sync(&library, &[]);
        assert_eq!(line, "finished interrupted changes: A/X");
    }
    assert!(refused > 0);

    let library = four(MP3);
    name(&library, "x", "Q");
    each_interruption(&library, |at| {
        let copies = ["A/X", "A/Q", ".jeeves/pending/moves/2"];
        let there = copies.map(|p| format!("../ipod/{p}/T1.mp3"));
        let path = there.iter().find(|path| library.exists(path));
        library.write(path.unwrap(), "edit");
        fs::rename(&library.root, library.root.with_file_name("away")).unwrap();
        let mut command = library.command(&["sync", "--yes"]);
        command.current_dir(ipod_of(&library)).output().unwrap();
        fs::rename(library.root.with_file_name("away"), &library.root).unwrap();
        assert_eq!(library.read("../ipod/A/Q/T1.mp3"), "edit", "{at}");
        let (_, encoded) = sync(&library, &[]);
        assert_eq!(encoded, 1);
    });
}

/// A damaged list says how to go on, and nothing else happens.
#[test]
fn a_damaged_list_of_moves() {
    let library = four(MP3);
    name(&library, "x", "Q");
    let mut count = 0;
    each_interruption(&library, |at| {
        let list = "../ipod/.jeeves/pending/moves/moves.toml";
        library.write(list, ["", "step = \"col", "\0"][at as usize % 3]);
        let _ = fs::remove_dir_all(ipod_of(&library).join(".jeeves/staging"));
        let before = snapshot(&ipod_of(&library));
        for args in [&SYNC[..], &["-C", "../ipod", "sync", "--dry-run"]] {
            let (ok, out, err, _) = run(&library, args);
            assert_eq!((ok, &out[..]), (false, ""));
            assert!(err.contains("moves.toml: is damaged"), "{err}");
        }
        assert_eq!(snapshot(&ipod_of(&library)), before);
        count += 1;
        if count == 1 {
            let config = library.read(CONFIG);
            rm(&library, "../ipod");
            library.write(CONFIG, config);
            library.jeeves(&SYNC).unwrap();
            assert_synced(&library);
        }
    });
}

/// A folder that was deleted here is made again where it belongs by now.
#[test]
fn a_moved_item_that_was_deleted_here() {
    let library = four(MP3);
    name(&library, "x", "Y");
    name(&library, "y", "X");
    rm(&library, "../ipod/A/X");
    let (_, encoded) = sync(&library, &[]);
    assert_eq!(encoded, 2);
    // Nothing is left of one that is removed.
    rm(&library, "w");
    rm(&library, "../ipod/A/W");
    let (line, _) = sync(&library, &[]);
    assert_eq!(line, "A/W: remove this item with 0 files");
    assert!(Path::new(&ipod_of(&library)).join("A/X/T3.mp3").exists());
}
