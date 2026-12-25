//! Chooses covers on import and update, with a fake Cover Art Archive.

mod common;

use std::collections::BTreeMap;
use std::fs;
use std::os::unix::process::ExitStatusExt;

use common::musicbrainz::{ID, OTHER, Server, release};
use common::{Library, MUSIC, front, jpeg, md5, png, snapshot};

const ITEM: &str = "The Band/Test Release (1999)";
const FIRST: &str = "../rip/01. a.flac";
const SECOND: &str = "../rip/02. b.flac";
const IMPORT: [&str; 5] = ["import", "--yes", "--metadata", OTHER, "../rip"];
const UPDATE: [&str; 2] = ["update", "--yes"];
const OUTAGE: &str = "can't read from the Cover Art Archive: ";

/// A rip with these images in its folder.
fn rip(images: &[(&str, &[u8])]) -> Library {
    let library = Library::new(MUSIC);
    library.flac(FIRST, 1, &[]);
    library.flac(SECOND, 2, &[]);
    for (name, image) in images {
        library.write(&format!("../rip/{name}"), image);
    }
    library
}

/// The images in the item's folder.
fn images(library: &Library) -> BTreeMap<String, Vec<u8>> {
    let dir = library.root.join(ITEM);
    let files = snapshot(&dir).into_iter().map(|(path, content)| {
        let name = path.strip_prefix(&dir).unwrap().to_str().unwrap();
        (name.to_owned(), content)
    });
    files
        .filter(|(name, _)| {
            !name.ends_with(".flac") && !name.starts_with(".jeeves/")
        })
        .collect()
}

/// Checks which images an item has, and that nothing is left to fix.
fn assert_images(library: &Library, want: &[(&str, &[u8])]) {
    let want: BTreeMap<_, _> = want
        .iter()
        .map(|(name, image)| (name.to_string(), image.to_vec()))
        .collect();
    let got = images(library);
    let names = |images: &BTreeMap<String, Vec<u8>>| -> Vec<String> {
        let md5s = images.iter().map(|(n, i)| format!("{n} {}", md5(i)));
        md5s.collect()
    };
    assert_eq!(names(&got), names(&want));
    library.assert_settled();
}

fn covers(library: &Library) -> [Vec<String>; 2] {
    ["01. First.flac", "02. Other.flac"]
        .map(|name| library.covers(&format!("{ITEM}/{name}")))
}

/// Imports the rip, and checks that this leaves it alone.
fn import(library: &Library, server: &Server) -> String {
    let input = library.root.join("../rip");
    let before = snapshot(&input);
    let out = server.run(library, &IMPORT).unwrap();
    assert_eq!(snapshot(&input), before, "the input is left alone");
    out
}

#[test]
fn each_source_wins_when_it_is_the_largest() {
    let large = jpeg(700, 700, 9);
    for winner in ["cover.jpg", "folder.jpg", "embedded", "archive"] {
        let pick = |name, seed| match name == winner {
            true => large.clone(),
            false => jpeg(300, 300, seed),
        };
        let (file, named) = (pick("cover.jpg", 1), pick("folder.jpg", 2));
        let library = rip(&[("cover.jpg", &file), ("folder.jpg", &named)]);
        library.embed(FIRST, &[("Front Cover", &pick("embedded", 3))]);
        let server = Server::new();
        server.set_cover(OTHER, &pick("archive", 4));

        let out = import(&library, &server);
        assert!(!out.contains("warning"), "{winner}: {out}");
        let kept = [("cover.jpg", &large[..]), ("folder.jpg", &named)];
        match winner {
            // It isn't copied a second time.
            "folder.jpg" => assert_images(&library, &kept[..1]),
            _ => assert_images(&library, &kept),
        }
        assert_eq!(covers(&library), [front(&large), front(&large)]);

        // The review shows what isn't kept, and where the cover is from.
        let size = |image: &[u8]| {
            let side = if image == large { 700 } else { 300 };
            format!("{side}x{side} JPEG, {} bytes", image.len())
        };
        let from = match winner {
            "embedded" => "the cover in 01. a.flac",
            "archive" => "the Cover Art Archive",
            name => name,
        };
        let replaced = format!(
            "  cover.jpg:\n    - {}\n    + {}, from {from}\n",
            size(&file),
            size(&large)
        );
        let shown = out.contains(&replaced);
        assert_eq!(shown, winner != "cover.jpg", "{winner}: {out}");
        let left_out = format!("  folder.jpg:\n    - {}\n", size(&named));
        let shown = out.contains(&left_out);
        assert_eq!(shown, winner == "folder.jpg", "{winner}: {out}");

        // From now on, the cover file settles it.
        server.cover_requests();
        assert_eq!(server.run(&library, &UPDATE).unwrap(), "no changes\n");
        assert_eq!(server.cover_requests(), [""; 0]);
    }
}

