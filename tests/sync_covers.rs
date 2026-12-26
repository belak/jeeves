//! The `[sync]` settings about covers: `cover_size` and `cover_file`.

mod common;

use std::collections::BTreeMap;
use std::fs;
use std::io::Cursor;
use std::os::unix::process::ExitStatusExt;

use image::{ImageFormat, Rgb, RgbImage, Rgba, RgbaImage};
use lofty::file::TaggedFileExt;
use lofty::picture::PictureType;

use common::musicbrainz::Server;
use common::{Library, MUSIC, everything, front, jpeg, md5, png, snapshot};

const SYNC: [&str; 4] = ["-C", "../ipod", "sync", "--yes"];
const CONFIG: &str = "../ipod/.jeeves/library.toml";

/// Adds an album of a FLAC and an MP3 without tags, which `fix` hasn't seen.
fn album(library: &Library, folder: &str, name: &str) {
    let md5 = library.flac(&format!("{folder}/1.flac"), 1, &[]);
    library.mp3(&format!("{folder}/2.mp3"), 2, &[]);
    let file = |n, name: &str, hash: &str| {
        format!(
            "[file.\"1-0{n}\"]\nname = \"{name}\"\nhash = \"{hash}\"\n\
             title = \"T{n}\"\ndisc = 1\nnumber = {n}\n"
        )
    };
    let lock = format!(
        "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"{name}\"\n\
         albumartist = \"A\"\n{}{}",
        file(1, "1.flac", &format!("flac-md5:{md5}")),
        file(2, "2.mp3", "mpeg-md5:00"),
    );
    library.write(&format!("{folder}/.jeeves/lock.toml"), lock);
    library.correct_hash(folder);
}

/// Makes the synced library anew, with these lines after `convert`.
fn init(library: &Library, convert: bool, sync: &str) {
    let ipod = library.root.join("../ipod");
    if ipod.exists() {
        fs::remove_dir_all(&ipod).unwrap();
    }
    fs::create_dir(&ipod).unwrap();
    library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
    configure(library, convert, sync);
}

fn configure(library: &Library, convert: bool, sync: &str) {
    let convert = if convert {
        "convert = \"mp3-v9\"\n"
    } else {
        ""
    };
    let names = MUSIC.split_once("\n[names]").unwrap().1;
    library.write(
        CONFIG,
        format!(
            "version = 1\nkind = \"music\"\nsync_from = \"{}\"\n{convert}\
             [sync]\n{sync}\n[names]{names}",
            library.root.display()
        ),
    );
}

/// Syncs, and checks that doing it again changes nothing, whether the cache is
/// still there or not. Returns what the first run printed.
fn sync(library: &Library) -> String {
    let source = snapshot(&library.root);
    let out = library.jeeves(&SYNC).unwrap();
    assert_synced(library);
    fs::remove_dir_all(&library.cache).unwrap();
    assert_synced(library);
    assert_eq!(snapshot(&library.root), source, "the source changed");
    out
}

fn assert_synced(library: &Library) {
    let before = everything(library);
    assert_eq!(library.jeeves(&SYNC).unwrap(), "no changes\n");
    assert_eq!(everything(library), before);
}

/// Runs a sync that fails and writes nothing, and returns its errors.
fn refused(library: &Library) -> String {
    let before = everything(library);
    let err = library.jeeves(&SYNC).unwrap_err();
    assert_eq!(everything(library), before);
    err
}

/// The files in the synced library, by relative path.
fn media(library: &Library) -> BTreeMap<String, Vec<u8>> {
    let root = library.root.join("../ipod").canonicalize().unwrap();
    let files = snapshot(&root).into_iter().map(|(path, data)| {
        let path = path.strip_prefix(&root).unwrap().to_str().unwrap();
        (path.to_owned(), data)
    });
    files.filter(|(p, _)| !p.starts_with(".jeeves")).collect()
}

fn manifest(library: &Library) -> String {
    library.read("../ipod/.jeeves/manifest/1.toml")
}

/// The front cover in a synced file.
fn cover(library: &Library, path: &str) -> Vec<u8> {
    let path = library.root.join("../ipod").join(path);
    let file = lofty::read_from_path(path).unwrap();
    let tag = file.primary_tag().unwrap();
    let cover = tag.get_picture_type(PictureType::CoverFront).unwrap();
    cover.data().to_vec()
}

