//! Synced libraries: how they are made, and what is refused in them.

mod common;

use std::fs;
use std::fs::Permissions;
use std::os::unix::fs::{PermissionsExt, symlink};
use std::path::Path;

use common::musicbrainz::{ID, Server};
use common::{ALBUM, Library, MUSIC, everything, kind_of_blue, tags};

/// Names that aren't the default ones.
const NAMES: &str = r#"# How I like it.
[names]
# Artist, then album.
path = ["{{ albumartist }}", "{{ album }}"]
file = "{{ title }}"   # no numbers
ascii = true
"#;

/// The archive of `kind_of_blue`, and an empty folder `../ipod`.
fn archive() -> Library {
    let library = kind_of_blue(
        ALBUM,
        [
            ("01. So What.flac", tags("1", "So What")),
            ("02. Blue in Green.flac", tags("2", "Blue in Green")),
        ],
    );
    fs::create_dir(library.root.join("../ipod")).unwrap();
    library
}

/// One with a synced library in `../ipod`, which holds an album.
fn synced() -> Library {
    let library = archive();
    library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
    library.flac("../ipod/A/B/1.flac", 1, &[]);
    library
}

/// Runs a command that fails and writes nothing, and returns its error.
fn refused(library: &Library, args: &[&str]) -> String {
    let before = everything(library);
    let err = library.jeeves(args).unwrap_err();
    assert_eq!(everything(library), before, "{args:?} wrote something");
    err
}

fn config(library: &Library, extra: &str) -> String {
    let from = library.root.display();
    format!(
        "version = 1\nkind = \"music\"\nsync_from = \"{from}\"\n{extra}\n\
         {NAMES}"
    )
}

#[test]
fn init_copies_kind_and_names() {
    let library = archive();
    library.write(
        ".jeeves/library.toml",
        format!(
            "version = 1\nkind = \"music\" # mine\n\n[normalize]\n\
             gain = \"track\"\n\n{NAMES}"
        ),
    );
    let before = common::snapshot(&library.root);
    let out = library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
    assert!(out.starts_with("created "), "{out}");
    assert!(
        out.ends_with(
            "\nfiles are copied as they are unless `convert` is set in \
             library.toml\n"
        ),
        "{out}"
    );
    let from = library.root.display();
    let text = library.read("../ipod/.jeeves/library.toml");
    let formats: Vec<_> = (0..10).map(|n| format!("mp3-v{n}")).collect();
    assert_eq!(
        text,
        format!(
            "version = 1\nkind = \"music\"\nsync_from = \"{from}\"\n\
             # Files are copied as they are unless this is set to one of:\n\
             # {}\n\
             # convert = \"mp3-v0\"\n\n\
             # [sync]\n\
             # cover_size = 500   # the most pixels for covers, and the \
             default with convert\n\
             # cover_file = true   # also writes a cover.jpg of that size at \
             most\n\n{NAMES}",
            formats.join(", ")
        )
    );
    assert_eq!(common::snapshot(&library.root), before);

    // The offered settings are ones that work.
    let offered = text.clone();
    let mut text = text.replace("# convert", "convert");
    for line in ["[sync]", "cover_size", "cover_file"] {
        text = text.replace(&format!("# {line}"), line);
    }
    library.write("../ipod/.jeeves/library.toml", &text);
    let args = ["-C", "../ipod", "sync", "--dry-run"];
    let out = library.jeeves(&args).unwrap();
    assert!(out.contains(" to mp3-v0"), "{out}");
    assert!(out.contains("cover_file = true, cover_size = 500"), "{out}");

    // Another one can be synced from it, and has the same offer once.
    let ipod = library.root.join("../ipod").canonicalize().unwrap();
    let want = offered.replace(&from.to_string(), ipod.to_str().unwrap());
    for (dir, settings) in [
        ("../dap", offered.clone()),
        ("../dap2", offered.replace("# convert", "convert")),
        ("../dap3", text),
        (
            "../dap4",
            offered
                .replace("# [sync]", "[sync]")
                .replace("# cover_size", "cover_size"),
        ),
    ] {
        library.write("../ipod/.jeeves/library.toml", settings);
        fs::create_dir(library.root.join(dir)).unwrap();
        library
            .jeeves(&["-C", dir, "init", "--from", "../ipod"])
            .unwrap();
        let path = format!("{dir}/.jeeves/library.toml");
        assert_eq!(library.read(&path), want);
    }
}