/// Going by their shorter sides, each of these is as large as the others.
#[test]
fn ties_go_by_where_an_image_is_from() {
    let sizes = [(500, 500), (900, 500), (500, 800), (1000, 500)];
    let all: Vec<_> = sizes
        .iter()
        .zip(1..)
        .map(|((w, h), seed)| jpeg(*w, *h, seed))
        .collect();
    for first in 0..4 {
        let library = rip(&[]);
        let server = Server::new();
        for (i, image) in all.iter().enumerate().skip(first) {
            match i {
                0 => library.write("../rip/cover.jpg", image),
                1 => library.write("../rip/art.jpg", image),
                2 => library.embed(SECOND, &[("Front Cover", image)]),
                _ => server.set_cover(OTHER, image),
            }
        }
        import(&library, &server);
        let mut want = vec![("cover.jpg", &all[first][..])];
        if first == 0 {
            want.push(("art.jpg", &all[1]));
        }
        assert_images(&library, &want);
    }
}

#[test]
fn a_wide_scan_loses_to_a_smaller_square_front() {
    let (scan, square) = (jpeg(1600, 500, 1), png(600, 600, 2));
    let library = rip(&[("cover.jpg", &scan)]);
    let server = Server::new();
    server.set_cover(OTHER, &square);
    let out = import(&library, &server);
    let gone = format!(
        "  cover.jpg:\n    - 1600x500 JPEG, {} bytes\n  cover.png:\n    + ",
        scan.len()
    );
    assert!(out.contains(&gone), "{out}");
    assert_images(&library, &[("cover.png", &square)]);
}

/// The cover file always gets the name that `fix` looks for.
#[test]
fn a_cover_file_with_another_name_is_renamed() {
    let image = png(400, 400, 1);
    let library = rip(&[("Cover.JPG", &image)]);
    let out = import(&library, &Server::new());
    assert!(out.contains("  Cover.JPG:\n    - 400x400 PNG"), "{out}");
    assert_images(&library, &[("cover.png", &image)]);

    let image = jpeg(400, 400, 1);
    let library = rip(&[("Cover.JPG", &image)]);
    import(&library, &Server::new());
    assert_images(&library, &[("cover.jpg", &image)]);
}

#[test]
fn a_cover_file_that_cannot_be_used_stops_the_import() {
    let good = jpeg(300, 300, 1);
    let mut cut = jpeg(500, 500, 1);
    cut.truncate(cut.len() / 2);
    for (images, problem) in [
        (
            [("cover.jpg", &b"no"[..]), ("folder.jpg", &good)],
            "can't read the cover cover.jpg: ",
        ),
        (
            [("cover.jpg", &cut), ("folder.jpg", &good)],
            "can't read the cover cover.jpg: ",
        ),
        (
            [("cover.jpg", &good), ("cover.png", &good)],
            "there can only be one cover",
        ),
    ] {
        let library = rip(&images);
        let before = snapshot(&library.root);
        let err = Server::new().run(&library, &IMPORT).unwrap_err();
        assert!(err.contains(problem), "{err}");
        assert_eq!(snapshot(&library.root), before);
    }
}

