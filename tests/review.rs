//! Edits overrides from the review of an import, in a terminal and with a
//! script as the editor.

mod common;

use std::collections::BTreeMap;
use std::fs;
use std::path::{Path, PathBuf};

use common::musicbrainz::{ID, Server, release};
use common::{Library, MUSIC, editor, front, jpeg, snapshot, uncomment};

const ITEM: &str = "The Band & Guest/Test Release (2001)";
const IMPORT: [&str; 4] = ["import", "--metadata", ID, "../rip"];
const FILES: [&str; 3] = ["1-01 a.flac", "1-02 b.flac", "2-01 c.flac"];
const NAMES: [&str; 3] =
    ["1.01. First.flac", "1.02. Second.flac", "2.01. Third.flac"];
const JAZZ: &str = "[item]   # the whole item\ngenre = \"Jazz\"\n";
const TOO_LONG: &str = "bytes, over the limit of 200";

fn rip(config: &str) -> Library {
    let library = Library::new(config);
    for (i, name) in FILES.iter().enumerate() {
        library.flac(&format!("../rip/{name}"), i as i16 + 1, &[]);
    }
    fs::create_dir(library.root.join("../tmp")).unwrap();
    library
}

/// A server whose release has a first title that is too long for a file name.
fn long_title() -> Server {
    let server = Server::new();
    let title = format!("\"{}\"", "x".repeat(250));
    server.set(ID, &release().replace("\"First\"", &title));
    server
}

/// Runs a command in a terminal and types `answers`. The editor runs the next
/// of these scripts each time, and keeps what it was shown.
fn type_with(
    server: &Server,
    library: &Library,
    args: &[&str],
    scripts: &[&str],
    answers: &str,
) -> String {
    let mut script = String::from(
        "n=$(($(cat \"$0.runs\" 2>/dev/null || echo 0) + 1))\n\
         echo $n > \"$0.runs\"\ncp \"$1\" \"$0.shown$n\"\ncase $n in\n",
    );
    for (i, text) in scripts.iter().enumerate() {
        script += &format!("{})\n{text}\n;;\n", i + 1);
    }
    script += "*) exit 9;;\nesac";
    let path = editor(library, &script);
    let _ = fs::remove_file(library.root.join("../editor.runs"));
    let tmp = library.root.join("../tmp");
    let env = [
        ("TERM", "xterm-256color"),
        ("VISUAL", &path),
        ("TMPDIR", tmp.to_str().unwrap()),
    ];
    let out = server.type_in(library, &env, args, answers);
    assert_eq!(runs(library), scripts.len(), "{out}");
    out
}

/// How often the editor ran.
fn runs(library: &Library) -> usize {
    match library.exists("../editor.runs") {
        true => library.read("../editor.runs").trim().parse().unwrap(),
        false => 0,
    }
}

fn shown(library: &Library, run: usize) -> String {
    library.read(&format!("../editor.shown{run}"))
}

fn append(text: &str) -> String {
    format!("cat >> \"$1\" <<'END'\n{text}\nEND")
}

fn overrides(library: &Library, item: &str) -> String {
    library.read(&format!("{item}/.jeeves/overrides.toml"))
}

fn temporary(library: &Library) -> BTreeMap<PathBuf, Vec<u8>> {
    snapshot(&library.root.join("../tmp"))
}

/// The text that a command says it kept, which is all it left. Removes it.
fn kept(library: &Library, out: &str) -> String {
    let path = Path::new(out.split_once("kept in ").unwrap().1.trim());
    let text = fs::read_to_string(path).unwrap();
    assert_eq!(temporary(library).len(), 1);
    fs::remove_dir_all(path.parent().unwrap()).unwrap();
    text
}

/// Checks that the library has nothing new, and that no text was left behind.
fn assert_nothing(library: &Library, before: &BTreeMap<PathBuf, Vec<u8>>) {
    assert_eq!(snapshot(&library.root), *before);
    assert!(!library.exists(".jeeves/import"));
    assert!(temporary(library).is_empty());
}

fn covers(library: &Library, item: &str) -> [Vec<String>; 3] {
    NAMES.map(|name| library.covers(&format!("{item}/{name}")))
}