#[test]
fn init_copies_names_written_in_other_ways() {
    for names in [
        "names = { path = [\"{{ album }}\"], file = \"{{ title }}\" }\n",
        "names.path = [\"{{ album }}\"]\nnames.file = \"{{ title }}\"\n",
    ] {
        let library = archive();
        let text = format!("version = 1\nkind = \"music\"\n{names}");
        library.write(".jeeves/library.toml", text);
        library
            .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
            .unwrap();
        let text = library.read("../ipod/.jeeves/library.toml");
        assert!(text.ends_with(names), "{text}");
        library
            .jeeves(&["-C", "../ipod", "sync", "--dry-run"])
            .unwrap();
    }
}

#[test]
fn init_keeps_comments_after_names() {
    let head = "version = 1\nkind = \"music\"\n";
    let inline = "names = { path = [\"x\"], file = \"{{ title }}\" } # why\n";
    let other = "[normalize]\ngain = \"track\"\n# not this\n";
    let note = "# ascii = false\n";
    // What follows the names, and what is kept of it.
    let cases = [
        (note.to_owned(), note.to_owned()),
        (format!("\n{note}\n\n# end"), format!("\n{note}\n\n# end\n")),
        (format!("{note}\n{other}"), note.to_owned()),
        (format!("\n{note}\n# Loud.\n{other}"), format!("\n{note}")),
        (format!("\n# Loud.\n{other}"), String::new()),
        (format!("\n{other}"), String::new()),
        // This could belong to either.
        (format!("{note}{other}"), note.to_owned()),
    ];
    for names in [NAMES, inline] {
        for (after, kept) in &cases {
            let library = archive();
            let text = format!("{head}{names}{after}");
            library.write(".jeeves/library.toml", text);
            library
                .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
                .unwrap();
            let text = library.read("../ipod/.jeeves/library.toml");
            assert!(
                text.ends_with(&format!("\n\n{names}{kept}")),
                "{after:?}: {text}"
            );
        }
    }
}

#[test]
fn init_from_a_synced_library_offers_settings_once() {
    let library = archive();
    let path = "../ipod/.jeeves/library.toml";
    let args = ["-C", "../ipod", "init", "--from", "../library"];
    library.jeeves(&args).unwrap();
    let first = library.read(path);
    let (head, names) = first.split_once("[names]\n").unwrap();
    let from = head.lines().find(|l| l.starts_with("sync_from")).unwrap();
    let (top, offer) = head.split_once(&format!("{from}\n")).unwrap();
    let top = format!("{top}{from}\n");
    let edited = "# [sync]\n#cover_size=300\n# cover_file = false # no\n";
    let base = library.root.join("..").canonicalize().unwrap();
    let want = first.replace(
        from,
        &format!("sync_from = \"{}\"", base.join("ipod").display()),
    );
    let (key, rest) = names.split_once("file = ").unwrap();
    for text in [
        first.clone(),
        format!("{top}{edited}\n[names]\n{names}"),
        format!("{top}\n[names]\n{edited}{names}"),
        format!("{top}\n[names]\n{key}{edited}file = {rest}"),
        format!("{top}\n[names]\n{names}{edited}"),
        format!("{top}\n[names]\n{names}\n{offer}"),
    ] {
        library.write(path, &text);
        let dap = base.join("dap");
        fs::create_dir(&dap).unwrap();
        library
            .jeeves(&["-C", "../dap", "init", "--from", "../ipod"])
            .unwrap();
        assert_eq!(library.read("../dap/.jeeves/library.toml"), want, "{text}");
        fs::remove_dir_all(dap).unwrap();
    }
}

#[test]
fn init_refuses_a_folder_with_a_library_below() {
    let library = archive();
    let args = ["-C", "../ipod", "init", "--from", "../library"];
    for path in ["../ipod/a/b", "../ipod/.hidden/b"] {
        library.write(&format!("{path}/.jeeves/library.toml"), MUSIC);
        let err = refused(&library, &args);
        let found = library.root.join(path).canonicalize().unwrap();
        let want = format!("holds another library, {}", found.display());
        assert!(err.contains(&want), "{err}");
        fs::remove_dir_all(found).unwrap();
    }

    // One that can't be read doesn't matter, such as lost+found.
    let locked = library.root.join("../ipod/lost+found");
    fs::create_dir(&locked).unwrap();
    fs::set_permissions(&locked, Permissions::from_mode(0o000)).unwrap();
    let out = library.jeeves(&args);
    fs::set_permissions(&locked, Permissions::from_mode(0o755)).unwrap();
    out.unwrap();

    // It is only looked for by `init`.
    library.write("../ipod/a/.jeeves/library.toml", MUSIC);
    library.jeeves(&["-C", "../ipod", "sync", "--yes"]).unwrap();
}