#[test]
fn no_cover_in_the_archive_is_quiet() {
    let library = rip(&[]);
    let server = Server::new();
    let path = format!("/caa/release/{OTHER}");
    let out = import(&library, &server);
    assert!(!out.contains("warning"), "{out}");
    assert_eq!(server.cover_requests(), std::slice::from_ref(&path));
    assert_images(&library, &[]);

    // So is a release with nothing but other images.
    let back = r#"{"images": [{"front": false, "image": "x"}]}"#;
    server.set_listing(OTHER, "200 OK", back);
    assert_eq!(server.run(&library, &UPDATE).unwrap(), "no changes\n");
    assert_eq!(server.cover_requests(), [path]);
}

/// None of these stop an import or an update.
#[test]
fn problems_with_the_archive_are_warnings() {
    let server = Server::new();
    let small = jpeg(300, 300, 1);
    let mut cut = jpeg(900, 900, 2);
    cut.truncate(cut.len() / 2);
    let image = format!("release/{OTHER}/2.jpg");
    let unreadable =
        "the cover from the Cover Art Archive isn't used, since it can't be";

    let outage = || server.set_listing(OTHER, "503 Busy", "");
    let not_json = || server.set_listing(OTHER, "200 OK", "<html>");
    let missing = || {
        server.set_cover(OTHER, &small);
        server.respond(&image, "404 Not Found", b"");
    };
    let not_an_image = || server.set_cover(OTHER, b"%PDF-1.4");
    let corrupt = || server.set_cover(OTHER, &cut);
    let short = || {
        // The connection closes before all of it was sent.
        server.set_cover(OTHER, &small);
        let head = "200 OK\r\nContent-Length: 99999999";
        server.respond(&image, head, &small);
    };
    let oversized = || server.set_cover(OTHER, &vec![0; (64 << 20) + 1]);
    let looping = || {
        server.set_cover(OTHER, &small);
        let head = "302 Found\r\nLocation: 2.jpg";
        server.respond(&image, head, b"");
    };
    let cases: [(&dyn Fn(), &str); 8] = [
        (&outage, OUTAGE),
        (&not_json, OUTAGE),
        (&missing, OUTAGE),
        (&short, OUTAGE),
        (&oversized, OUTAGE),
        (&looping, OUTAGE),
        (&not_an_image, unreadable),
        (&corrupt, unreadable),
    ];
    for (i, (set, problem)) in cases.into_iter().enumerate() {
        set();
        let library = rip(&[]);
        let out = import(&library, &server);
        assert!(out.contains(&format!("warning: {problem}")), "{i}: {out}");
        assert_images(&library, &[]);
        let out = server.run(&library, &UPDATE).unwrap();
        assert!(out.contains("no changes\n"), "{i}: {out}");
        let warning = format!("warning: {ITEM}: {problem}");
        assert!(out.contains(&warning), "{i}: {out}");

        // What the rip has is used instead.
        let library = rip(&[("cover.jpg", &small)]);
        let out = import(&library, &server);
        assert!(out.contains(problem), "{i}: {out}");
        assert_images(&library, &[("cover.jpg", &small)]);
        assert_eq!(covers(&library), [front(&small), front(&small)]);
    }

    // Nothing answers at all.
    let library = rip(&[]);
    let mut command = server.command(&library, &IMPORT);
    let out = command.env("JEEVES_COVERART_URL", "http://127.0.0.1:9");
    let out = out.output().unwrap();
    assert!(out.status.success(), "{out:?}");
    let warnings = String::from_utf8(out.stderr).unwrap();
    assert!(warnings.contains(OUTAGE), "{warnings}");
    assert_images(&library, &[]);
}