/// The size of an image, which has to be a baseline JPEG.
fn dimensions(image: &[u8]) -> (u32, u32) {
    assert_eq!(image::guess_format(image).unwrap(), ImageFormat::Jpeg);
    let mut at = 2;
    // Tables and such come before the frame, whose marker says what it is.
    while !matches!(image[at + 1], 0xc0..=0xc3 | 0xc5..=0xc7 | 0xc9..=0xcf) {
        at += 2 + usize::from(image[at + 2]) * 256 + usize::from(image[at + 3]);
    }
    assert_eq!(image[at..at + 2], [0xff, 0xc0], "not baseline");
    let image = image::load_from_memory(image).unwrap();
    (image.width(), image.height())
}

const FLAC: &str = "A/X/01. T1.flac";
const CONVERTED: &str = "A/X/01. T1.mp3";
const MP3: &str = "A/X/02. T2.mp3";
const FILE: &str = "A/X/cover.jpg";

/// Every file gets the same cover, from the 1024 pixels that `fix` embeds, and
/// the cover file is a JPEG of the same size.
#[test]
fn covers_of_every_shape() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    for (name, original, want, fits) in [
        ("cover.jpg", jpeg(1500, 1500, 1), (500, 500), false),
        ("cover.jpg", jpeg(501, 200, 2), (500, 200), false),
        ("cover.png", png(300, 1200, 3), (125, 500), false),
        ("cover.png", png(900, 600, 4), (500, 333), false),
        // These fit, so they are what `fix` embeds.
        ("cover.jpg", jpeg(500, 400, 5), (500, 400), true),
        ("cover.png", png(100, 80, 6), (100, 80), true),
    ] {
        library.write(&format!("x/{name}"), &original);
        let mut all = Vec::new();
        for (convert, first) in [(false, FLAC), (true, CONVERTED)] {
            init(&library, convert, "cover_size = 500\ncover_file = true");
            let out = sync(&library);
            let steps = match convert {
                false => "copy 2 files",
                true => "convert 1 file to mp3-v9, copy 1 file",
            };
            let line = format!("A/X: {steps}, add cover.jpg\n");
            assert!(out.starts_with(&line), "{out}");
            let line = "\n[sync] in library.toml: cover_file = true, \
                        cover_size = 500\n";
            assert!(out.contains(line), "{out}");

            let made = media(&library);
            let paths: Vec<_> = made.keys().map(String::as_str).collect();
            assert_eq!(paths, [first, MP3, FILE]);
            assert_eq!(dimensions(&made[FILE]), want, "{name}");
            let same = fits && name == "cover.jpg";
            assert_eq!(made[FILE] == original, same, "{name}");
            for path in [first, MP3] {
                let cover = cover(&library, path);
                assert_eq!(dimensions(&cover), want, "{name}");
                let copy = format!("../ipod/{path}");
                assert_eq!(library.covers(&copy), front(&cover));
                all.push(cover);
            }
        }
        assert!(all.windows(2).all(|pair| pair[0] == pair[1]));
        if fits {
            init(&library, false, "");
            library.jeeves(&SYNC).unwrap();
            assert!(cover(&library, FLAC) == all[0], "a small one changed");
        }
        fs::remove_file(library.root.join("x").join(name)).unwrap();
    }
}

/// Covers are scaled from what `fix` embeds, so it makes no difference whether
/// it has run.
#[test]
fn a_source_that_is_not_fixed_yet() {
    for (convert, first) in [(false, FLAC), (true, CONVERTED)] {
        let library = Library::new(MUSIC);
        album(&library, "x", "X");
        let large = jpeg(1300, 1100, 1);
        // `fix` would make the larger one the cover file.
        library.write("x/front.jpg", &large);
        library.embed(
            "x/1.flac",
            &[
                ("Front Cover", &jpeg(400, 400, 2)),
                ("Back Cover", &jpeg(90, 90, 3)),
            ],
        );
        init(&library, convert, "cover_size = 300\ncover_file = true");
        let out = sync(&library);
        assert!(out.contains(", add cover.jpg\n"), "{out}");
        let early = media(&library);
        assert_eq!(dimensions(&early[FILE]), (300, 254));
        assert_eq!(early.len(), 3, "front.jpg isn't synced");
        assert_eq!(dimensions(&cover(&library, first)), (300, 254));

        library.jeeves(&["fix", "--yes"]).unwrap();
        init(&library, convert, "cover_size = 300\ncover_file = true");
        // Now every source file holds the cover, so the plan doesn't.
        sync(&library);
        assert!(media(&library) == early);
    }
}

