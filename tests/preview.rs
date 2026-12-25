//! Shows covers in the review, and chooses one with `import --cover`.

mod common;

use std::fs;
use std::process::Command;

use common::musicbrainz::{OTHER, Server};
use common::{Library, MUSIC, front, jpeg, png, snapshot};

const ITEM: &str = "The Band/Test Release (1999)";
const FIRST: &str = "../rip/01. a.flac";
const SECOND: &str = "../rip/02. b.flac";
const GHOSTTY: [(&str, &str); 1] = [("TERM", "xterm-ghostty")];
const IMPORT: [&str; 4] = ["import", "--metadata", OTHER, "../rip"];
const START: &str = "\x1b_Ga=T,f=100,C=1,r=";

fn rip(config: &str) -> Library {
    let library = Library::new(config);
    library.flac(FIRST, 1, &[]);
    library.flac(SECOND, 2, &[]);
    library
}

fn track_art() -> String {
    format!("{MUSIC}\n[normalize]\nart = \"track\"\n")
}

fn unbase64(text: &str) -> Vec<u8> {
    let script = "import base64, sys; sys.stdout.buffer.write(\
                  base64.b64decode(sys.argv[1], validate=True))";
    // Longer than an argument can be on Linux.
    let mut out = Vec::new();
    for part in text.as_bytes().chunks(1 << 16) {
        let part = std::str::from_utf8(part).unwrap();
        let mut python = Command::new("python3");
        let run = python.args(["-I", "-c", script, part]).output().unwrap();
        assert!(run.status.success());
        out.extend(run.stdout);
    }
    out
}

/// One image as drawn.
struct Drawn {
    caption: String,
    rows: u32,
    chunks: usize,
    image: image::DynamicImage,
}

/// Splits what a terminal was sent into the images and the text around them,
/// and checks every escape sequence.
fn split(out: &str) -> (Vec<Drawn>, String) {
    let mut images = Vec::new();
    let mut text = String::new();
    let mut rest = out;
    while let Some((before, after)) = rest.split_once(START) {
        let (rows, mut after) = after.split_once(',').unwrap();
        // Room for the image, and back up to where it starts.
        let room = format!(
            "{}\x1b[{rows}A    ",
            "\n".repeat(rows.parse::<usize>().unwrap() + 1)
        );
        let before = before.strip_suffix(&room).expect("room for the image");
        let caption = before.rsplit('\n').next().unwrap().to_owned();
        text.push_str(before);
        text.push('\n');

        let (mut data, mut chunks) = (String::new(), 0);
        loop {
            let (sequence, next) = after.split_once("\x1b\\").unwrap();
            let (keys, chunk) = sequence.split_once(';').unwrap();
            chunks += 1;
            data.push_str(chunk);
            assert!(chunk.len() <= 4096);
            if keys == "q=2,m=0" {
                after = next;
                break;
            }
            assert_eq!(keys, "q=2,m=1");
            assert_eq!(chunk.len(), 4096);
            after = next.strip_prefix("\x1b_G").unwrap();
        }
        let end = format!("\r\x1b[{rows}B\n");
        rest = after.strip_prefix(&end).expect("the cursor moves below");
        let data = unbase64(&data);
        let format = image::ImageFormat::Png;
        images.push(Drawn {
            caption,
            rows: rows.parse().unwrap(),
            chunks,
            image: image::load_from_memory_with_format(&data, format).unwrap(),
        });
    }
    text.push_str(rest);
    assert!(!text.contains('\x1b'), "{text:?}");
    (images, text)
}

fn captions(images: &[Drawn]) -> Vec<&str> {
    images.iter().map(|image| image.caption.as_str()).collect()
}

/// Has fine detail, so that it stays large when compressed.
fn noisy(side: u32) -> Vec<u8> {
    let image = image::RgbImage::from_fn(side, side, |x, y| {
        let n = (x * 7919 + y * 104_729).wrapping_mul(2_654_435_761);
        image::Rgb([(n >> 8) as u8, (n >> 16) as u8, (n >> 24) as u8])
    });
    let mut out = std::io::Cursor::new(Vec::new());
    image.write_to(&mut out, image::ImageFormat::Png).unwrap();
    out.into_inner()
}