#[test]
fn update_gets_a_cover_for_an_item_without_one() {
    let server = Server::new();
    let library = rip(&[]);
    import(&library, &server);
    let lock = library.read(&format!("{ITEM}/.jeeves/lock.toml"));
    let image = png(1100, 1100, 1);
    server.set_cover(OTHER, &image);
    server.cover_requests();

    // Neither of these asks for it.
    library.assert_settled();
    for args in [&["status"][..], &["fix", "--yes"]] {
        server.run(&library, args).unwrap();
        assert_eq!(server.cover_requests(), [""; 0], "{args:?}");
    }

    let before = snapshot(&library.root);
    let out = server.run(&library, &["update", "--dry-run"]).unwrap();
    let want = format!(
        "  cover.png:\n    + 1100x1100 PNG, {} bytes, \
         from the Cover Art Archive\n",
        image.len()
    );
    assert!(out.contains(&want), "{out}");
    assert!(out.contains("  cover:\n    + 1024x1024 JPEG"), "{out}");
    assert_eq!(snapshot(&library.root), before);

    // It is only downloaded once.
    server.cover_requests();
    server.run(&library, &UPDATE).unwrap();
    assert_eq!(server.cover_requests().len(), 3);
    assert_images(&library, &[("cover.png", &image)]);
    let [first, second] = covers(&library);
    assert_eq!(first, second);
    assert_eq!(first.len(), 1);
    // The metadata is still the same.
    let now = library.read(&format!("{ITEM}/.jeeves/lock.toml"));
    assert_eq!(now, lock);

    assert_eq!(server.run(&library, &UPDATE).unwrap(), "no changes\n");
    assert_eq!(server.cover_requests(), [""; 0]);
}

#[test]
fn update_chooses_between_the_archive_and_the_files() {
    let server = Server::new();
    server.set_cover(OTHER, &jpeg(400, 400, 1));
    for (embedded, wins) in [((500, 500), true), ((900, 300), false)] {
        let library = rip(&[]);
        server.set_listing(OTHER, "404 Not Found", "");
        import(&library, &server);
        let image = jpeg(embedded.0, embedded.1, 2);
        let path = format!("{ITEM}/01. First.flac");
        library.embed(&path, &[("Front Cover", &image)]);

        // Without anything to choose from, files are left to `fix`.
        assert_eq!(server.run(&library, &UPDATE).unwrap(), "no changes\n");

        let offered = jpeg(400, 400, 1);
        server.set_cover(OTHER, &offered);
        server.run(&library, &UPDATE).unwrap();
        let cover = if wins { &image } else { &offered };
        assert_images(&library, &[("cover.jpg", cover)]);
        assert_eq!(covers(&library), [front(cover), front(cover)]);
    }
}

#[test]
fn new_metadata_and_a_cover_are_approved_together() {
    let server = Server::new();
    let library = rip(&[]);
    import(&library, &server);
    let image = jpeg(400, 400, 1);
    server.set_cover(ID, &image);
    // The other release has a cover.
    let args = ["update", "--yes", "--metadata", ID];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("  cover.jpg:\n    + 400x400 JPEG"), "{out}");
    assert!(out.contains("The Band & Guest"), "{out}");
    library.assert_settled();
    let item = "The Band & Guest/Test Release (2001)";
    let made = fs::read(library.root.join(item).join("cover.jpg")).unwrap();
    assert_eq!(made, image);

    // With a cover file, new metadata doesn't ask.
    server.cover_requests();
    server.set(ID, &release().replace("\"First\"", "\"First!\""));
    server.run(&library, &UPDATE).unwrap();
    assert_eq!(server.cover_requests(), [""; 0]);
    library.assert_settled();
}