#[test]
fn a_title_that_is_too_long_can_be_overridden() {
    let (library, server) = (rip(MUSIC), long_title());
    let input = snapshot(&library.root.join("../rip"));
    let mine = "[file.\"1-01\".names]  # too long\ntitle = \"Short\"";
    // The first edit doesn't help.
    let scripts = [&uncomment("genre", "\"Jazz\"")[..], &append(mine)];
    let out = type_with(&server, &library, &IMPORT, &scripts, "\ny\ny\n");
    assert_eq!(out.matches(TOO_LONG).count(), 2, "{out}");
    assert_eq!(out.matches("Edit the overrides? [Y/n]").count(), 2, "{out}");
    assert_eq!(out.matches("Import this?").count(), 1, "{out}");
    assert!(out.contains(&format!("imported {ITEM}\n")), "{out}");

    let title = "x".repeat(250);
    let line = format!("#= title = \"{title}\"   # from musicbrainz\n");
    assert!(shown(&library, 1).contains(&line));
    assert!(shown(&library, 2).contains("\ngenre = \"Jazz\"\n"));
    assert_eq!(
        overrides(&library, ITEM),
        format!("[item]   # the whole item\ngenre = \"Jazz\"\n{mine}\n")
    );
    let tags = library.tags(&format!("{ITEM}/1.01. Short.flac"));
    assert!(tags.contains(&format!("TITLE={title}")), "{tags:?}");
    assert!(temporary(&library).is_empty());
    assert_eq!(snapshot(&library.root.join("../rip")), input);
    library.assert_settled();
}

#[test]
fn an_error_that_is_not_solved_imports_nothing() {
    let (library, server) = (rip(MUSIC), long_title());
    let before = snapshot(&library.root);
    for answers in ["n\n", "\x04"] {
        let out = type_with(&server, &library, &IMPORT, &[], answers);
        assert_eq!(out.matches(TOO_LONG).count(), 1, "{out}");
        assert_nothing(&library, &before);
    }

    // What was typed isn't lost.
    let script = uncomment("genre", "\"Jazz\"");
    let out = type_with(&server, &library, &IMPORT, &[&script], "y\nn\n");
    let kept = out.split_once("kept in ").unwrap().1.trim();
    let kept = fs::read_to_string(kept).unwrap();
    assert_eq!(kept, "[item]   # the whole item\ngenre = \"Jazz\"\n");
    assert_eq!(snapshot(&library.root), before);
}

#[test]
fn other_names_that_cannot_be_used_can_be_overridden() {
    // Two that are the same.
    let (library, server) = (rip(MUSIC), Server::new());
    let fixed = "sed -i.old 's/^number = 2$/number = 1/' \"$1\"\n\
                 rm \"$1.old\"";
    let same = "awk '/^\\[file.\"1-01\"\\]/ \
                 { print; print \"number = 2\\ntitle = \\\"Second\\\"\"; next } \
                 1' \"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\"";
    let scripts = [same, fixed];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ny\ny\n");
    assert!(out.contains("1-01 and 1-02 would both be named"), "{out}");
    assert!(
        library.exists(&format!("{ITEM}/1.01. Second.flac")),
        "{out}"
    );
    library.assert_settled();

    // A folder that exists.
    let before = snapshot(&library.root.join(ITEM));
    let other = append("[names]\nalbum = \"Another\"");
    let out = type_with(&server, &library, &IMPORT, &[&other], "y\ny\n");
    assert!(out.contains("the folder it needs already exists"), "{out}");
    assert!(library.exists("The Band & Guest/Another (2001)"), "{out}");
    assert_eq!(snapshot(&library.root.join(ITEM)), before);
    library.assert_settled();

    // An empty one.
    let library = rip(MUSIC);
    server.set(ID, &release().replace("\"Test Release\"", "\"\""));
    let title = uncomment("album", "\"Named\"");
    let out = type_with(&server, &library, &IMPORT, &[&title], "y\ny\n");
    assert!(library.exists("The Band & Guest/Named (2001)"), "{out}");
    library.assert_settled();
}

/// A rip whose files have covers of their own, and a larger one in the
/// archive.
fn with_covers(config: &str) -> (Library, Server, [Vec<u8>; 3], Vec<u8>) {
    let (library, server) = (rip(config), Server::new());
    let own = [1, 2, 3].map(|seed| jpeg(200, 200, seed));
    for (name, image) in FILES.iter().zip(&own) {
        let picture = [("Front Cover", &image[..])];
        library.embed(&format!("../rip/{name}"), &picture);
    }
    let archived = jpeg(500, 500, 9);
    server.set_cover(ID, &archived);
    (library, server, own, archived)
}

