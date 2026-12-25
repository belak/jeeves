//! Edits, updates, and removes, on generated media.

mod common;

use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::os::unix::process::ExitStatusExt;

use common::musicbrainz::{ID, OTHER, Server, release};
use common::{ALBUM, Library, MUSIC, settled, snapshot};

const IMPORTED: &str = "The Band & Guest/Test Release (2001)";

fn imported(server: &Server) -> Library {
    let library = Library::new(MUSIC);
    library.flac("../rip/1-01 a.flac", 1, &[]);
    library.flac("../rip/1-02 b.flac", 2, &[]);
    library.flac("../rip/2-01 c.flac", 3, &[]);
    let args = ["import", "--yes", "--metadata", ID, "../rip"];
    server.run(&library, &args).unwrap();
    library
}

fn overrides(library: &Library, item: &str) -> String {
    library.read(&format!("{item}/.jeeves/overrides.toml"))
}

/// Writes a script to use as the editor. It gets the file's path as $1, and
/// keeps a copy of what it was shown.
fn editor(library: &Library, script: &str) -> String {
    library.write(
        "../editor",
        format!("#!/bin/sh\ncp \"$1\" \"$0.shown\"\n{script}\n"),
    );
    let path = library.root.join("../editor").canonicalize().unwrap();
    fs::set_permissions(&path, fs::Permissions::from_mode(0o755)).unwrap();
    path.to_str().unwrap().to_owned()
}

fn edit(
    library: &Library,
    script: &str,
    args: &[&str],
) -> Result<String, String> {
    let out = library
        .command(&[&["edit"], args].concat())
        .env("VISUAL", editor(library, script))
        .env("TMPDIR", library.root.join(".."))
        .output()
        .unwrap();
    match out.status.success() {
        true => Ok(String::from_utf8(out.stdout).unwrap()),
        false => Err(String::from_utf8(out.stderr).unwrap()),
    }
}

/// Turns a line of the reference into an override.
fn uncomment(field: &str, value: &str) -> String {
    format!(
        "awk -v v='{field} = {value}' \
         '!done && /^#= {field} = / {{ print v; done = 1; next }} 1' \
         \"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\""
    )
}

#[test]
fn edit_overrides_a_field() {
    let library = settled();
    let out =
        edit(&library, &uncomment("genre", "\"Jazz\""), &["--yes", ALBUM])
            .unwrap();
    assert!(out.contains("  genre:\n    + Jazz\n"), "{out}");
    assert_eq!(
        overrides(&library, ALBUM),
        "[item]   # the whole item\ngenre = \"Jazz\"\n"
    );
    library.assert_settled();
    let path = format!("{ALBUM}/01. So What.flac");
    assert!(library.tags(&path).contains(&"GENRE=Jazz".into()));

    // The next edit shows it, and saving without changes does nothing.
    let before = snapshot(&library.root);
    let out = edit(&library, "", &["--yes", ALBUM]).unwrap();
    assert_eq!(out, "no changes\n");
    assert_eq!(snapshot(&library.root), before);
    let shown = library.read("../editor.shown");
    for line in [
        "#= genre is only set here",
        "#= album = \"Kind of Blue\"   # from musicbrainz",
        "#= year is 1959, which is calculated",
        "#= lyrics = \"\"   # not set",
        "[file.\"1-02\"]   #= 02. Blue in Green.flac",
        "#= title = \"Blue in Green\"   # from musicbrainz",
    ] {
        assert!(shown.contains(&format!("{line}\n")), "{line}: {shown}");
    }
}

#[test]
fn edit_can_rename_and_keeps_comments() {
    let library = settled();
    let path = format!("{ALBUM}/.jeeves/overrides.toml");
    let mine = "# mine\n[file.\"1-02\"]  # hm\n  composer='B'   # sure\n";
    library.write(&path, mine);
    library.fix(ALBUM);
    let script = "printf '%s\\n' '' '[names]' 'album = \"KoB\"' >> \"$1\"";
    let out = edit(&library, script, &["--yes", ALBUM]).unwrap();
    assert!(out.contains("edited Miles Davis/KoB (1959)\n"), "{out}");
    let text = overrides(&library, "Miles Davis/KoB (1959)");
    assert_eq!(text, format!("{mine}\n[names]\nalbum = \"KoB\"\n"));
    library.assert_settled();
}

#[test]
fn edit_refuses_what_is_wrong_and_keeps_the_text() {
    let library = settled();
    let before = snapshot(&library.root);
    let script = "echo 'gerne = \"Jazz\"' > \"$1\"";
    let err = edit(&library, script, &["--yes", ALBUM]).unwrap_err();
    assert!(err.contains("unknown key: gerne"), "{err}");
    let kept = err.split_once("kept in ").unwrap().1.trim();
    assert_eq!(fs::read_to_string(kept).unwrap(), "gerne = \"Jazz\"\n");
    assert_eq!(snapshot(&library.root), before);

    // Overrides that are already wrong can still be edited.
    let path = format!("{ALBUM}/.jeeves/overrides.toml");
    library.write(&path, "[item\n");
    let script = "echo '[item]' > \"$1\"";
    edit(&library, script, &["--yes", ALBUM]).unwrap();
    assert_eq!(library.read("../editor.shown"), "[item\n");
    library.assert_settled();
}