#[test]
fn some_items_never_ask() {
    let server = Server::new();
    server.set_cover(OTHER, &jpeg(900, 900, 1));
    let (small, other) = (png(200, 200, 2), jpeg(300, 300, 3));

    // Those without metadata.
    let library = rip(&[]);
    let tags = [("ALBUM", "Demo"), ("ALBUMARTIST", "Me"), ("TITLE", "A")];
    library.flac(FIRST, 1, &tags);
    library.flac(SECOND, 2, &tags);
    let args = ["import", "--yes", "--keep-tags", "../rip"];
    server.run(&library, &args).unwrap();
    server.run(&library, &UPDATE).unwrap();
    assert_eq!(server.cover_requests(), [""; 0]);
    library.assert_settled();

    // Those of unrelated tracks. Their images are copied like other files.
    let config = format!("{MUSIC}\n[normalize]\nart = \"track\"\n");
    let library = Library::new(&config);
    library.flac(FIRST, 1, &[]);
    library.flac(SECOND, 2, &[]);
    library.embed(FIRST, &[("Front Cover", &other)]);
    library.write("../rip/cover.png", &small);
    let out = import(&library, &server);
    assert!(out.contains("cover.png isn't used"), "{out}");
    assert_images(&library, &[("cover.png", &small)]);
    fs::remove_file(library.root.join(ITEM).join("cover.png")).unwrap();
    server.run(&library, &UPDATE).unwrap();
    assert_eq!(server.cover_requests(), [""; 0]);
    assert_eq!(covers(&library), [front(&other), vec![]]);
}

#[test]
fn a_dry_run_of_an_import_writes_nothing() {
    let library = rip(&[("folder.jpg", &jpeg(300, 300, 1))]);
    let server = Server::new();
    server.set_cover(OTHER, &jpeg(900, 900, 2));
    let before = snapshot(&library.root);
    let args = ["import", "--dry-run", "--metadata", OTHER, "../rip"];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("from the Cover Art Archive\n"), "{out}");
    assert_eq!(snapshot(&library.root), before);
}

#[test]
fn a_kill_never_leaves_another_cover() {
    let server = Server::new();
    let (small, large) = (jpeg(300, 300, 1), jpeg(600, 600, 2));
    server.set_cover(OTHER, &large);
    let kill = |library: &Library, args: &[&str], at: u32| {
        let mut command = server.command(library, args);
        command.env("JEEVES_CRASH_AT", at.to_string());
        let status = command.output().unwrap().status;
        assert!(status.success() || status.signal() == Some(9), "{at}");
        status.success()
    };

    for at in 1.. {
        let library = rip(&[("cover.jpg", &small)]);
        let done = kill(&library, &IMPORT, at);
        if !library.exists(ITEM) {
            import(&library, &server);
        }
        library.jeeves(&["fix", "--yes"]).unwrap();
        assert_images(&library, &[("cover.jpg", &large)]);
        if done {
            assert!(at > 10, "only {at} crash points");
            break;
        }
    }

    for at in 1.. {
        server.set_listing(OTHER, "404 Not Found", "");
        let library = rip(&[]);
        import(&library, &server);
        let path = format!("{ITEM}/01. First.flac");
        library.embed(&path, &[("Front Cover", &small)]);
        server.set_cover(OTHER, &large);
        let done = kill(&library, &UPDATE, at);
        // Unless nothing was done yet, `fix` goes on with the same cover.
        if library.exists(&format!("{ITEM}/cover.jpg")) {
            library.jeeves(&["fix", "--yes"]).unwrap();
        } else {
            server.run(&library, &UPDATE).unwrap();
        }
        assert_images(&library, &[("cover.jpg", &large)]);
        assert_eq!(covers(&library), [front(&large), front(&large)]);
        if done {
            assert!(at > 4, "only {at} crash points");
            break;
        }
    }
}

const NEW_ITEM: &str = "The Band & Guest/Test Release (2001)";
const SWITCH: [&str; 4] = ["update", "--yes", "--metadata", ID];

/// An imported item without a cover file, whose first file embeds `image`.
fn embedded_only(server: &Server, image: &[u8]) -> Library {
    server.set_listing(OTHER, "404 Not Found", "");
    let library = rip(&[]);
    import(&library, server);
    let path = format!("{ITEM}/01. First.flac");
    library.embed(&path, &[("Front Cover", image)]);
    library
}