#[test]
fn tracks_with_their_own_covers() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let (large, small) = (png(1100, 700, 1), jpeg(120, 100, 2));
    library.embed("x/1.flac", &[("Front Cover", &large)]);
    library.embed("x/2.mp3", &[("Front Cover", &small)]);
    library.write("x/cover.jpg", jpeg(400, 400, 4));
    let overrides = "x/.jeeves/overrides.toml";
    library.write(overrides, "[normalize]\nart = \"track\"\n");
    let settings = "cover_size = 128\ncover_file = true";
    for (convert, first) in [(false, FLAC), (true, CONVERTED)] {
        init(&library, convert, settings);
        sync(&library);
        // The cover file isn't used, so it isn't synced either.
        assert_eq!(media(&library).len(), 2);
        assert_eq!(dimensions(&cover(&library, first)), (128, 82));
        assert_eq!(library.covers(&format!("../ipod/{MP3}")), front(&small));
    }
    let early = media(&library);
    library.jeeves(&["fix", "--yes"]).unwrap();
    init(&library, true, settings);
    sync(&library);
    assert!(media(&library) == early);
}

#[test]
fn covers_that_are_missing_or_unreadable() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    init(&library, true, "cover_size = 100\ncover_file = true");
    let out = sync(&library);
    assert!(!out.contains("add "), "{out}");
    assert_eq!(media(&library).len(), 2);
    assert!(library.covers(&format!("../ipod/{MP3}")).is_empty());

    // `fix` leaves a damaged one alone if there is no other.
    let mut damaged = jpeg(600, 600, 1);
    damaged.truncate(damaged.len() / 2);
    library.embed("x/2.mp3", &[("Front Cover", &damaged)]);
    init(&library, true, "cover_size = 100\ncover_file = true");
    sync(&library);
    assert_eq!(media(&library).len(), 2);
    assert_eq!(library.covers(&format!("../ipod/{MP3}")), front(&damaged));
}

/// The name is always the same, and says what the image is.
#[test]
fn cover_files_with_odd_names() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let image = png(90, 90, 1);
    library.write("x/Cover.JPG", &image);
    library.write("x/notes.txt", "x");
    init(&library, false, "cover_file = true");
    sync(&library);
    let made = media(&library);
    assert_eq!(made.len(), 3);
    assert_eq!(dimensions(&made[FILE]), (90, 90));
}

/// Embedded covers only have a limit with `convert` or `cover_size`, and the
/// cover file always has one.
#[test]
fn sizes_that_are_set_or_not() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let (default, full) = ((500, 400), (1100, 880));
    let sizes = [
        // What is embedded without `convert` and with it, and the cover file.
        ("", (1024, 819), default, default),
        ("cover_size = 65535", (1024, 819), (1024, 819), full),
        ("cover_size = 100", (100, 80), (100, 80), (100, 80)),
        ("cover_size = 750", (750, 600), (750, 600), (750, 600)),
    ];
    for (name, original, sizes) in [
        ("cover.jpg", jpeg(1100, 880, 1), &sizes[..]),
        ("cover.png", png(1100, 880, 2), &sizes[..2]),
    ] {
        library.write(&format!("x/{name}"), &original);
        for (size, plain, converted, file) in sizes {
            for (convert, first) in [(false, FLAC), (true, CONVERTED)] {
                init(&library, convert, &format!("{size}\ncover_file = true"));
                library.jeeves(&SYNC).unwrap();
                assert_synced(&library);
                let want = if convert { converted } else { plain };
                // Files that are only copied get the same.
                for path in [first, MP3] {
                    let got = dimensions(&cover(&library, path));
                    assert_eq!(got, *want, "{size} {path}");
                }
                let made = &media(&library)[FILE];
                assert_eq!(dimensions(made), *file, "{size}");
                let same = *file == full && name == "cover.jpg";
                assert_eq!(*made == original, same, "{size}");
            }
        }
        fs::remove_file(library.root.join("x").join(name)).unwrap();
    }
}