const TRACK: &str = "[normalize]\nart = \"track\"";
const DELETE_ART: &str =
    "grep -v '^art = ' \"$1\" > \"$1.new\"; mv \"$1.new\" \"$1\"";

#[test]
fn track_art_keeps_each_cover() {
    let (library, server, own, archived) = with_covers(MUSIC);
    let track = append(TRACK);
    let out = type_with(&server, &library, &IMPORT, &[&track], "e\ny\n");
    let (first, second) = out.split_once("Import this?").unwrap();
    assert!(first.contains("+ 500x500 JPEG"), "{out}");
    assert!(!second.contains("500x500"), "{out}");
    assert_eq!(covers(&library, ITEM), [0, 1, 2].map(|i| front(&own[i])));
    assert!(!library.exists(&format!("{ITEM}/cover.jpg")));
    assert_eq!(overrides(&library, ITEM), format!("{TRACK}\n"));
    library.assert_settled();

    // Changing it back uses the image that was downloaded before.
    let (library, server) = (with_covers(MUSIC).0, server);
    let asked = server.cover_requests().len();
    let scripts = [&track[..], DELETE_ART];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ne\ny\n");
    assert!(out.contains("imported "), "{out}");
    assert_eq!(server.cover_requests().len(), asked);
    assert_eq!(asked, 3, "the listing, a redirect, and the image");
    assert_eq!(covers(&library, ITEM), [(); 3].map(|()| front(&archived)));
    let kept = fs::read(library.root.join(ITEM).join("cover.jpg")).unwrap();
    assert!(kept == archived);
    library.assert_settled();
}

#[test]
fn the_archive_is_only_asked_when_needed() {
    let config = format!("{MUSIC}\n{TRACK}\n");
    let (library, server, own, archived) = with_covers(&config);
    type_with(&server, &library, &IMPORT, &[], "n\n");
    assert_eq!(server.cover_requests(), [""; 0]);

    let album = append("[normalize]\nart = \"album\"");
    let track = "sed -i.old 's/\"album\"$/\"track\"/' \"$1\"; rm \"$1.old\"";
    let back = "sed -i.old 's/\"track\"$/\"album\"/' \"$1\"; rm \"$1.old\"";
    let scripts = [&album, track, back];
    type_with(&server, &library, &IMPORT, &scripts, "e\ne\ne\ny\n");
    assert_eq!(server.cover_requests().len(), 3);
    assert_eq!(covers(&library, ITEM), [(); 3].map(|()| front(&archived)));
    assert_ne!(front(&archived), front(&own[0]));
    library.assert_settled();
}

#[test]
fn a_chosen_cover_and_track_art() {
    let (library, server, own, _) = with_covers(MUSIC);
    let chosen = jpeg(300, 300, 7);
    library.write("../own.jpg", &chosen);
    let args = [&IMPORT[..], &["--cover", "../own.jpg"]].concat();
    let problem = "error: ../own.jpg: can't be the cover, since art is";
    let track = append(TRACK);
    let scripts = [&track[..], DELETE_ART];
    let out = type_with(&server, &library, &args, &scripts, "e\ny\ny\n");
    assert_eq!(out.matches(problem).count(), 1, "{out}");
    assert_eq!(covers(&library, ITEM), [(); 3].map(|()| front(&chosen)));
    assert_eq!(server.cover_requests(), [""; 0]);
    library.assert_settled();

    // The library's setting can be overridden too.
    let library = with_covers(&format!("{MUSIC}\n{TRACK}\n")).0;
    library.write("../own.jpg", &chosen);
    let album = append("[normalize]\nart = \"album\"");
    let out = type_with(&server, &library, &args, &[&album], "y\ny\n");
    assert_eq!(out.matches(problem).count(), 1, "{out}");
    assert_eq!(covers(&library, ITEM), [(); 3].map(|()| front(&chosen)));
    library.assert_settled();

    // A damaged cover file isn't needed for track art.
    let library = with_covers(MUSIC).0;
    let mut cut = jpeg(900, 900, 1);
    cut.truncate(cut.len() / 2);
    library.write("../rip/cover.jpg", cut);
    let out = type_with(&server, &library, &IMPORT, &[&track], "y\ny\n");
    assert!(out.contains("can't read the cover cover.jpg"), "{out}");
    assert_eq!(covers(&library, ITEM), [0, 1, 2].map(|i| front(&own[i])));
    library.assert_settled();
}