#[test]
fn a_killed_switch_to_another_release_can_be_run_again() {
    let server = Server::new();
    let (small, large) = (jpeg(300, 300, 1), jpeg(600, 600, 2));
    server.set_cover(ID, &large);
    let mut only_cover = 0;
    for at in 1.. {
        let library = embedded_only(&server, &small);
        let before = snapshot(&library.root.join(ITEM));
        let mut command = server.command(&library, &SWITCH);
        command.env("JEEVES_CRASH_AT", at.to_string());
        let status = command.output().unwrap().status;
        assert!(status.success() || status.signal() == Some(9), "{at}");

        let lock = library.root.join(ITEM).join(".jeeves/lock.toml");
        if fs::read(&lock).is_ok_and(|text| text == before[&lock]) {
            // Until the lockfile is saved, everything is still there.
            let now = snapshot(&library.root.join(ITEM));
            for (path, content) in &before {
                assert!(now.get(path) == Some(content), "{at}: {path:?}");
            }
            only_cover +=
                u32::from(library.exists(&format!("{ITEM}/cover.jpg")));
            server.run(&library, &SWITCH).unwrap();
        } else {
            library.jeeves(&["fix", "--yes"]).unwrap();
        }
        library.assert_settled();
        let made = library.root.join(NEW_ITEM).join("cover.jpg");
        assert!(fs::read(made).unwrap() == large, "{at}");
        let files = snapshot(&library.root.join(NEW_ITEM)).into_keys();
        let files: Vec<_> = files
            .filter(|path| path.extension().is_some_and(|e| e == "flac"))
            .collect();
        assert_eq!(files.len(), 2, "{at}");
        for file in files {
            let covers = library.covers(file.to_str().unwrap());
            assert_eq!(covers, front(&large), "{at}");
        }
        if status.success() {
            break;
        }
    }
    assert!(
        only_cover > 0,
        "never killed between the cover and the lockfile"
    );
}

/// With a cover file, later updates would never ask the archive.
#[test]
fn update_makes_no_cover_file_when_the_archive_fails() {
    let server = Server::new();
    let (small, large) = (jpeg(300, 300, 1), jpeg(600, 600, 2));
    let again = "run `jeeves update` again to retry the download";
    for no_storage in [false, true] {
        let library = embedded_only(&server, &small);
        let run = |args: &[&str]| {
            let mut command = server.command(&library, args);
            if no_storage {
                command.env("TMPDIR", library.root.join("missing"));
            }
            let out = command.output().unwrap();
            assert!(out.status.success(), "{out:?}");
            let stdout = String::from_utf8(out.stdout).unwrap();
            (stdout, String::from_utf8(out.stderr).unwrap())
        };
        let problem = if no_storage {
            server.set_cover(ID, &large);
            "can't store a download: "
        } else {
            server.set_listing(ID, "503 Busy", "");
            OUTAGE
        };

        // The metadata changes, and the pictures don't.
        let (out, warnings) = run(&SWITCH);
        assert!(out.contains("The Band & Guest"), "{out}");
        assert!(warnings.contains(problem), "{warnings}");
        assert!(warnings.contains(again), "{warnings}");
        let dir = library.root.join(NEW_ITEM);
        let files = snapshot(&dir).into_keys();
        let files: Vec<_> = files
            .filter(|path| path.extension().is_some_and(|e| e == "flac"))
            .map(|path| path.to_str().unwrap().to_owned())
            .collect();
        let covers =
            || -> Vec<_> { files.iter().map(|f| library.covers(f)).collect() };
        assert_eq!(covers(), [front(&small), vec![]]);
        assert!(!dir.join("cover.jpg").exists());

        // Nothing changes while it goes on.
        let before = snapshot(&library.root);
        let (out, warnings) = run(&UPDATE);
        assert_eq!(out, "no changes\n");
        assert!(warnings.contains(problem), "{warnings}");
        assert!(warnings.contains(again), "{warnings}");
        assert_eq!(snapshot(&library.root), before);

        server.set_cover(ID, &large);
        server.run(&library, &UPDATE).unwrap();
        assert!(fs::read(dir.join("cover.jpg")).unwrap() == large);
        assert_eq!(covers(), [front(&large), front(&large)]);
        library.assert_settled();
    }
}