/// Copies without any settings are what `fix` embeds, byte for byte.
#[test]
fn covers_without_convert_stay_as_they_are() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let image = jpeg(1000, 900, 1);
    library.write("x/cover.jpg", &image);
    init(&library, false, "");
    sync(&library);
    assert_eq!(media(&library).len(), 2);
    for path in [FLAC, MP3] {
        assert!(cover(&library, path) == image);
    }
    // `convert` alone makes them smaller, also in the file that is copied.
    configure(&library, true, "");
    sync(&library);
    for path in [CONVERTED, MP3] {
        assert_eq!(dimensions(&cover(&library, path)), (500, 450));
    }
}

/// Simple players can't show these, so they are encoded again at any size.
#[test]
fn cover_files_that_are_not_baseline_jpegs() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let clear = RgbaImage::from_pixel(80, 80, Rgba([255, 255, 255, 0]));
    let mut transparent = Cursor::new(Vec::new());
    clear.write_to(&mut transparent, ImageFormat::Png).unwrap();
    let progressive = include_bytes!("progressive.jpg").to_vec();
    // An extended one differs only in its marker if it has 8 bits.
    let mut extended = jpeg(70, 50, 1);
    let frame = extended.windows(2).position(|w| w == [0xff, 0xc0]);
    extended[frame.unwrap() + 1] = 0xc1;
    for (name, original, want) in [
        ("cover.jpg", extended.clone(), (70, 50)),
        ("cover.jpg", progressive, (24, 24)),
        ("cover.png", transparent.into_inner(), (80, 80)),
    ] {
        library.write(&format!("x/{name}"), &original);
        for convert in [false, true] {
            init(&library, convert, "cover_file = true");
            sync(&library);
            let made = media(&library);
            assert_eq!(made.len(), 3, "{name} is there too");
            assert_eq!(dimensions(&made[FILE]), want);
            // From the same original, without scaling. `fix` embeds an
            // extended one as it is.
            let embedded = cover(&library, MP3);
            assert_eq!(embedded == made[FILE], original != extended);
            assert_eq!(embedded == original, original == extended);
        }
        fs::remove_file(library.root.join("x").join(name)).unwrap();
    }
    let made = image::load_from_memory(&media(&library)[FILE]).unwrap();
    assert_eq!(made.into_rgb8().get_pixel(40, 40).0, [0, 0, 0]);
}

/// Adds EXIF data which says to turn a JPEG clockwise.
fn turned(jpeg: &[u8]) -> Vec<u8> {
    let exif = b"\xff\xd8\xff\xe1\0\x22Exif\0\0MM\0\x2a\0\0\0\x08\
                 \0\x01\x01\x12\0\x03\0\0\0\x01\0\x06\0\0\0\0\0\0";
    [&exif[..], &jpeg[2..]].concat()
}

/// Whether an image is red at the top and blue at the bottom.
fn is_upright(image: &[u8]) -> bool {
    let image = image::load_from_memory(image).unwrap().into_rgb8();
    let red = |x, y| image.get_pixel(x, y).0[0] > 128;
    let (right, bottom) = (image.width() - 1, image.height() - 1);
    red(0, 0) && red(right, 0) && !red(0, bottom) && !red(right, bottom)
}

/// An embedded cover that fits keeps its EXIF data instead.
#[test]
fn rotated_covers_are_made_upright() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let halves = |width, height| {
        let image = RgbImage::from_fn(width, height, |x, _| {
            Rgb(if x < width / 2 {
                [255, 0, 0]
            } else {
                [0, 0, 255]
            })
        });
        let mut out = Cursor::new(Vec::new());
        image.write_to(&mut out, ImageFormat::Jpeg).unwrap();
        turned(&out.into_inner())
    };
    for (original, want, fits) in [
        (halves(400, 200), (200, 400), true),
        (halves(800, 400), (250, 500), false),
        // `fix` makes this one smaller too.
        (halves(1600, 800), (250, 500), false),
    ] {
        library.write("x/cover.jpg", &original);
        for (convert, first) in [(false, FLAC), (true, CONVERTED)] {
            init(&library, convert, "cover_size = 500\ncover_file = true");
            sync(&library);
            let file = &media(&library)[FILE];
            assert_eq!(dimensions(file), want);
            assert!(is_upright(file));
            for path in [first, MP3] {
                let cover = cover(&library, path);
                assert_eq!(cover == original, fits);
                if !fits {
                    assert_eq!(dimensions(&cover), want);
                    assert!(is_upright(&cover));
                }
            }
        }
    }
}