#[test]
fn edits_add_up() {
    let (library, server) = (rip(MUSIC), Server::new());
    let disc = "awk '{ print } /^\\[file.\"2-01\"\\]/ { print \"disc = 3\" }' \
                \"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\"";
    let genre = uncomment("genre", "\"Jazz\"   # sure");
    let scripts = [disc, &genre];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ne\ny\n");
    assert_eq!(out.matches("Import this?").count(), 3, "{out}");
    assert_eq!(out.matches("    + Jazz\n").count(), 1, "{out}");

    let first = shown(&library, 1);
    assert!(
        first.contains("#= discs = 2   # from musicbrainz\n"),
        "{first}"
    );
    assert!(first.contains("[file.\"1-01\"]   #= 1.01. First.flac\n"));
    let second = shown(&library, 2);
    assert!(second.contains("#= discs = 3   # calculated\n"), "{second}");
    assert!(second.contains("#= disc is overridden here, and is 2 in"));
    let text = overrides(&library, ITEM);
    assert!(text.contains("genre = \"Jazz\"   # sure\n"), "{text}");
    assert!(text.contains("\ndisc = 3\n"), "{text}");
    assert!(!text.contains("#="), "{text}");
    let tags = library.tags(&format!("{ITEM}/3.01. Third.flac"));
    for tag in ["GENRE=Jazz", "DISCNUMBER=3", "DISCTOTAL=3"] {
        assert!(tags.contains(&tag.into()), "{tag}: {tags:?}");
    }
    assert_eq!(server.requests().len(), 1);
    library.assert_settled();

    // `jeeves edit` agrees.
    let out = type_with(&server, &library, &["edit", ITEM], &[""], "");
    assert_eq!(out, "no changes\n");
    let third = shown(&library, 1);
    assert!(third.contains("#= discs = 3   # calculated\n"), "{third}");
}

#[test]
fn text_that_is_wrong_can_be_corrected() {
    let (library, server) = (rip(MUSIC), Server::new());
    let before = snapshot(&library.root);
    let wrong = "echo 'gerne = \"Jazz\"' > \"$1\"";
    let right = "printf '%s\\n' '# mine' '[item]' 'genre = \"Jazz\"' > \"$1\"";
    let again = "Edit it again? [Y/n]";

    for answers in ["e\nn\n", "e\n\x04"] {
        let out = type_with(&server, &library, &IMPORT, &[wrong], answers);
        assert!(out.contains("error: overrides.toml: unknown key: gerne"));
        let kept = out.split_once("kept in ").unwrap().1.trim();
        let text = fs::read_to_string(kept).unwrap();
        assert_eq!(text, "gerne = \"Jazz\"\n");
        assert_eq!(snapshot(&library.root), before);
    }
    // Nor does it get lost if the editor fails after that.
    let broken = "echo > \"$1\"; exit 1";
    let scripts = [wrong, broken];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ny\n");
    let kept = out.split_once("kept in ").unwrap().1.trim();
    assert_eq!(fs::read_to_string(kept).unwrap(), "gerne = \"Jazz\"\n");

    let scripts = [wrong, "echo '[item' > \"$1\"", right];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\n\ny\ny\n");
    assert_eq!(out.matches(again).count(), 2, "{out}");
    assert_eq!(shown(&library, 2), "gerne = \"Jazz\"\n");
    assert_eq!(shown(&library, 3), "[item\n");
    let text = overrides(&library, ITEM);
    assert_eq!(text, "# mine\n[item]\ngenre = \"Jazz\"\n");
    library.assert_settled();
}

#[test]
fn turning_down_an_edited_import_keeps_the_text() {
    let (library, server) = (rip(MUSIC), Server::new());
    let before = snapshot(&library.root);
    let genre = uncomment("genre", "\"Jazz\"");
    for answers in ["e\nn\n", "EDIT\nNo\n", "e\n\x04"] {
        let out = type_with(&server, &library, &IMPORT, &[&genre], answers);
        assert!(out.contains("    + Jazz\n"), "{out}");
        assert!(out.contains("nothing was changed\nyour edit is kept in "));
        assert_eq!(kept(&library, &out), JAZZ);
        assert_nothing(&library, &before);
    }
}