/// Does what the warning of an import says.
#[test]
fn a_failed_download_can_be_retried_after_an_import() {
    let server = Server::new();
    // Too large to embed as it is, so only the file has all of it.
    let own = jpeg(1200, 1200, 1);
    for (offered, wins) in [(1300, true), (1100, false)] {
        server.set_listing(OTHER, "503 Busy", "");
        let library = rip(&[("cover.jpg", &own)]);
        let out = import(&library, &server);
        let advice = "to retry the download, rename the item's cover.jpg to \
                      front.jpg and run `jeeves update`";
        assert!(out.contains(advice), "{out}");
        assert_images(&library, &[("cover.jpg", &own)]);

        let dir = library.root.join(ITEM);
        fs::rename(dir.join("cover.jpg"), dir.join("front.jpg")).unwrap();
        let offered = jpeg(offered, offered, 2);
        server.set_cover(OTHER, &offered);
        server.run(&library, &UPDATE).unwrap();
        let cover = if wins { &offered } else { &own };
        let want = [("cover.jpg", &cover[..]), ("front.jpg", &own)];
        assert_images(&library, &want);
    }

    // A name that is taken isn't suggested.
    server.set_listing(OTHER, "503 Busy", "");
    let other = jpeg(200, 200, 3);
    let library = rip(&[("cover.jpg", &own), ("Front.jpg", &other)]);
    let out = import(&library, &server);
    assert!(out.contains("cover.jpg to folder.jpg"), "{out}");

    // Without a cover file, there is nothing to rename.
    let library = rip(&[]);
    let out = import(&library, &server);
    assert!(out.contains("run `jeeves update` on the item"), "{out}");
}

#[test]
fn a_damaged_cover_file_is_replaced_with_a_warning() {
    let mut cut = jpeg(500, 500, 1);
    cut.truncate(cut.len() / 2);
    let large = jpeg(700, 700, 2);
    let library = rip(&[("cover.jpg", &cut), ("folder.jpg", &large)]);
    let out = import(&library, &Server::new());
    let warning = "warning: cover.jpg can't be read, and is replaced by a \
                   larger image: ";
    assert!(out.contains(warning), "{out}");
    assert_images(&library, &[("cover.jpg", &large)]);

    // With nothing else that can be read, it is an error.
    let mut larger = large;
    larger.truncate(larger.len() / 2);
    let library = rip(&[("cover.jpg", &cut), ("folder.jpg", &larger)]);
    let before = snapshot(&library.root);
    let err = Server::new().run(&library, &IMPORT).unwrap_err();
    assert!(err.contains("can't read the cover cover.jpg: "), "{err}");
    assert_eq!(snapshot(&library.root), before);
}

/// What was approved is what is written, whatever happens during the review.
#[test]
fn images_that_change_during_the_review_are_not_used() {
    let server = Server::new();
    let approved = jpeg(600, 600, 1);
    let library = rip(&[("folder.jpg", &approved)]);
    library.write("../new.jpg", jpeg(900, 900, 2));
    let args = ["import", "--metadata", OTHER, "../rip"];
    let replace = "cp ../new.jpg ../rip/folder.jpg";
    let out = server.type_after(&library, &args, "y\n", replace);
    assert!(out.contains("imported "), "{out}");
    assert_images(&library, &[("cover.jpg", &approved)]);

    let library = rip(&[]);
    import(&library, &server);
    server.set_cover(OTHER, &approved);
    let before = snapshot(&library.root);
    library.write("../new.jpg", jpeg(300, 300, 2));
    let add = format!("cp ../new.jpg '{ITEM}/cover.jpg'");
    let out = server.type_after(&library, &["update"], "y\n", &add);
    assert!(out.contains("changed since it was read"), "{out}");
    fs::remove_file(library.root.join(ITEM).join("cover.jpg")).unwrap();
    assert_eq!(snapshot(&library.root), before);
}
