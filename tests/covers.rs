//! Embeds covers in generated media, through the binary.

mod common;

use std::fs;
use std::os::unix::process::ExitStatusExt;

use common::{ALBUM, Library, MUSIC, front, jpeg, md5, png, settled, snapshot};

const FLAC: &str = "Miles Davis/Kind of Blue (1959)/01. So What.flac";
const MP3: &str = "Miles Davis/Kind of Blue (1959)/02. Blue in Green.mp3";
const OVERRIDES: &str =
    "Miles Davis/Kind of Blue (1959)/.jeeves/overrides.toml";

/// An album of a FLAC and an MP3 with nothing left to change but covers.
fn album() -> Library {
    let library = Library::new(MUSIC);
    let hash = library.flac(FLAC, 1, &[]);
    library.mp3(MP3, 2, &[]);
    let mut lock = String::from(
        r#"
version = 1
metadata = "musicbrainz:7e2d1c3a"

[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"
"#,
    );
    let files = [
        ("So What", FLAC, format!("flac-md5:{hash}")),
        ("Blue in Green", MP3, "mpeg-md5:00".into()),
    ];
    for (i, (title, path, hash)) in files.iter().enumerate() {
        let number = i + 1;
        let name = path.rsplit('/').next().unwrap();
        lock += &format!(
            r#"
[file."1-0{number}"]
name = "{name}"
hash = "{hash}"
title = "{title}"
disc = 1
number = {number}
"#
        );
    }
    library.write(&format!("{ALBUM}/.jeeves/lock.toml"), lock);
    library.correct_hash(ALBUM);
    library.fix(".");
    library
}

fn cover(name: &str) -> String {
    format!("{ALBUM}/{name}")
}

fn read(library: &Library, path: &str) -> Vec<u8> {
    fs::read(library.root.join(path)).unwrap()
}

/// The image a FLAC embeds.
fn embedded(library: &Library, path: &str) -> image::DynamicImage {
    let out = std::process::Command::new("metaflac")
        .arg("--export-picture-to=-")
        .arg(library.root.join(path))
        .output()
        .unwrap();
    image::load_from_memory(&out.stdout).unwrap()
}

/// Checks that an item can't be fixed, and that trying changes nothing.
fn fails(library: &Library, problem: &str) {
    let before = snapshot(&library.root);
    for args in [&["fix", "--yes"][..], &["status"]] {
        let err = library.jeeves(args).unwrap_err();
        assert!(err.contains(problem), "{problem}: {err}");
        assert!(err.contains(ALBUM), "{err}");
    }
    assert_eq!(snapshot(&library.root), before);
}

#[test]
fn the_cover_file_is_embedded() {
    let library = album();
    // The larger one in a file doesn't matter.
    let old = jpeg(800, 800, 1);
    library.embed(FLAC, &[("Front Cover", &old)]);
    let original = jpeg(600, 500, 2);
    library.write(&cover("Cover.JPG"), &original);

    let screen = library.run(".").unwrap();
    let change = |old: &str| {
        format!(
            "cover:\n{old}    + 600x500 JPEG, {} bytes\n",
            original.len()
        )
    };
    let before = format!("    - 800x800 JPEG, {} bytes\n", old.len());
    let want = format!("  1-01 {}", change(&before));
    assert!(screen.contains(&want), "{screen}");
    let want = format!("  1-02 {}", change(""));
    assert!(screen.contains(&want), "{screen}");
    assert!(screen.contains("\n2 changes\n"), "{screen}");
    let status = library.jeeves(&["status"]).unwrap();
    assert!(status.contains(": 2 changes\n"), "{status}");

    library.fix(".");
    for path in [FLAC, MP3] {
        assert_eq!(library.covers(path), front(&original));
    }
    assert_eq!(read(&library, &cover("Cover.JPG")), original);

    // Another image of the same size is another cover.
    let other = jpeg(600, 500, 3);
    library.write(&cover("Cover.JPG"), &other);
    library.fix(".");
    for path in [FLAC, MP3] {
        assert_eq!(library.covers(path), front(&other));
    }
}

#[test]
fn large_covers_are_scaled_and_pngs_converted() {
    let library = album();
    for (name, original, size) in [
        ("cover.jpg", jpeg(1500, 1200, 1), (1024, 819)),
        ("cover.png", png(700, 1400, 2), (512, 1024)),
        ("cover.png", png(200, 100, 3), (200, 100)),
    ] {
        library.write(&cover(name), &original);
        library.fix(".");
        let flac = library.covers(FLAC);
        assert_eq!(flac.len(), 1);
        assert!(flac[0].starts_with("Front Cover, image/jpeg, "));
        assert_ne!(flac, front(&original));
        assert_eq!(library.covers(MP3), flac);
        let image = embedded(&library, FLAC);
        assert_eq!((image.width(), image.height()), size);
        assert_eq!(read(&library, &cover(name)), original);

        // Nothing depends on the cache.
        fs::remove_dir_all(&library.cache).unwrap();
        library.assert_settled();
        fs::remove_file(library.root.join(cover(name))).unwrap();
        library.jeeves(&["fix", "--yes"]).unwrap();
        for made in ["cover.jpg", "cover.png"] {
            let _ = fs::remove_file(library.root.join(cover(made)));
        }
    }
}

/// A FLAC can't hold it, and MP3s get the same bytes.
#[test]
fn a_cover_file_of_too_many_bytes_is_encoded_again() {
    let library = album();
    let mut large = jpeg(300, 300, 1);
    large.resize(17 << 20, 0);
    library.write(&cover("cover.jpg"), &large);
    library.fix(".");
    assert_eq!(embedded(&library, FLAC).width(), 300);
    assert_eq!(library.covers(FLAC), library.covers(MP3));
    assert!(read(&library, &cover("cover.jpg")) == large);

    // The largest that both can hold.
    large.truncate((1 << 24) - 1024);
    library.write(&cover("cover.jpg"), &large);
    library.fix(".");
    for path in [FLAC, MP3] {
        assert_eq!(library.covers(path), front(&large));
    }
}

#[test]
fn a_wrong_cache_embeds_nothing_wrong() {
    let library = album();
    library.write(&cover("cover.png"), png(300, 300, 1));
    library.fix(".");
    let right = library.covers(FLAC);
    let notes = library.cache.join("jeeves/notes");
    for (path, _) in snapshot(&notes) {
        fs::write(path, "md5:00 1x1 JPEG, 1 bytes").unwrap();
    }
    library.assert_settled();
    assert_eq!(library.covers(FLAC), right);
}

#[test]
fn the_largest_embedded_cover_becomes_the_cover_file() {
    let library = album();
    // The wide one has more pixels, but its shorter side is shorter.
    let wide = jpeg(1600, 700, 1);
    let square = png(800, 800, 2);
    library.embed(FLAC, &[("Front Cover", &wide)]);
    library.embed(MP3, &[("Front Cover", &square)]);

    let screen = library.run(".").unwrap();
    let want = format!(
        "  cover.png:\n    + 800x800 PNG, {} bytes, from the cover in \
         02. Blue in Green.mp3\n",
        square.len()
    );
    assert!(screen.contains(&want), "{screen}");
    assert!(!library.exists(&cover("cover.png")));

    library.fix(".");
    assert_eq!(read(&library, &cover("cover.png")), square);
    let covers = library.covers(FLAC);
    assert_eq!(covers, library.covers(MP3));
    assert_eq!(embedded(&library, FLAC).width(), 800);

    // An equal one doesn't win over the first.
    let library = album();
    let first = jpeg(500, 500, 1);
    library.embed(FLAC, &[("Front Cover", &first)]);
    library.embed(MP3, &[("Front Cover", &jpeg(900, 500, 2))]);
    library.fix(".");
    assert_eq!(read(&library, &cover("cover.jpg")), first);
    assert_eq!(library.covers(MP3), front(&first));
}

#[test]
fn a_kill_never_loses_the_only_cover() {
    let original = png(400, 400, 1);
    let mut at = 0;
    loop {
        at += 1;
        let library = album();
        library.embed(FLAC, &[("Front Cover", &original)]);
        let mut fix = library.command(&["fix", "--yes"]);
        let out = fix.env("JEEVES_CRASH_AT", at.to_string()).output().unwrap();
        if !out.status.success() {
            assert_eq!(out.status.signal(), Some(9), "{at}");
            library.jeeves(&["fix", "--yes"]).unwrap();
        }
        library.assert_settled();
        assert_eq!(read(&library, &cover("cover.png")), original, "{at}");
        assert_eq!(library.covers(MP3), library.covers(FLAC), "{at}");
        assert!(!library.exists(&cover(".jeeves/staging")), "{at}");
        if out.status.success() {
            break;
        }
    }
    assert!(at > 6, "only {at} crash points");
}

#[test]
fn other_pictures_are_removed_when_there_is_a_cover() {
    let library = album();
    let back = png(100, 100, 1);
    let pictures = [("Back Cover", &back[..]), ("Other", &back)];
    for path in [FLAC, MP3] {
        library.embed(path, &pictures);
    }
    // Without a cover, they are all there is. This removes the ID3v1 tag that
    // TagLib adds.
    library.fix(".");
    assert_eq!(library.covers(FLAC).len(), 2);

    // Changing tags doesn't lose them either.
    library.write(OVERRIDES, "[item]\ngenre = \"Jazz\"\n");
    library.fix(".");
    for path in [FLAC, MP3] {
        let want = ["Back Cover", "Other"]
            .map(|kind| format!("{kind}, image/png, {}", md5(&back)));
        assert_eq!(library.covers(path), want);
        assert!(library.tags(path).contains(&"GENRE=Jazz".into()));
    }

    let original = jpeg(300, 300, 2);
    library.write(&cover("cover.jpg"), &original);
    let screen = library.run(".").unwrap();
    let lost = format!("    - 100x100 PNG, {} bytes\n", back.len());
    for name in ["back cover", "picture"] {
        let want = format!("  1-01, 1-02 {name}:\n{lost}");
        assert!(screen.contains(&want), "{want}\n{screen}");
    }
    library.fix(".");
    for path in [FLAC, MP3] {
        assert_eq!(library.covers(path), front(&original));
    }
}

/// A second front cover isn't used, even if it is the right one.
#[test]
fn only_one_front_cover_is_left() {
    let library = album();
    let (first, second) = (jpeg(300, 300, 1), jpeg(200, 200, 2));
    let pictures = [("Front Cover", &first[..]), ("Front Cover", &second)];
    for path in [FLAC, MP3] {
        library.embed(path, &pictures);
    }
    library.write(&cover("cover.jpg"), &second);
    let screen = library.run(".").unwrap();
    assert!(
        screen.contains("extra front cover:\n    - 200x200"),
        "{screen}"
    );
    library.fix(".");
    for path in [FLAC, MP3] {
        assert_eq!(library.covers(path), front(&second));
    }
}

#[test]
fn no_cover_at_all_is_fine() {
    let library = album();
    library.assert_settled();
    assert!(library.covers(FLAC).is_empty());
    // Only some names are a cover, and only next to the files.
    for name in ["scan.jpg", "cover.gif", "cover", "scans/cover.jpg"] {
        library.write(&cover(name), jpeg(100, 100, 1));
    }
    fs::create_dir(library.root.join(cover("front.png"))).unwrap();
    library.assert_settled();
    assert!(library.covers(MP3).is_empty());
}

#[test]
fn tracks_can_keep_their_own_covers() {
    let library = album();
    let (large, small) = (png(1200, 1200, 1), jpeg(300, 300, 2));
    let back = png(100, 100, 3);
    library.embed(FLAC, &[("Front Cover", &large), ("Back Cover", &back)]);
    library.embed(MP3, &[("Front Cover", &small)]);
    library.write(OVERRIDES, "[normalize]\nart = \"track\"\n");
    library.fix(".");
    assert_eq!(library.covers(FLAC).len(), 1);
    assert_eq!(embedded(&library, FLAC).width(), 1024);
    assert_eq!(library.covers(MP3), front(&small));
    assert!(
        !library.exists(&cover("cover.png")),
        "there is no album cover"
    );
    assert!(!library.exists(&cover("cover.jpg")));

    // The album's cover isn't used, which is worth a warning.
    library.write(&cover("cover.jpg"), jpeg(400, 400, 4));
    let out = library.command(&["status"]).output().unwrap();
    let warning = String::from_utf8(out.stderr).unwrap();
    assert!(warning.contains("cover.jpg isn't used"), "{warning}");
    library.assert_settled();

    // A track with only a back cover has no cover.
    library.embed(MP3, &[("Back Cover", &back)]);
    library.fix(".");
    assert!(library.covers(MP3).is_empty());

    // It can be set for the library, and an item can go back.
    let config = format!("{MUSIC}\n[normalize]\nart = \"track\"\n");
    library.write(".jeeves/library.toml", config);
    fs::remove_file(library.root.join(OVERRIDES)).unwrap();
    library.assert_settled();
    library.write(OVERRIDES, "[normalize]\nart = \"album\"\n");
    library.fix(".");
    assert_eq!(library.covers(MP3), front(&jpeg(400, 400, 4)));

    library.write(OVERRIDES, "[normalize]\nart = \"none\"\n");
    fails(&library, "art must be one of: album, track");
}

/// What `status` warns about.
fn warnings(library: &Library) -> String {
    let out = library.command(&["status"]).output().unwrap();
    assert!(out.status.success());
    String::from_utf8(out.stderr).unwrap()
}

/// Has a readable header, but not all of its content.
fn cut(mut image: Vec<u8>) -> Vec<u8> {
    image.truncate(image.len() / 2);
    image
}

#[test]
fn an_unreadable_cover_file_is_an_error() {
    let library = album();
    for bad in [&cut(jpeg(500, 500, 1))[..], b"not an image", b""] {
        library.write(&cover("cover.jpg"), bad);
        fails(&library, "can't read the cover cover.jpg: ");
    }
}

#[test]
fn unreadable_embedded_covers_are_left_alone() {
    let bads = [b"not an image".to_vec(), cut(jpeg(500, 500, 1))];
    let back = png(100, 100, 3);
    for (path, bad) in [FLAC, MP3].into_iter().zip(&bads) {
        let library = album();
        library.embed(path, &[("Front Cover", bad), ("Back Cover", &back)]);
        let before = library.covers(path);
        let name = path.rsplit('/').next().unwrap();
        for art in ["album", "track"] {
            // Other changes don't lose the pictures either.
            let text = format!(
                "[item]\ngenre = \"For {art}\"\n[normalize]\nart = \"{art}\"\n"
            );
            library.write(OVERRIDES, text);
            library.fix(".");
            let genre = format!("GENRE=For {art}");
            assert!(library.tags(path).contains(&genre));
            assert_eq!(library.covers(path), before);
            let warnings = warnings(&library);
            assert!(warnings.contains(name), "{warnings}");
            assert!(warnings.contains("can't be read: "), "{warnings}");
            assert!(!warnings.contains("cover.jpg"), "{warnings}");
        }
        assert!(!library.exists(&cover("cover.jpg")));

        // A cover file settles it, and the review shows what is replaced.
        library.write(OVERRIDES, "");
        let original = jpeg(300, 300, 1);
        library.write(&cover("cover.jpg"), &original);
        let screen = library.run(".").unwrap();
        let size = format!(", {} bytes\n", bad.len());
        assert!(screen.contains(&size), "{screen}");
        library.fix(".");
        assert_eq!(library.covers(path), front(&original));
    }
}

#[test]
fn unreadable_covers_lose_to_readable_ones() {
    let library = album();
    let good = jpeg(300, 300, 1);
    // The largest, going by its header.
    library.embed(FLAC, &[("Front Cover", &cut(jpeg(900, 900, 1)))]);
    library.embed(MP3, &[("Front Cover", &good)]);
    library.write(&cover("folder.png"), b"not an image");
    let warnings = warnings(&library);
    for from in ["folder.png", "the cover in 01. So What.flac"] {
        let want = format!("{from} isn't used, since it can't be read: ");
        assert!(warnings.contains(&want), "{warnings}");
    }
    let screen = library.run(".").unwrap();
    assert!(screen.contains("    - 900x900 JPEG, "), "{screen}");
    library.fix(".");
    assert_eq!(read(&library, &cover("cover.jpg")), good);
    assert_eq!(read(&library, &cover("folder.png")), b"not an image");
    for path in [FLAC, MP3] {
        assert_eq!(library.covers(path), front(&good));
    }
}

#[test]
fn files_named_like_a_cover_can_become_it() {
    for (name, image, made) in [
        ("Folder.JPG", jpeg(500, 500, 2), "cover.jpg"),
        ("cover.jpeg", jpeg(500, 500, 2), "cover.jpg"),
        // Its content says what it is.
        ("front.jpg", png(500, 500, 2), "cover.png"),
        ("ALBUM.png", png(600, 500, 2), "cover.png"),
        ("art.Jpeg", jpeg(500, 500, 2), "cover.jpg"),
    ] {
        let library = album();
        // It wins the tie.
        library.embed(FLAC, &[("Front Cover", &jpeg(500, 500, 1))]);
        library.write(&cover(name), &image);
        library.write(&cover("scan.jpg"), jpeg(900, 900, 3));
        library.fix(".");
        assert_eq!(read(&library, &cover(made)), image, "{name}");
        assert_eq!(read(&library, &cover(name)), image, "{name}");
        assert_eq!(library.covers(FLAC), library.covers(MP3));
        if made == "cover.jpg" {
            assert_eq!(library.covers(FLAC), front(&image));
        }
    }

    // A larger embedded one wins.
    let library = album();
    let large = jpeg(501, 501, 1);
    library.embed(MP3, &[("Front Cover", &large)]);
    library.write(&cover("folder.jpg"), jpeg(900, 500, 2));
    library.fix(".");
    assert_eq!(read(&library, &cover("cover.jpg")), large);
}

/// `Cover.JPG` is the cover file itself, also where letter case matters.
#[test]
fn a_cover_file_in_other_letter_case_is_not_copied() {
    let library = album();
    let original = jpeg(300, 300, 1);
    library.write(&cover("Cover.JPG"), &original);
    library.write(&cover("folder.jpg"), jpeg(900, 900, 2));
    library.fix(".");
    let dir = fs::read_dir(library.root.join(ALBUM)).unwrap();
    let mut names: Vec<_> = dir
        .map(|e| e.unwrap().file_name().into_string().unwrap())
        .collect();
    names.retain(|name| name.to_lowercase().starts_with("cover"));
    assert_eq!(names, ["Cover.JPG"]);
    assert_eq!(library.covers(FLAC), front(&original));
}

#[test]
fn two_cover_files_are_an_error() {
    let library = album();
    library.write(&cover("cover.jpg"), jpeg(100, 100, 1));
    library.write(&cover("cover.png"), png(100, 100, 1));
    fails(&library, "delete one of cover.jpg and cover.png");
}

#[test]
fn covers_are_not_fields_to_set() {
    let library = settled();
    library.write(OVERRIDES, "[item]\ncover = \"x\"\n");
    fails(&library, "cover can't be set here");
    library.write(OVERRIDES, "[names]\ncover = \"x\"\n");
    fails(&library, "cover can't be set here");
    library.write(OVERRIDES, "");
    let config = MUSIC.replace("{{ title }}", "{{ cover }}");
    library.write(".jeeves/library.toml", config);
    let err = library.jeeves(&["status"]).unwrap_err();
    assert!(err.contains("unknown field: cover"), "{err}");
}