#[test]
fn enter_imports() {
    let (library, server) = (rip(MUSIC), Server::new());
    let out = type_with(&server, &library, &IMPORT, &[], "\n");
    assert_eq!(out.matches("Import this? [Y/n/e] ").count(), 1, "{out}");
    assert!(out.contains(&format!("imported {ITEM}\n")), "{out}");
    library.assert_settled();
}

#[test]
fn no_or_the_end_of_input_imports_nothing() {
    let (library, server) = (rip(MUSIC), Server::new());
    let before = snapshot(&library.root);
    for answers in ["n\n", "\x04"] {
        let out = type_with(&server, &library, &IMPORT, &[], answers);
        assert_eq!(out.matches("Import this?").count(), 1, "{out}");
        assert!(out.ends_with("nothing was changed\n"), "{out}");
        assert_nothing(&library, &before);
    }
}

#[test]
fn an_answer_that_is_not_recognized_is_asked_for_again() {
    let (library, server) = (rip(MUSIC), long_title());
    let before = snapshot(&library.root);
    let out = type_with(&server, &library, &IMPORT, &[], "e\nNO\n");
    assert_eq!(out.matches("Edit the overrides?").count(), 2, "{out}");
    assert_eq!(out.matches("answer yes or no\n").count(), 1, "{out}");
    assert_nothing(&library, &before);

    let server = Server::new();
    let out = type_with(&server, &library, &IMPORT, &[], "yess\n\x04");
    assert_eq!(out.matches("Import this?").count(), 2, "{out}");
    assert!(out.ends_with("nothing was changed\n"), "{out}");
    assert_nothing(&library, &before);

    let genre = uncomment("genre", "\"Jazz\"");
    let answers = "e\nq\nYES\n";
    let out = type_with(&server, &library, &IMPORT, &[&genre], answers);
    assert_eq!(out.matches("Import this?").count(), 3, "{out}");
    assert_eq!(out.matches("answer yes, no, or edit\n").count(), 1, "{out}");
    assert_eq!(overrides(&library, ITEM), JAZZ);
    library.assert_settled();

    // Other questions have nothing to edit, and Enter means no.
    let before = snapshot(&library.root);
    let album = uncomment("album", "\"Named\"");
    let edit = ["edit", ITEM];
    let out = type_with(&server, &library, &edit, &[&album], "e\n\n");
    assert_eq!(
        out.matches("Make these changes? [y/N] ").count(),
        2,
        "{out}"
    );
    assert!(kept(&library, &out).contains("album = \"Named\""));
    assert_nothing(&library, &before);
}

#[test]
fn a_file_that_the_editor_deletes_is_written_again() {
    let (library, server) = (rip(MUSIC), Server::new());
    let before = snapshot(&library.root);
    let genre = uncomment("genre", "\"Jazz\"");
    let delete = "rm \"$1\"";
    let scripts = [&genre[..], delete];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ne\n");
    assert_eq!(kept(&library, &out), shown(&library, 2));
    assert!(shown(&library, 2).contains("\ngenre = \"Jazz\"\n"));
    assert_nothing(&library, &before);

    // What can't be read as text is still what the user saved.
    let binary = "printf '\\377' > \"$1\"";
    let scripts = [&genre[..], binary];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ne\n");
    let path = out.split_once("kept in ").unwrap().1.trim();
    assert_eq!(fs::read(path).unwrap(), b"\xff");
    fs::remove_dir_all(Path::new(path).parent().unwrap()).unwrap();

    type_with(&server, &library, &IMPORT, &[&genre], "e\ny\n");
    let before = snapshot(&library.root);
    let edit = ["edit", ITEM];
    let wrong = "echo 'gerne = \"Jazz\"' > \"$1\"";
    let out = type_with(&server, &library, &edit, &[wrong, delete], "y\n");
    assert_eq!(kept(&library, &out), "gerne = \"Jazz\"\n");
    assert_nothing(&library, &before);
}

#[test]
fn a_kill_after_an_edit_leaves_all_or_nothing() {
    let mut at = 0;
    loop {
        at += 1;
        let (library, server) = (rip(MUSIC), Server::new());
        let genre = uncomment("genre", "\"Jazz\"");
        let path = editor(&library, &genre);
        let crash = at.to_string();
        let env = [
            ("TERM", "xterm-256color"),
            ("VISUAL", &path[..]),
            ("JEEVES_CRASH_AT", &crash),
        ];
        let out = server.type_in(&library, &env, &IMPORT, "e\ny\n");
        if library.exists(ITEM) {
            library.jeeves(&["fix", "--yes"]).unwrap();
            assert!(overrides(&library, ITEM).contains("genre = \"Jazz\""));
            library.assert_settled();
        } else {
            library.assert_settled();
        }
        if out.contains("imported ") {
            break;
        }
    }
    assert!(at > 4, "only {at} crash points");
}