#[test]
fn libraries_further_up_are_checked() {
    let library = synced();
    let init = ["init", "--from", "../../ipod"];
    fs::create_dir(library.root.join("new")).unwrap();
    let base = library.root.parent().unwrap().to_owned();
    fs::create_dir(base.join("dap")).unwrap();

    // Below the archive, once that isn't seen as a library any more.
    let path = ".jeeves/library.toml";
    let archive = library.read(path);
    fs::remove_file(library.root.join(path)).unwrap();
    let err = refused(&library, &[&["-C", "new"], &init[..]].concat());
    let through = base.join("ipod");
    let want = format!(
        "overlaps the library it syncs from, {} (through {})",
        library.root.display(),
        through.display()
    );
    assert!(err.contains(&want), "{err}");
    library.write(path, &archive);

    let dap = ["-C", "../dap", "sync"];
    library
        .jeeves(&["-C", "../dap", "init", "--from", "../ipod"])
        .unwrap();
    let err = refused(&library, &dap);
    assert!(err.contains("has no items"), "{err}");

    // The archive syncs from the last one.
    let from = base.join("dap");
    let circle = format!("sync_from = \"{}\"\n{archive}", from.display());
    library.write(path, circle);
    for dir in [".", "../ipod", "../dap"] {
        for command in ["sync", "status", "fix"] {
            let err = refused(&library, &["-C", dir, command]);
            assert!(err.contains("leads in a circle"), "{dir}: {err}");
        }
    }

    // A circle that the library itself isn't part of.
    let from = base.join("ipod");
    let circle = format!("sync_from = \"{}\"\n{archive}", from.display());
    library.write(path, circle);
    let err = refused(&library, &dap);
    assert!(err.contains("leads in a circle"), "{err}");

    // Settings that can't be read end the chain, and so does a missing one.
    library.write(path, "?");
    let err = refused(&library, &dap);
    assert!(err.contains("has no items"), "{err}");
    fs::remove_dir_all(base.join("ipod")).unwrap();
    let err = refused(&library, &dap);
    assert!(err.contains("isn't there"), "{err}");
}

#[test]
fn help_lists_sync() {
    let library = Library::new(MUSIC);
    let out = library.jeeves(&["--help"]).unwrap();
    assert!(out.contains("\n  status "), "{out}");
    assert!(out.contains("\n  sync "), "{out}");
}

#[test]
fn init_of_a_kind_that_converts_nothing() {
    let library = archive();
    let text = library.read(".jeeves/library.toml");
    let text = text
        .replace("music", "books")
        .replace("albumartist", "title")
        .replace("{{ album }}", "x")
        .split("file = ")
        .next()
        .unwrap()
        .to_owned()
        + "file = \"{{ title }}\"\n";
    library.write(".jeeves/library.toml", text);
    let out = library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
    assert!(!out.contains("convert"), "{out}");
    let path = "../ipod/.jeeves/library.toml";
    let text = library.read(path);
    assert!(!text.contains("convert"), "{text}");

    let text = text.replace("\n[names]", "convert = \"mp3-v0\"\n[names]");
    library.write(path, text);
    let err = refused(&library, &["-C", "../ipod", "sync"]);
    assert!(
        err.contains("this kind of library can't use convert"),
        "{err}"
    );
}