#[test]
fn a_small_cover_is_sent_exactly() {
    let library = rip(MUSIC);
    let cover = png(2, 2, 7);
    library.write("../rip/cover.png", &cover);
    let out = Server::new().type_in(&library, &GHOSTTY, &IMPORT, "n\n");
    let (images, _) = split(&out);
    assert_eq!(captions(&images), ["  cover.png:"]);
    let sent = images[0].image.to_rgb8();
    let original = image::load_from_memory(&cover).unwrap().to_rgb8();
    assert_eq!(sent, original);

    // Only one chunk, just above the question.
    assert_eq!((images[0].rows, images[0].chunks), (12, 1));
    let (before, after) = out.split_once("\x1b_G").unwrap();
    let room = "\n".repeat(13);
    let caption = format!("\n\n  cover.png:{room}\x1b[12A    ");
    assert!(before.ends_with(&caption), "{before:?}");
    assert!(after.starts_with("a=T,f=100,C=1,r=12,q=2,m=0;iVBORw0KGgo"));
    let end = "\x1b\\\r\x1b[12B\nImport this? [Y/n/e] ";
    assert!(after.contains(end), "{after:?}");
}

#[test]
fn a_large_cover_is_scaled_and_sent_in_chunks() {
    let library = rip(MUSIC);
    let cover = noisy(1200);
    library.write("../rip/folder.png", &cover);
    let server = Server::new();
    let out = server.type_in(&library, &GHOSTTY, &IMPORT, "y\n");
    let (images, text) = split(&out);
    // The copy that files embed looks the same, so it isn't drawn too.
    assert_eq!(captions(&images), ["  cover.png:"]);
    assert_eq!(images[0].image.width(), 480);
    assert_eq!(images[0].image.height(), 480);
    assert!(images[0].chunks > 10, "{}", images[0].chunks);
    assert!(text.contains("imported "), "{text}");
    let made = fs::read(library.root.join(ITEM).join("cover.png")).unwrap();
    assert!(made == cover);
    library.assert_settled();
}

#[test]
fn wide_covers_take_fewer_rows() {
    let library = rip(MUSIC);
    library.write("../rip/cover.jpg", jpeg(900, 300, 1));
    let out = Server::new().type_in(&library, &GHOSTTY, &IMPORT, "n\n");
    let (images, _) = split(&out);
    assert_eq!(images[0].rows, 6);
    assert_eq!(
        (images[0].image.width(), images[0].image.height()),
        (480, 160)
    );
}

#[test]
fn other_terminals_get_only_text() {
    let library = rip(MUSIC);
    library.write("../rip/cover.jpg", jpeg(300, 300, 1));
    let server = Server::new();
    let run = |env: &[(&str, &str)]| {
        let out = server.type_in(&library, env, &IMPORT, "n\n");
        assert!(out.contains("Import this?"), "{out}");
        out
    };
    let plain = run(&[("TERM", "xterm-256color")]);
    assert!(!plain.contains('\x1b'), "{plain:?}");
    let ghostty = GHOSTTY[0];
    for env in [
        &[("TERM", "dumb")][..],
        &[],
        // Started from Ghostty.
        &[("TERM", "tmux-256color"), ("TERM_PROGRAM", "ghostty")],
        &[("TERM", "alacritty"), ("TERM_PROGRAM", "ghostty")],
        &[ghostty, ("TMUX", "/tmp/tmux-501/default,1,0")],
        &[ghostty, ("STY", "1.screen")],
        &[ghostty, ("ZELLIJ", "0")],
    ] {
        assert_eq!(run(env), plain, "{env:?}");
    }
    assert!(run(&[("TERM", "xterm-kitty")]).contains(START));

    // Neither does a pipe.
    let mut command = server.command(&library, &IMPORT);
    let out = command.arg("--dry-run").envs(GHOSTTY).output().unwrap();
    assert!(out.status.success(), "{out:?}");
    assert!(!out.stdout.contains(&0x1b) && !out.stderr.contains(&0x1b));
}