#[test]
fn an_edit_that_changes_nothing() {
    let (library, server) = (rip(MUSIC), Server::new());
    let scripts = ["exit 1", ""];
    let out = type_with(&server, &library, &IMPORT, &scripts, "e\ne\ny\n");
    assert!(out.contains("error: the editor failed"), "{out}");
    assert!(out.contains("no changes to the overrides\n"), "{out}");
    assert_eq!(out.matches("Import this?").count(), 3, "{out}");
    assert!(out.contains("imported "), "{out}");
    assert!(!library.exists(&format!("{ITEM}/.jeeves/overrides.toml")));
    assert!(temporary(&library).is_empty());
    library.assert_settled();
}

#[test]
fn kept_tags_can_be_edited() {
    let (library, server) = (Library::new(MUSIC), Server::new());
    fs::create_dir(library.root.join("../tmp")).unwrap();
    let long = "y".repeat(220);
    let tags = [("ALBUM", "Demo"), ("ALBUMARTIST", "Me"), ("TITLE", &long)];
    library.flac("../rip/01. x.flac", 1, &tags);
    let args = ["import", "--keep-tags", "../rip"];
    let script = "sed -i.old 's/^title = .*/title = \"One\"   # was long/' \
                  \"$1\"; rm \"$1.old\"";
    let genre = uncomment("genre", "\"Noise\"");
    let scripts = [script, &genre];
    let out = type_with(&server, &library, &args, &scripts, "y\ne\ny\n");
    assert!(out.contains(TOO_LONG), "{out}");
    let first = shown(&library, 1);
    assert!(
        first.contains(&format!("\ntitle = \"{long}\"\n")),
        "{first}"
    );
    assert!(first.contains("\nalbum = \"Demo\"\n"), "{first}");
    let text = overrides(&library, "Me/Demo");
    assert!(text.contains("title = \"One\"   # was long\n"), "{text}");
    assert!(text.contains("genre = \"Noise\"\n"), "{text}");
    assert!(library.exists("Me/Demo/01. One.flac"));
    library.assert_settled();
}

#[test]
fn the_editor_never_opens_without_a_question() {
    let (library, server) = (rip(MUSIC), long_title());
    let before = snapshot(&library.root);
    for option in ["--yes", "--dry-run"] {
        let args = [&IMPORT[..], &[option]].concat();
        let out = type_with(&server, &library, &args, &[], "y\ny\n");
        assert!(out.contains(TOO_LONG), "{out}");
        assert!(!out.contains("[Y/n]"), "{out}");
        assert_nothing(&library, &before);
    }

    let run = |server: &Server| {
        let mut command = server.command(&library, &IMPORT);
        let path = library.root.join("../editor");
        let out = command.env("VISUAL", path).output().unwrap();
        assert_eq!(out.status.code(), Some(1));
        assert_eq!(runs(&library), 0);
        assert_nothing(&library, &before);
        String::from_utf8(out.stderr).unwrap()
    };
    let err = run(&server);
    assert!(err.contains(TOO_LONG) && !err.contains("terminal"), "{err}");
    let err = run(&Server::new());
    assert!(err.contains("can't ask for approval without a terminal"));

    let server = Server::new();
    let args = [&IMPORT[..], &["--yes"]].concat();
    let out = type_with(&server, &library, &args, &[], "");
    assert!(out.contains("imported "), "{out}");
    assert!(!out.contains("Import this?"), "{out}");
    library.assert_settled();
}

#[test]
fn audio_is_not_measured_again() {
    let (library, server) = (rip(MUSIC), Server::new());
    let genre = uncomment("genre", "\"Jazz\"");
    let path = editor(&library, &genre);
    let env = [("TERM", "xterm-256color"), ("VISUAL", &path[..])];
    let out = server.raw_terminal(&library, &IMPORT, "e\nn\n", &env);
    let (first, second) = out.split_once("Import this?").unwrap();
    assert!(first.contains("measuring"), "{first:?}");
    assert!(second.contains("+ Jazz"), "{second:?}");
    assert!(!second.contains("measuring"), "{second:?}");
}