/// As in `status` and `fix`, whether its header is damaged or only the rest.
#[test]
fn a_cover_file_that_cannot_be_read() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let mut half = jpeg(600, 600, 1);
    half.truncate(half.len() / 2);
    for damaged in [&b"x"[..], &half] {
        library.write("x/cover.jpg", damaged);
        for settings in ["", "cover_file = true"] {
            init(&library, false, settings);
            let err = refused(&library);
            assert!(err.contains("can't read the cover cover.jpg"), "{err}");
        }
    }
}

#[test]
fn settings_that_change() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    library.write("x/cover.jpg", jpeg(800, 800, 1));
    // All settings, and the lines of the manifest that say how files are made.
    let settings = ["", "cover_size = 300", "cover_file = true"];
    let made = |text: &str| -> Vec<String> {
        let of = ["name = ", "source = ", "made = ", "hash = \"mpeg"];
        let lines = text.lines();
        lines
            .filter(|line| of.iter().any(|start| line.starts_with(start)))
            .map(str::to_owned)
            .collect()
    };
    // What is left out differs between a new copy and an updated one.
    let content = |text: &str| -> Vec<String> {
        let lines = text.lines().filter(|line| {
            !line.starts_with("size = ") && !line.starts_with("modified = ")
        });
        lines.map(str::to_owned).collect()
    };
    let covers = || {
        let media = media(&library);
        let of = |path: &String| match path.ends_with(".jpg") {
            true => vec![md5(&media[path])],
            false => library.covers(&format!("../ipod/{path}")),
        };
        media.keys().map(|p| (p.clone(), of(p))).collect::<Vec<_>>()
    };
    let (mut manifests, mut wanted) = (Vec::new(), Vec::new());
    for old in settings {
        init(&library, true, old);
        sync(&library);
        manifests.push(manifest(&library));
        wanted.push(covers());
    }
    for old in settings {
        for (i, new) in settings.iter().enumerate() {
            init(&library, true, old);
            sync(&library);
            configure(&library, true, new);
            let out = sync(&library);
            assert_eq!(*new == old, out == "no changes\n", "{out}");
            assert!(!out.contains("convert "), "{out}");
            assert_eq!(content(&manifest(&library)), content(&manifests[i]));
            assert_eq!(covers(), wanted[i], "{old} {new}");
        }
    }
    // Only the covers differ, so nothing has to be encoded again.
    assert_eq!(made(&manifests[0]), made(&manifests[1]));
    assert_eq!(made(&manifests[0]), made(&manifests[2]));
    let line = |text: &str| {
        let mut lines = text.lines();
        lines
            .find(|l| l.starts_with("cover = "))
            .unwrap()
            .to_owned()
    };
    assert!(line(&manifests[0]).contains("500x500 JPEG"));
    assert!(line(&manifests[1]).contains("300x300 JPEG"));
    assert_ne!(line(&manifests[0]), line(&manifests[1]));
    assert_eq!(line(&manifests[0]), line(&manifests[2]));
    let file = &media(&library)[FILE];
    assert_eq!(dimensions(file), (500, 500));
    let hash = md5(file);
    let added = format!("\n[added.\"cover.jpg\"]\nhash = \"md5:{hash}\"\n");
    assert!(manifests[2].contains(&added), "{}", manifests[2]);
    assert!(!manifests[0].contains("added") && !manifests[1].contains("added"));

    // Off is the same as not set, and so is the default size.
    init(&library, true, "");
    sync(&library);
    configure(&library, true, "cover_size = 500\ncover_file = false");
    assert_synced(&library);
    // All sizes that the cover fits in are the same.
    configure(&library, true, "cover_size = 800");
    let out = sync(&library);
    assert!(out.starts_with("A/X: change tags of 2 files\n"), "{out}");
    assert!(cover(&library, CONVERTED) == jpeg(800, 800, 1));
    configure(&library, true, "cover_size = 5000");
    assert_synced(&library);

    // Another size also replaces the cover file.
    configure(&library, true, "cover_size = 5000\ncover_file = true");
    sync(&library);
    assert!(media(&library)[FILE] == jpeg(800, 800, 1));
    configure(&library, true, "cover_size = 200\ncover_file = true");
    let out = sync(&library);
    let line = "A/X: change tags of 2 files, replace cover.jpg\n";
    assert!(out.starts_with(line), "{out}");
    assert_eq!(dimensions(&media(&library)[FILE]), (200, 200));
    configure(&library, true, "");
    sync(&library);

    // Another cover file only matters if it is synced, or embedded.
    library.write("x/cover.jpg", jpeg(810, 800, 1));
    let out = sync(&library);
    assert!(out.starts_with("A/X: change tags of 2 files\n"), "{out}");
}