#[test]
fn fix_and_update_show_new_covers() {
    let library = rip(MUSIC);
    let server = Server::new();
    let yes = ["import", "--yes", "--metadata", OTHER, "../rip"];
    server.run(&library, &yes).unwrap();
    server.set_cover(OTHER, &png(1100, 1100, 1));
    let out = server.type_in(&library, &GHOSTTY, &["update"], "y\n");
    let (images, text) = split(&out);
    assert_eq!(captions(&images), ["  cover.png:"]);
    assert!(text.contains("updated 1 item"), "{text}");

    // Only the embedded copies change.
    library.write(&format!("{ITEM}/cover.png"), png(500, 500, 2));
    let out = server.type_in(&library, &GHOSTTY, &["fix"], "y\n");
    let (images, text) = split(&out);
    assert_eq!(captions(&images), ["  cover:"]);
    assert!(text.contains("fixed 1 item"), "{text}");
    let out = server.type_in(&library, &GHOSTTY, &["fix"], "");
    assert_eq!(out, "no changes\n");

    // Other changes draw nothing.
    let overrides = format!("{ITEM}/.jeeves/overrides.toml");
    library.write(&overrides, "[item]\ngenre = \"Jazz\"\n");
    let out = server.type_in(&library, &GHOSTTY, &["fix"], "n\n");
    assert!(out.contains("Jazz") && !out.contains('\x1b'), "{out:?}");
}

/// With `art = "track"`, an album can have an image for every file.
#[test]
fn only_some_of_many_covers_are_drawn() {
    let library = Library::new(&track_art());
    let mut lock = String::from(
        "version = 1\nmetadata = \"none\"\n\n[item]\nalbum = \"Loose\"\n\
         albumartist = \"Me\"\n",
    );
    for number in 1..=9 {
        let title = format!("T{number}");
        let path = format!("Me/Loose/0{number}. {title}.flac");
        let md5 = library.flac(&path, number, &[]);
        // Too large to embed as they are, and the last two are the same.
        let image = png(1030, 1030, number.min(8) as u8);
        library.embed(&path, &[("Front Cover", &image)]);
        lock += &format!(
            "\n[file.\"1-0{number}\"]\nname = \"0{number}. {title}.flac\"\n\
             hash = \"flac-md5:{md5}\"\ntitle = \"{title}\"\ndisc = 1\n\
             number = {number}\n"
        );
    }
    library.write("Me/Loose/.jeeves/lock.toml", lock);
    let server = Server::new();
    let out = server.type_in(&library, &GHOSTTY, &["fix"], "n\n");
    let (images, text) = split(&out);
    let want: Vec<_> = (1..=6).map(|n| format!("  1-0{n} cover:")).collect();
    assert_eq!(captions(&images), want);
    assert!(text.contains("\n2 more images not drawn\n"), "{text}");
}

#[test]
fn covers_that_lost_are_listed() {
    let library = rip(MUSIC);
    let (small, shared) = (jpeg(200, 200, 1), jpeg(300, 250, 2));
    library.write("../rip/cover.jpg", &small);
    library.write("../rip/folder.jpg", &shared);
    library.embed(FIRST, &[("Front Cover", &shared)]);
    library.embed(SECOND, &[("Front Cover", &shared)]);
    let server = Server::new();
    let large = jpeg(400, 400, 3);
    server.set_cover(OTHER, &large);
    let args = ["import", "--dry-run", "--metadata", OTHER, "../rip"];
    let out = server.run(&library, &args).unwrap();
    let want = format!(
        "  cover not used:\n    300x250 JPEG, {} bytes, from folder.jpg, the \
         cover in 01. a.flac and 1 more\n    200x200 JPEG, {} bytes, from \
         cover.jpg\n\n",
        shared.len(),
        small.len()
    );
    assert!(out.contains(&want), "{out}");

    // The same image from elsewhere didn't lose.
    server.set_cover(OTHER, &shared);
    let out = server.run(&library, &args).unwrap();
    let list = out.split_once("  cover not used:\n").unwrap().1;
    assert!(list.starts_with("    200x200 JPEG"), "{out}");
    assert!(!list.contains("300x250"), "{out}");
}