#[test]
fn an_editor_that_fails_changes_nothing() {
    let library = settled();
    let before = snapshot(library.root.parent().unwrap()).len();
    let err = edit(&library, "exit 1", &["--yes", ALBUM]).unwrap_err();
    assert!(err.contains("the editor failed"), "{err}");
    // Only the editor and what it was shown are new.
    let after = snapshot(library.root.parent().unwrap()).len();
    assert_eq!(after, before + 2);
}

#[test]
fn edit_without_approval_changes_nothing() {
    let library = settled();
    let before = snapshot(&library.root);
    let script = uncomment("genre", "\"Jazz\"");
    let out = edit(&library, &script, &["--dry-run", ALBUM]).unwrap();
    assert!(out.contains("+ Jazz"), "{out}");
    let err = edit(&library, &script, &[ALBUM]).unwrap_err();
    assert!(err.contains("without a terminal"), "{err}");
    assert_eq!(snapshot(&library.root), before);
}

#[test]
fn update_offers_new_values_and_keeps_overrides() {
    let server = Server::new();
    let library = imported(&server);
    assert_eq!(
        server.run(&library, &["update", "--yes"]).unwrap(),
        "no changes\n"
    );

    let path = format!("{IMPORTED}/.jeeves/overrides.toml");
    library.write(
        &path,
        "[item]\ndate = \"2001\"\noriginal_date = \"1998\"\n\n\
         [file.\"1-01\"]  # mine\ntitle = \"Mine\"\ncomposer = \"C\"\n",
    );
    library.fix(".");
    server.set(
        ID,
        &release()
            .replace("\"date\": \"2001-05-02\"", "\"date\": \"2001\"")
            .replace("\"1999\"", "\"1997\"")
            .replace("\"First\"", "\"First!\"")
            .replace("\"Second\"", "\"Second!\""),
    );

    let before = snapshot(&library.root);
    let out = server.run(&library, &["update", "--dry-run"]).unwrap();
    assert_eq!(snapshot(&library.root), before);
    for part in [
        "    - Second\n    + Second!\n",
        "  date: override removed, since the new metadata says the same\n",
        "  original_date: override kept, though the metadata changed to\n\
         \x20     1997\n",
        "  1-01 title: override kept, though the metadata changed to\n\
         \x20     First!\n",
    ] {
        assert!(out.contains(part), "{part}: {out}");
    }
    assert!(!out.contains("composer"), "{out}");

    let out = server.run(&library, &["update", "--yes"]).unwrap();
    assert!(out.ends_with("updated 1 item\n"), "{out}");
    library.assert_settled();
    assert_eq!(
        overrides(&library, IMPORTED),
        "[item]\noriginal_date = \"1998\"\n\n\
         [file.\"1-01\"]  # mine\ntitle = \"Mine\"\ncomposer = \"C\"\n"
    );
    assert!(library.exists(&format!("{IMPORTED}/1.02. Second!.flac")));
    let out = server.run(&library, &["update", "--yes"]).unwrap();
    assert_eq!(out, "no changes\n");
}

#[test]
fn update_never_brings_back_a_file() {
    let server = Server::new();
    let library = imported(&server);
    let file = format!("{IMPORTED}/1.02. Second.flac");
    library.jeeves(&["rm", "--yes", &file]).unwrap();
    library.fix(".");
    server.set(ID, &release().replace("\"First\"", "\"First!\""));
    server.run(&library, &["update", "--yes"]).unwrap();
    library.assert_settled();
    let lock = library.read(&format!("{IMPORTED}/.jeeves/lock.toml"));
    assert!(!lock.contains("1-02"), "{lock}");
}

#[test]
fn update_survives_a_deleted_entry_and_a_missing_track() {
    let server = Server::new();
    let library = imported(&server);
    let before = snapshot(&library.root);
    server.delete(ID);
    let out = server.run(&library, &["update", "--yes"]).unwrap();
    assert!(out.contains("warning: "), "{out}");
    assert!(out.contains("doesn't exist"), "{out}");

    // This one has no second disc.
    let args = ["update", "--yes", "--metadata", OTHER];
    let err = server.run(&library, &args).unwrap_err();
    assert!(err.contains("no match: 2.01. Third.flac"), "{err}");
    assert_eq!(snapshot(&library.root), before);
}

#[test]
fn update_switches_to_another_release() {
    let server = Server::new();
    let library = imported(&server);
    let third = format!("{IMPORTED}/2.01. Third.flac");
    library.jeeves(&["rm", "--yes", &third]).unwrap();
    let args = ["update", "--yes", "--metadata", OTHER];
    server.run(&library, &args).unwrap();
    library.assert_settled();
    let item = "The Band/Test Release (1999)";
    assert!(library.exists(&format!("{item}/02. Other.flac")));
    let lock = library.read(&format!("{item}/.jeeves/lock.toml"));
    assert!(lock.contains(&format!("musicbrainz:{OTHER}")), "{lock}");
    assert!(lock.contains("metadata_id = \"ot-2\""), "{lock}");
}