#[test]
fn a_cover_file_that_was_changed_here() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let image = jpeg(80, 80, 1);
    library.write("x/cover.jpg", &image);
    init(&library, false, "cover_file = true");
    sync(&library);
    let copy = "../ipod/A/X/cover.jpg";
    library.write(copy, "mine");
    let out = sync(&library);
    let want = "A/X: undo changes made here (1 edited): replace cover.jpg\n";
    assert!(out.starts_with(want), "{out}");
    assert_eq!(fs::read(library.root.join(copy)).unwrap(), image);
    fs::remove_file(library.root.join(copy)).unwrap();
    let out = sync(&library);
    let want = "A/X: undo changes made here (1 deleted): add cover.jpg\n";
    assert!(out.starts_with(want), "{out}");
    // The same content with another time is fine.
    library.write(copy, image);
    assert_eq!(library.jeeves(&SYNC).unwrap(), "no changes\n");
    assert_synced(&library);

    // Something in the way isn't replaced or added to.
    init(&library, false, "cover_file = true");
    library.write(copy, "mine");
    assert!(refused(&library).contains("is in the way"));
}

/// Runs a sync while a shell command changes the source's cover during the
/// review, and checks that nothing is written.
fn cover_changes_after_the_review(meanwhile: &str) {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    let server = Server::new();
    library.write("new.jpg", jpeg(300, 300, 2));
    for settings in ["", "cover_size = 100", "cover_file = true"] {
        library.write("x/cover.jpg", jpeg(300, 300, 1));
        init(&library, false, settings);
        let args = ["-C", "../ipod", "sync"];
        let out = server.type_after(&library, &args, "y\n", meanwhile);
        assert!(out.contains("changed since it was read"), "{out}");
        assert!(!out.contains("synced 1 item"), "{out}");
        assert!(media(&library).is_empty(), "{settings}");
        assert!(!library.exists("../ipod/.jeeves/manifest/1.toml"));
    }
}

#[test]
fn a_cover_that_is_replaced_after_the_review() {
    cover_changes_after_the_review("cp new.jpg x/cover.jpg");
}

#[test]
fn a_cover_that_is_deleted_after_the_review() {
    cover_changes_after_the_review("rm x/cover.jpg");
}

#[test]
fn scaled_covers_are_remembered() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    library.write("x/cover.jpg", jpeg(600, 600, 1));
    init(&library, false, "cover_size = 200\ncover_file = true");
    // The sizes in the review are the same with the cache.
    let review = || {
        let mut command =
            library.command(&["-C", "../ipod", "sync", "--dry-run"]);
        let out = command.env("JEEVES_FREE", "1000000").output().unwrap();
        assert!(out.status.success(), "{out:?}");
        String::from_utf8(out.stdout).unwrap()
    };
    assert_eq!(review(), review());
    library.jeeves(&SYNC).unwrap();
    // A wrong note is believed, so nothing was scaled. There is one for what is
    // embedded, and one for the cover file, which starts with its size.
    for (is_file, note) in [
        (false, "md5:00 1x1 JPEG, 1 bytes"),
        (true, "1 md5:00 1x1 JPEG, 1 bytes"),
    ] {
        let mut wrong = 0;
        for (path, text) in snapshot(&library.cache.join("jeeves/notes")) {
            let text = String::from_utf8(text).unwrap();
            let is_other = text.starts_with("md5:") == is_file;
            if text.contains(" 200x200 ") && !is_other {
                fs::write(path, note).unwrap();
                wrong += 1;
            }
        }
        assert_eq!(wrong, 1);
        let err = library.jeeves(&SYNC).unwrap_err();
        assert!(err.contains("x: changed since it was read"), "{err}");
        fs::remove_dir_all(&library.cache).unwrap();
        assert_synced(&library);
    }
}