#[test]
fn a_long_list_of_lost_covers_is_cut() {
    let library = rip(MUSIC);
    for (i, stem) in ["cover", "front", "art", "album"].iter().enumerate() {
        let side = 100 + i as u32;
        library.write(&format!("../rip/{stem}.jpg"), jpeg(side, side, 1));
        if i > 0 {
            let path = format!("../rip/{stem}.png");
            library.write(&path, png(side + 50, side + 50, 1));
        }
    }
    let args = ["import", "--dry-run", "--metadata", OTHER, "../rip"];
    let server = Server::new();
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("\n    1 more (use --all)\n"), "{out}");
    let all = [&args[..], &["--all"]].concat();
    let out = server.run(&library, &all).unwrap();
    assert!(!out.contains("use --all"), "{out}");
    assert!(out.contains("bytes, from cover.jpg\n"), "{out}");
}

#[test]
fn a_chosen_cover_wins_over_larger_ones() {
    let large = jpeg(900, 900, 1);
    // Two cover files and a damaged one don't matter any more.
    for other in [&jpeg(800, 800, 2)[..], b"no"] {
        let library = rip(MUSIC);
        library.write("../rip/cover.jpg", &large);
        library.write("../rip/cover.png", other);
        library.embed(FIRST, &[("Front Cover", &large)]);
        let own = jpeg(200, 200, 3);
        library.write("../my cover.jpg", &own);
        let server = Server::new();
        server.set_cover(OTHER, &large);

        let input = snapshot(&library.root.join("../rip"));
        let args = [
            &["import", "--yes", "--cover", "../my cover.jpg"],
            &IMPORT[1..],
        ];
        let out = server.run(&library, &args.concat()).unwrap();
        assert_eq!(server.cover_requests(), [""; 0]);
        assert!(out.contains(", from ../my cover.jpg\n"), "{out}");
        let lost = "    900x900 JPEG";
        let list = out.split_once("  cover not used:\n").unwrap().1;
        assert!(list.starts_with(lost), "{out}");
        assert_eq!(snapshot(&library.root.join("../rip")), input);
        assert!(fs::read(library.root.join("../my cover.jpg")).unwrap() == own);

        let dir = library.root.join(ITEM);
        assert!(fs::read(dir.join("cover.jpg")).unwrap() == own);
        assert!(!dir.join("cover.png").exists());
        for name in ["01. First.flac", "02. Other.flac"] {
            assert_eq!(library.covers(&format!("{ITEM}/{name}")), front(&own));
        }
        library.assert_settled();
    }
}

#[test]
fn a_cover_can_be_chosen_without_metadata() {
    let library = Library::new(MUSIC);
    for (path, tone, title) in [(FIRST, 1, "One"), (SECOND, 2, "Two")] {
        let tags = [("ALBUM", "Demo"), ("ALBUMARTIST", "Me"), ("TITLE", title)];
        library.flac(path, tone, &tags);
    }
    library.write("../rip/cover.jpg", jpeg(900, 900, 1));
    let own = jpeg(200, 200, 3);
    library.write("../own.jpg", &own);
    let server = Server::new();
    let args = [
        "import",
        "--yes",
        "--keep-tags",
        "--cover",
        "../own.jpg",
        "../rip",
    ];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains(", from ../own.jpg\n"), "{out}");
    assert_eq!(server.requests(), [""; 0]);
    assert_eq!(server.cover_requests(), [""; 0]);
    assert!(fs::read(library.root.join("Me/Demo/cover.jpg")).unwrap() == own);
    for name in ["01. One.flac", "02. Two.flac"] {
        assert_eq!(library.covers(&format!("Me/Demo/{name}")), front(&own));
    }
    library.assert_settled();
}