#[test]
fn a_kill_while_updating_is_recovered_from() {
    let mut at = 0;
    loop {
        at += 1;
        let server = Server::new();
        let library = imported(&server);
        let path = format!("{IMPORTED}/.jeeves/overrides.toml");
        library.write(&path, "[item]\ndate = \"2002\"\n");
        library.fix(".");
        let item = "The Band & Guest/Test Release (2002)";
        let new = release()
            .replace("2001-05-02", "2002")
            .replace("\"Second\"", "\"Second!\"");
        server.set(ID, &new);
        let out = server
            .command(&library, &["update", "--yes"])
            .env("JEEVES_CRASH_AT", at.to_string())
            .output()
            .unwrap();
        let done = out.status.success();
        assert!(done || out.status.signal() == Some(9), "{at}");
        // Whatever was left, going on ends up in the same place.
        library.jeeves(&["fix", "--yes"]).unwrap();
        server.run(&library, &["update", "--yes"]).unwrap();
        library.assert_settled();
        assert!(library.exists(&format!("{item}/1.02. Second!.flac")));
        if done {
            break;
        }
    }
    assert!(at > 6, "only {at} crash points");
}

/// The first file has the overrides the second one's follow.
fn with_overrides() -> Library {
    let library = settled();
    library.write(
        &format!("{ALBUM}/.jeeves/overrides.toml"),
        "# mine\n[file.\"1-01\"]\ncomposer = \"A\"\n\n\
         # his\n[file.\"1-02\"]\ncomposer = \"B\"\n",
    );
    library.fix(".");
    library
}

fn assert_removed(library: &Library) {
    assert!(!library.exists(&format!("{ALBUM}/01. So What.flac")));
    let lock = library.read(&format!("{ALBUM}/.jeeves/lock.toml"));
    assert!(!lock.contains("1-01") && lock.contains("1-02"), "{lock}");
    assert_eq!(
        overrides(library, ALBUM),
        "# mine\n\n# his\n[file.\"1-02\"]\ncomposer = \"B\"\n"
    );
    // Only the number of tracks is left to correct.
    let out = library.run(ALBUM).unwrap();
    assert!(out.contains("1 change, 1 not shown"), "{out}");
    library.fix(".");
}

#[test]
fn rm_removes_all_there_is_of_a_file() {
    let library = with_overrides();
    let path = format!("{ALBUM}/01. So What.flac");
    let before = snapshot(&library.root);
    let out = library.jeeves(&["rm", "--dry-run", &path]).unwrap();
    assert!(
        out.contains("1-01 removed:\n    - 01. So What.flac\n"),
        "{out}"
    );
    library.jeeves(&["rm", &path]).unwrap_err();
    assert_eq!(snapshot(&library.root), before);

    library.jeeves(&["rm", "--yes", &path]).unwrap();
    assert_removed(&library);
}

#[test]
fn rm_works_when_the_file_is_gone() {
    let library = with_overrides();
    let path = format!("{ALBUM}/01. So What.flac");
    fs::remove_file(library.root.join(&path)).unwrap();
    library.run(ALBUM).unwrap_err();
    library.jeeves(&["rm", "--yes", &path]).unwrap();
    assert_removed(&library);
}

#[test]
fn a_kill_while_removing_is_recovered_from() {
    let path = format!("{ALBUM}/01. So What.flac");
    let mut at = 0;
    loop {
        at += 1;
        let library = with_overrides();
        let out = library
            .command(&["rm", "--yes", &path])
            .env("JEEVES_CRASH_AT", at.to_string())
            .output()
            .unwrap();
        if out.status.success() {
            break;
        }
        assert_eq!(out.status.signal(), Some(9), "{at}");
        // Unless it was done, it can be done again.
        let lock = library.read(&format!("{ALBUM}/.jeeves/lock.toml"));
        if lock.contains("1-01") {
            library.jeeves(&["rm", "--yes", &path]).unwrap();
        }
        assert_removed(&library);
    }
    assert!(at > 4, "only {at} crash points");
}

#[test]
fn rm_refuses_what_it_does_not_manage() {
    let library = settled();
    library.write(&format!("{ALBUM}/rip.log"), "log");
    let first = format!("{ALBUM}/01. So What.flac");
    let second = format!("{ALBUM}/02. Blue in Green.flac");
    let before = snapshot(&library.root);
    for (paths, problem) in [
        (vec![format!("{ALBUM}/rip.log")], "not in the lockfile"),
        (vec!["Miles Davis/x.flac".into()], "not a file of an item"),
        (vec![ALBUM.to_owned()], "not a file of an item"),
        (vec![first, second], "delete the folder instead"),
    ] {
        let paths = paths.iter().map(String::as_str);
        let args: Vec<_> = ["rm", "--yes"].into_iter().chain(paths).collect();
        let err = library.jeeves(&args).unwrap_err();
        assert!(err.contains(problem), "{problem}: {err}");
    }
    assert_eq!(snapshot(&library.root), before);
}