#[test]
fn a_kill_at_any_point_is_recovered_from() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    library.write("x/cover.jpg", jpeg(300, 300, 1));
    let settings = "cover_size = 100\ncover_file = true";
    init(&library, false, settings);
    sync(&library);
    let want = media(&library);
    let mut at = 0;
    loop {
        at += 1;
        init(&library, false, settings);
        let mut command = library.command(&SYNC);
        command.env("JEEVES_CRASH_AT", at.to_string());
        let out = command.output().unwrap();
        if out.status.success() {
            break;
        }
        assert_eq!(out.status.signal(), Some(9), "{at}: {out:?}");
        let now = media(&library);
        assert!(now.is_empty() || now == want, "{at}");
        library.jeeves(&SYNC).unwrap();
        assert!(media(&library) == want, "{at}");
        assert!(!library.exists("../ipod/.jeeves/staging"), "{at}");
        assert_synced(&library);
    }
    assert!(at > 5, "{at}");
}

#[test]
fn bad_settings() {
    let library = Library::new(MUSIC);
    album(&library, "x", "X");
    init(&library, false, "");
    let size = "[sync] cover_size must be a whole number from 64 to 65535";
    let flag = "[sync] cover_file must be true or false";
    for (setting, problem) in [
        ("cover_size = 63", size),
        ("cover_size = 65536", size),
        ("cover_size = -500", size),
        ("cover_size = \"500\"", size),
        ("cover_size = 500.0", size),
        ("cover_size = true", size),
        ("cover_file = 1", flag),
        ("cover_file = \"cover.jpg\"", flag),
        ("cover = 500", "[sync] unknown setting: cover"),
        ("art = \"track\"", "[sync] unknown setting: art"),
    ] {
        configure(&library, false, setting);
        for command in ["sync", "status"] {
            let args = ["-C", "../ipod", command];
            let err = library.jeeves(&args).unwrap_err();
            assert!(err.contains(problem), "{setting}: {err}");
        }
    }
    let good = library.read(CONFIG).replace("art = \"track\"", "");
    library.write(CONFIG, good.replace("[sync]", "sync = 1"));
    let err = refused(&library);
    assert!(err.contains("sync must be a table"), "{err}");
    for size in [64, 65535] {
        configure(&library, false, &format!("cover_size = {size}"));
        library
            .jeeves(&["-C", "../ipod", "sync", "--dry-run"])
            .unwrap();
    }

    let config = library.read(".jeeves/library.toml");
    let text = format!("{config}\n[sync]\ncover_file = true\n");
    library.write(".jeeves/library.toml", text);
    let err = library.jeeves(&["status"]).unwrap_err();
    assert!(err.contains("[sync] needs sync_from"), "{err}");
}

/// Books have no covers that Jeeves knows of yet.
#[test]
fn a_kind_without_covers() {
    let names = "[names]\npath = [\"{{ author }}\"]\nfile = \"{{ title }}\"\n";
    let library =
        Library::new(&format!("version = 1\nkind = \"books\"\n\n{names}"));
    fs::create_dir(library.root.join("../ipod")).unwrap();
    library
        .jeeves(&["-C", "../ipod", "init", "--from", "../library"])
        .unwrap();
    let text = library.read(CONFIG);
    assert!(!text.contains("cover") && !text.contains("sync]"), "{text}");
    let text = text.replace("[names]", "[sync]\ncover_file = true\n[names]");
    library.write(CONFIG, text);
    let err = refused(&library);
    assert!(err.contains("[sync] unknown setting: cover_file"), "{err}");
}