#[test]
fn the_approved_cover_is_imported_even_if_its_file_changes() {
    let library = rip(MUSIC);
    let (approved, later) = (jpeg(200, 200, 3), jpeg(300, 300, 4));
    library.write("../own.jpg", &approved);
    library.write("../later.jpg", &later);
    let args = [&IMPORT[..], &["--cover", "../own.jpg"]].concat();
    let change = "cp ../later.jpg ../own.jpg";
    let out = Server::new().type_after(&library, &args, "y\n", change);
    assert!(out.contains("imported "), "{out}");
    assert!(fs::read(library.root.join("../own.jpg")).unwrap() == later);

    let dir = library.root.join(ITEM);
    assert!(fs::read(dir.join("cover.jpg")).unwrap() == approved);
    for name in ["01. First.flac", "02. Other.flac"] {
        assert_eq!(library.covers(&format!("{ITEM}/{name}")), front(&approved));
    }
    library.assert_settled();
}

/// It isn't copied a second time under its own name.
#[test]
fn an_image_of_the_input_can_be_chosen() {
    let library = rip(MUSIC);
    let own = png(200, 200, 3);
    library.write("../rip/cover.jpg", jpeg(500, 500, 1));
    library.write("../rip/front.png", &own);
    let args = [
        &["import", "--yes", "--cover", "../rip/front.png"],
        &IMPORT[1..],
    ];
    Server::new().run(&library, &args.concat()).unwrap();
    let dir = library.root.join(ITEM);
    assert!(fs::read(dir.join("cover.png")).unwrap() == own);
    assert!(!dir.join("cover.jpg").exists());
    assert!(!dir.join("front.png").exists());
    library.assert_settled();
}

#[test]
fn a_chosen_cover_that_cannot_be_used_is_an_error() {
    let server = Server::new();
    let fails = |library: &Library, cover: &str, problem: &str| {
        let before = snapshot(&library.root);
        // Checked before the input, which doesn't exist.
        let args = ["import", "--yes", "--cover", cover, "../missing"];
        let err = server.run(library, &args).unwrap_err();
        assert!(err.contains(cover) && err.contains(problem), "{err}");
        assert_eq!(snapshot(&library.root), before);
        assert_eq!(server.requests(), [""; 0]);
        assert_eq!(server.cover_requests(), [""; 0]);
    };

    let library = Library::new(MUSIC);
    let mut cut = jpeg(500, 500, 1);
    cut.truncate(cut.len() / 2);
    library.write("../cut.jpg", cut);
    library.write("../cover.gif", b"GIF89a\x01\0\x01\0\0\0\0");
    library.write("../good.jpg", jpeg(100, 100, 1));
    fails(&library, "../none.jpg", "No such file");
    fails(&library, "../library", "directory");
    fails(&library, "../cut.jpg", "the image is cut short");
    fails(&library, "../cover.gif", "not a JPEG or PNG image");

    let library = Library::new(&track_art());
    library.write("../good.jpg", jpeg(100, 100, 1));
    fails(&library, "../good.jpg", "art is \"track\"");

    let books = MUSIC.replace("\"music\"", "\"books\"");
    let library = Library::new(&books.replace(
        &books[books.find("[names]").unwrap()..],
        "[names]\npath = [\"{{ title }}\"]\nfile = \"{{ title }}\"\n",
    ));
    library.write("../good.jpg", jpeg(100, 100, 1));
    fails(
        &library,
        "../good.jpg",
        "this kind of library has no covers",
    );
}

#[test]
fn turning_down_a_cover_says_how_to_choose_one() {
    let help = "help: choose another cover with --cover FILE";
    let library = rip(MUSIC);
    let server = Server::new();
    let out = server.type_into(&library, &IMPORT, "n\n");
    assert!(!out.contains("help:"), "{out}");

    let own = jpeg(300, 300, 1);
    library.write("../rip/cover.jpg", &own);
    let out = server.type_into(&library, &IMPORT, "n\n");
    assert!(out.contains(help), "{out}");
    let dry = [&IMPORT[..], &["--dry-run"]].concat();
    let out = server.run(&library, &dry).unwrap();
    assert!(!out.contains("help:"), "{out}");
    let chosen = [&IMPORT[..], &["--cover", "../rip/cover.jpg"]].concat();
    let out = server.type_into(&library, &chosen, "n\n");
    assert!(!out.contains("help:"), "{out}");
}