#[test]
fn init_refuses_other_sources() {
    let library = archive();
    let init = |dir: &str, from: &str, problem: &str| {
        let err = refused(&library, &["-C", dir, "init", "--from", from]);
        assert!(err.contains(problem), "{problem}: {err}");
    };
    init("../ipod", "../ipod", "not the root of a library");
    init("../ipod", "../library/Miles Davis", "not the root of a");
    init("../ipod", "../gone", "No such file");
    // The source is below the new library, or the other way around.
    init("..", "library", "overlaps the library it syncs from");
    init("Miles Davis", "..", "already in the library");
    init(".", ".", "already in the library");

    symlink(&library.root, library.root.join("../ipod/link")).unwrap();
    symlink(
        library.root.join("Miles Davis"),
        library.root.join("../inner"),
    )
    .unwrap();
    symlink(library.root.join(".."), library.root.join("../up")).unwrap();
    init("../ipod/link", "../library", "already in the library");
    init("../inner", "..", "already in the library");
    init("../up", "ipod/link", "overlaps the library");

    // Refused by the command line itself.
    for args in [&["init"][..], &["init", "music", "--from", "."]] {
        let out = library.command(args).output().unwrap();
        assert_eq!(out.status.code(), Some(2), "{args:?}");
    }
}

#[test]
fn overlaps_in_another_letter_case() {
    let library = synced();
    if !library.exists("../LIBRARY") {
        return; // The filesystem doesn't ignore letter case.
    }
    fs::create_dir(library.root.join("../outer")).unwrap();
    fs::rename(&library.root, library.root.join("../outer/library")).unwrap();
    let base = library.root.parent().unwrap();
    let jeeves = |dir: &Path, args: &[&str]| {
        let mut command = library.command(args);
        let out = command.current_dir(dir).output().unwrap();
        assert_eq!(out.status.code(), Some(1), "{args:?}");
        String::from_utf8(out.stderr).unwrap()
    };
    let err = jeeves(&base.join("OUTER"), &["init", "--from", "Library"]);
    assert!(err.contains("overlaps the library"), "{err}");

    let from = base.join("OUTER/Library/../../IPOD");
    let text = format!(
        "version = 1\nkind = \"music\"\nsync_from = \"{}\"\n{NAMES}",
        from.display()
    );
    library.write("../ipod/.jeeves/library.toml", text);
    let err = jeeves(&base.join("ipod"), &["sync"]);
    assert!(err.contains("overlaps the library"), "{err}");
}

#[test]
fn settings_are_checked() {
    let library = synced();
    let path = "../ipod/.jeeves/library.toml";
    let fails = |text: String, problem: &str| {
        library.write(path, text);
        for command in ["sync", "status", "fix"] {
            let err = refused(&library, &["-C", "../ipod", command]);
            assert!(err.contains(problem), "{problem}: {err}");
        }
    };
    let formats = "convert must be one of: mp3-v0, mp3-v1, ";
    for format in ["mp3-v10", "mp3", "MP3-V0", "flac", ""] {
        let convert = format!("convert = \"{format}\"");
        fails(config(&library, &convert), formats);
    }
    fails(config(&library, "convert = 0"), "convert must be a string");
    fails(
        config(&library, "[normalize]\nart = \"track\""),
        "[normalize] can't be used with sync_from",
    );
    let from = format!("{}", library.root.display());
    let good = config(&library, "convert = \"mp3-v9\"");
    fails(
        good.replace(&from, "../library"),
        "must be an absolute path",
    );
    fails(good.replace("sync_from", "#"), "convert needs sync_from");
    let own = library.root.join("../ipod").canonicalize().unwrap();
    let own = own.to_str().unwrap();
    fails(good.replace(&from, own), "overlaps the library");
    let above = library.root.parent().unwrap().to_str().unwrap();
    fails(good.replace(&from, above), "overlaps the library");
    fails(good.replace(&from, &format!("{own}/A")), "overlaps the");
}

#[test]
fn only_sync_and_status_work() {
    let library = synced();
    let from = format!("synced from {}, so only", library.root.display());
    let check = |want: &str| {
        for args in [
            &["import", "--yes", "--keep-tags", "../rip"][..],
            &["edit", "A/B"],
            &["fix", "--yes"],
            &["fix", "--dry-run", "A/B"],
            &["update", "--yes"],
            &["rm", "--yes", "A/B/1.flac"],
        ] {
            let args = [&["-C", "../ipod"], args].concat();
            let err = refused(&library, &args);
            assert!(err.contains(&from), "{args:?}: {err}");
        }
        let status = ["-C", "../ipod/A", "status"];
        assert_eq!(library.jeeves(&status).unwrap(), want);
    };
    check("0 items\n");
    library
        .jeeves(&["-C", "../ipod/A", "sync", "--dry-run"])
        .unwrap();
    // Paths lead there too, from the archive.
    for command in ["fix", "update", "edit"] {
        let err = refused(&library, &[command, "../ipod/A"]);
        assert!(err.contains(&from), "{err}");
    }
    let err = refused(&library, &["rm", "--yes", "../ipod/A/B/1.flac"]);
    assert!(err.contains(&from), "{err}");
    let err = refused(&library, &["-C", "../ipod/A", "init", "music"]);
    assert!(err.contains("already in the library"), "{err}");

    let err = refused(&library, &["sync"]);
    assert!(err.contains("not a synced library"), "{err}");

    // The source doesn't have to be there.
    fs::rename(&library.root, library.root.join("../moved")).unwrap();
    fs::create_dir(&library.root).unwrap();
    check("0 items\n");
}

#[test]
fn import_refuses_a_synced_library() {
    let library = synced();
    let server = Server::new();
    symlink("ipod/A/B", library.root.join("../link")).unwrap();
    library.write("../rip/notes.txt", "");
    fs::create_dir(library.root.join("../disk")).unwrap();
    let fails = |path: &str| {
        let before = everything(&library);
        let args = ["import", "--yes", "--metadata", ID, path];
        let err = server.run(&library, &args).unwrap_err();
        assert!(err.contains("is a synced library"), "{path}: {err}");
        assert_eq!(everything(&library), before, "{path}");
    };
    let all = || {
        for path in ["", "/A", "/A/B", "/A/B/1.flac"] {
            fails(&format!("../ipod{path}"));
        }
        fails("../link");
    };
    all();
    if library.exists("../IPOD") {
        fails("../IPOD/a/b");
    }

    // Settings that don't work don't make it a rip.
    let path = "../ipod/.jeeves/library.toml";
    let text = library.read(path);
    library.write(path, text.replace("version = 1", "version = 9"));
    all();

    // One that is further down.
    fs::rename(
        library.root.join("../ipod"),
        library.root.join("../disk/ipod"),
    )
    .unwrap();
    fails("../disk");
}

#[test]
fn import_refuses_a_cover_from_a_synced_library() {
    let library = synced();
    let server = Server::new();
    let cover = common::jpeg(300, 300, 1);
    library.write("../ipod/A/B/cover.jpg", &cover);
    library.write("../rip/notes.txt", "");
    symlink("ipod/A/B/cover.jpg", library.root.join("../link.jpg")).unwrap();
    for path in ["../ipod/A/B/cover.jpg", "../link.jpg"] {
        let args = ["import", "--yes", "--cover", path, "../rip"];
        let before = everything(&library);
        let err = server.run(&library, &args).unwrap_err();
        assert!(err.contains("is a synced library"), "{path}: {err}");
        assert_eq!(everything(&library), before, "{path}");
    }
}

#[test]
fn import_refuses_broken_links_to_settings() {
    let library = synced();
    let server = Server::new();
    let settings = library.root.join("../ipod/.jeeves/library.toml");
    fs::remove_file(&settings).unwrap();
    for target in ["gone", "../A/B/1.flac/gone"] {
        symlink(target, &settings).unwrap();
        for path in ["../ipod", "../ipod/A/B"] {
            let args = ["import", "--yes", "--keep-tags", path];
            let err = server.run(&library, &args).unwrap_err();
            assert!(err.contains("is a broken link"), "{path}: {err}");
        }
        fs::remove_file(&settings).unwrap();
    }
}

#[test]
fn import_from_an_ordinary_library_is_as_before() {
    let library = Library::new(MUSIC);
    library.write("../other/.jeeves/library.toml", MUSIC);
    library.flac(
        "../other/rip/1.flac",
        1,
        &[
            ("TITLE", "One"),
            ("ALBUM", "Demo"),
            ("ALBUMARTIST", "Me"),
            ("TRACKNUMBER", "1"),
        ],
    );
    let import = |path| {
        let server = Server::new();
        server.run(&library, &["import", "--yes", "--keep-tags", path])
    };
    let err = import("../other").unwrap_err();
    assert!(err.contains("already managed by jeeves"), "{err}");
    let err = import("../other/rip/1.flac").unwrap_err();
    assert!(err.contains("not a folder"), "{err}");
    import("../other/rip").unwrap();
    assert!(library.exists("Me/Demo/01. One.flac"));
}
