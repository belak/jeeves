//! Imports generated rips, with metadata from a fake server.

mod common;

use std::fs;
use std::os::unix::process::ExitStatusExt;

use common::musicbrainz::{ID, OTHER, Server};
use common::{Library, MUSIC, snapshot};

const TARGET: &str = "The Band & Guest/Test Release (2001)";

/// A rip without tags, split into a folder for each disc.
fn rip() -> Library {
    let library = Library::new(MUSIC);
    library.flac("../rip/CD1/01. first.flac", 1, &[("ENCODER", "X")]);
    library.flac("../rip/CD1/02. second.flac", 2, &[]);
    library.flac("../rip/CD2/01. third.flac", 3, &[]);
    library.write("../rip/CD1/rip.log", "log one");
    library.write("../rip/scans/front.png", "scan");
    library.write("../rip/.DS_Store", "junk");
    library
}

fn assert_imported(library: &Library) {
    library.assert_settled();
    let files = snapshot(&library.root);
    let files: Vec<_> = files
        .keys()
        .map(|p| p.strip_prefix(&library.root).unwrap().to_str().unwrap())
        .collect();
    assert_eq!(
        files,
        [
            ".jeeves/library.toml",
            &format!("{TARGET}/.jeeves/lock.toml"),
            &format!("{TARGET}/1.01. First.flac"),
            &format!("{TARGET}/1.02. Second.flac"),
            &format!("{TARGET}/2.01. Third.flac"),
            &format!("{TARGET}/CD1/rip.log"),
            &format!("{TARGET}/scans/front.png"),
        ]
    );
    assert!(!library.exists(".jeeves/import"));
    assert_eq!(
        library.tags(&format!("{TARGET}/1.02. Second.flac")),
        [
            "ALBUM=Test Release",
            "ALBUMARTIST=The Band & Guest",
            "ALBUMARTISTSORT=Band, The & Guest",
            "ARTIST=The Band feat. Guest",
            "DATE=2001-05-02",
            "DISCNUMBER=1",
            "DISCTOTAL=2",
            "MUSICBRAINZ_ALBUMARTISTID=aaaaaaaa-0000-0000-0000-000000000001",
            "MUSICBRAINZ_ALBUMARTISTID=aaaaaaaa-0000-0000-0000-000000000002",
            &format!("MUSICBRAINZ_ALBUMID={ID}"),
            "MUSICBRAINZ_ARTISTID=aaaaaaaa-0000-0000-0000-000000000001",
            "MUSICBRAINZ_ARTISTID=aaaaaaaa-0000-0000-0000-000000000002",
            "MUSICBRAINZ_RELEASEGROUPID=bbbbbbbb-0000-0000-0000-000000000001",
            "MUSICBRAINZ_RELEASETRACKID=rt-2",
            "MUSICBRAINZ_TRACKID=rec-2",
            "ORIGINALDATE=1999",
            "REPLAYGAIN_ALBUM_GAIN=2.74 dB",
            "REPLAYGAIN_ALBUM_PEAK=0.302124",
            "REPLAYGAIN_TRACK_GAIN=2.74 dB",
            "REPLAYGAIN_TRACK_PEAK=0.302124",
            "TITLE=Second",
            "TRACKNUMBER=2",
            "TRACKTOTAL=2",
        ]
    );
}

#[test]
fn a_rip_becomes_a_settled_item() {
    let (library, server) = (rip(), Server::new());
    let input = library.root.join("../rip");
    let before = snapshot(&input);
    let url = format!("https://musicbrainz.org/release/{ID}");
    let out = server
        .run(&library, &["import", "--yes", "--metadata", &url, "../rip"])
        .unwrap();
    assert!(out.contains("- CD1/01. first.flac\n"), "{out}");
    assert!(out.contains("- X\n"), "a lost tag is shown: {out}");
    assert!(out.contains(&format!("imported {TARGET}\n")), "{out}");
    assert!(!out.contains("warning"), "{out}");
    assert_imported(&library);
    assert_eq!(snapshot(&input), before, "the input is left alone");

    let tags = library.tags(&format!("{TARGET}/1.01. First.flac"));
    assert!(tags.contains(&"COMPOSER=Comp One, Comp Two".into()));
    assert!(tags.contains(&"COMPOSERSORT=One, Comp, Two, Comp".into()));

    let lock = library.read(&format!("{TARGET}/.jeeves/lock.toml"));
    for line in [
        &format!("metadata = \"musicbrainz:{ID}\""),
        "metadata_id = \"rt-2\"",
        "artist_credit = [\"The Band\", \" feat. \", \"Guest\"]",
        "[file.2-01]",
    ] {
        assert!(lock.contains(&format!("{line}\n")), "{line}: {lock}");
    }

    // It is there now.
    let err = server
        .run(&library, &["import", "--yes", "--metadata", ID, "../rip"])
        .unwrap_err();
    assert!(err.contains("already exists"), "{err}");
    assert_imported(&library);
}

#[test]
fn a_kill_while_importing_leaves_all_or_nothing() {
    let server = Server::new();
    let args = ["import", "--yes", "--metadata", ID, "../rip"];
    let mut at = 0;
    loop {
        at += 1;
        let library = rip();
        let out = server
            .command(&library, &args)
            .env("JEEVES_CRASH_AT", at.to_string())
            .output()
            .unwrap();
        if out.status.success() {
            break;
        }
        assert_eq!(out.status.signal(), Some(9), "{at}");
        match library.exists(TARGET) {
            true => drop(library.jeeves(&["fix", "--yes"]).unwrap()),
            false => {
                assert_eq!(library.jeeves(&["status"]).unwrap(), "0 items\n");
                server.run(&library, &args).unwrap();
            }
        }
        assert_imported(&library);
    }
    assert!(at > 10, "only {at} crash points");
}

#[test]
fn a_dry_run_writes_nothing() {
    let (library, server) = (rip(), Server::new());
    let rip = library.root.join("../rip");
    let before = (snapshot(&library.root), snapshot(&rip));
    let args = ["import", "--dry-run", "--metadata", ID, "../rip"];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("+ 1.02. Second.flac\n"), "{out}");
    assert_eq!((snapshot(&library.root), snapshot(&rip)), before);
    assert!(!library.exists(".jeeves/import"));
}

#[test]
fn the_tags_can_name_the_release() {
    let library = Library::new(MUSIC);
    let server = Server::new();
    let tags = |track| {
        vec![
            ("MUSICBRAINZ_ALBUMID", ID),
            ("MUSICBRAINZ_RELEASETRACKID", track),
        ]
    };
    library.flac("../rip/a.flac", 1, &tags("rt-3"));
    library.flac("../rip/b.flac", 2, &tags("rt-1"));
    let out = server
        .run(&library, &["import", "--yes", "../rip"])
        .unwrap();
    assert!(out.contains("warning: no file for 1-02\n"), "{out}");
    assert!(library.exists(&format!("{TARGET}/2.01. Third.flac")));
    library.assert_settled();

    // Every request is for the release itself.
    let requests = server.requests();
    assert_eq!(requests.len(), 1, "{requests:?}");
}

/// The first of several values decides, whatever the others say.
#[test]
fn matching_uses_first_values() {
    let server = Server::new();
    let release = [("MUSICBRAINZ_ALBUMID", ID), ("MUSICBRAINZ_ALBUMID", OTHER)];
    let first = [
        ("TRACKNUMBER", "1/2"),
        ("TRACKNUMBER", "2"),
        ("DISCNUMBER", "2"),
        ("DISCNUMBER", "1"),
    ];
    let second = [
        ("MUSICBRAINZ_RELEASETRACKID", "rt-2"),
        ("MUSICBRAINZ_RELEASETRACKID", "rt-1"),
    ];
    let third = [
        ("MUSICBRAINZ_TRACKID", "rec-1"),
        ("MUSICBRAINZ_TRACKID", "rec-3"),
    ];
    for ext in ["flac", "mp3"] {
        let library = Library::new(MUSIC);
        for (i, own) in [&first[..], &second, &third].iter().enumerate() {
            let tags = [&release[..], own].concat();
            let (path, tone) = (format!("../rip/{i}.{ext}"), i as i16 + 1);
            match ext {
                "flac" => drop(library.flac(&path, tone, &tags)),
                _ => library.mp3(&path, tone, &tags),
            }
        }
        let args = ["import", "--yes", "../rip"];
        let out = server.run(&library, &args).unwrap();
        for (i, name) in ["2.01. Third", "1.02. Second", "1.01. First"]
            .iter()
            .enumerate()
        {
            let renamed = format!("- {i}.{ext}\n    + {name}.{ext}\n");
            assert!(out.contains(&renamed), "{renamed}: {out}");
        }
        assert!(
            out.contains(&format!("mb_albumid:\n    - {ID}\n    - {OTHER}\n")),
            "{out}"
        );
        library.assert_settled();
    }
}

#[test]
fn yes_never_picks_a_match() {
    let (library, server) = (rip(), Server::new());
    let err = server
        .run(&library, &["import", "--yes", "../rip"])
        .unwrap_err();
    assert!(err.contains("use --metadata ID"), "{err}");
    assert_eq!(server.requests(), [""; 0]);
    assert!(!library.exists(TARGET));
}

#[test]
fn a_match_is_chosen_from_a_search() {
    let library = Library::new(MUSIC);
    let server = Server::new();
    let tags = [("ALBUM", "A \"Q\""), ("ARTIST", "Band")];
    library.flac("../rip/01. a.flac", 1, &tags);
    library.flac("../rip/02. b.flac", 2, &tags);

    let args = ["import", "../rip"];
    let out = server.type_into(&library, &args, "1\ny\n");
    assert!(
        out.contains(
            "  1. Test Release | The Band | 1999 US | CD | 2 tracks | \
             lengths fit\n"
        ),
        "{out}"
    );
    assert!(
        out.contains("2xCD | 3 tracks | not the 2 files here"),
        "{out}"
    );
    let requests = server.requests();
    assert_eq!(
        requests[0],
        "/ws/2/release?query=release%3A%22A%20%5C%22Q%5C%22%22%20AND%20\
         artist%3A%22Band%22&limit=25&fmt=json"
    );
    // The close one was looked up, and choosing it didn't do that again.
    assert_eq!(requests.len(), 2, "{requests:?}");
    assert!(requests[1].contains(OTHER), "{requests:?}");
    assert!(library.exists("The Band/Test Release (1999)/02. Other.flac"));
    library.assert_settled();
}

#[test]
fn the_prompt_searches_and_takes_ids() {
    let (library, server) = (rip(), Server::new());
    let args = ["import", "../rip"];
    let group = "https://musicbrainz.org/release-group/bbbbbbbb-0000-0000-0000-000000000001";

    // An untagged rip has nothing to search for by itself.
    let answers = format!("Test / Band\n{group}\n7\n\n");
    let out = server.type_into(&library, &args, &answers);
    assert!(out.contains("found nothing"), "{out}");
    assert!(out.contains("nothing was imported"), "{out}");
    let requests = server.requests();
    let query = |q: &str| requests.iter().any(|r| r.contains(q));
    assert!(query("release%3A%22Test%22%20AND%20artist%3A%22Band%22"));
    assert!(query("rgid%3Abbbbbbbb-"), "{requests:?}");
    assert!(!library.exists(TARGET));

    let out = server.type_into(&library, &args, &format!("{ID}\nn\n"));
    assert!(out.contains("nothing was changed"), "{out}");
    assert!(!library.exists(TARGET));
    server.type_into(&library, &args, &format!("{ID}\ny\n"));
    assert_imported(&library);
}

#[test]
fn lengths_that_differ_are_warnings() {
    let (library, server) = (rip(), Server::new());
    let release = common::musicbrainz::release();
    let release = release.replacen("\"length\": 100", "\"length\": 65000", 1);
    server.set(ID, &release);
    let args = ["import", "--yes", "--metadata", ID, "../rip"];
    let out = server.run(&library, &args).unwrap();
    let warning = "warning: 1-01 is 0:00 long, but should be 1:05\n";
    assert!(out.contains(warning), "{out}");
}

#[test]
fn an_mp3_is_copied_as_it_is() {
    let library = Library::new(MUSIC);
    let server = Server::new();
    library.mp3("../rip/01 - x.mp3", 1, &[("TITLE", "x"), ("MOOD", "Sad")]);
    let args = ["import", "--yes", "--metadata", OTHER, "../rip"];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("- Sad\n"), "{out}");
    // TagLib wrote an ID3v1 tag without a year, which has to be readable.
    assert!(out.contains("1-01 ID3v1 title:\n    - x\n"), "{out}");
    assert!(!out.contains("ID3v1 year"), "{out}");
    library.assert_settled();
    let path = "The Band/Test Release (1999)";
    let tags = library.tags(&format!("{path}/01. First.mp3"));
    assert!(tags.contains(&"TITLE=First".into()), "{tags:?}");
    let lock = library.read(&format!("{path}/.jeeves/lock.toml"));
    assert!(lock.contains("hash = \"mpeg-md5:"), "{lock}");
}

#[test]
fn kept_tags_become_overrides() {
    let library = Library::new(MUSIC);
    let server = Server::new();
    let tags = |title| {
        vec![
            ("ALBUM", "Demo"),
            ("ALBUMARTIST", "Me"),
            ("ARTIST", "Me"),
            ("DATE", "last year"),
            ("GENRE", "Noise"),
            ("TITLE", title),
            ("MUSICBRAINZ_TRACKID", "x"),
        ]
    };
    library.flac("../rip/01. x.flac", 1, &tags("One"));
    library.flac("../rip/02. Two.flac", 2, &tags("")[..5]);
    let args = ["import", "--yes", "--keep-tags", "../rip"];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("- last year\n"), "it isn't a date: {out}");
    library.assert_settled();
    assert_eq!(server.requests(), [""; 0]);

    let overrides = library.read("Me/Demo/.jeeves/overrides.toml");
    assert_eq!(
        overrides,
        "[item]\nalbum = \"Demo\"\nalbumartist = \"Me\"\ngenre = \"Noise\"\n\
         artist = \"Me\"\ndisc = 1\n\n\
         [file.1-01]\ntitle = \"One\"\nnumber = 1\n\n\
         [file.1-02]\ntitle = \"Two\"\nnumber = 2\n"
    );
    let lock = library.read("Me/Demo/.jeeves/lock.toml");
    assert!(lock.contains("metadata = \"none\"\n"), "{lock}");
    // There is nothing to fetch, and it can be given a release later.
    let out = server.run(&library, &["update", "--yes"]).unwrap();
    assert_eq!(out, "no changes\n");
    let args = ["update", "--yes", "--metadata", OTHER, "Me/Demo"];
    server.run(&library, &args).unwrap();
    library.assert_settled();
    let tags = library.tags("Me/Demo (1999)/02. Two.flac");
    assert!(
        tags.contains(&"MUSICBRAINZ_TRACKID=rec-9".into()),
        "{tags:?}"
    );
}

/// A field that holds one value keeps the first of several, and the review
/// shows them all, even for one that it usually only counts.
#[test]
fn kept_tags_with_several_values() {
    let library = Library::new(MUSIC);
    let server = Server::new();
    let tags = [
        ("ALBUM", "Demo"),
        ("ALBUMARTIST", "Me"),
        ("ALBUMARTISTSORT", "Me, Sorted"),
        ("ALBUMARTISTSORT", "You, Sorted"),
        ("ARTIST", "Me"),
        ("ARTIST", "You"),
        ("COMPILATION", "1"),
        ("COMPILATION", "0"),
        ("GENRE", "Noise"),
        ("GENRE", "Drone"),
        ("TITLE", "One"),
        ("TITLE", "Uno"),
        ("TRACKNUMBER", "3/9"),
        ("TRACKNUMBER", "4"),
    ];
    library.flac("../rip/01. x.flac", 1, &tags);
    let args = ["import", "--yes", "--keep-tags", "../rip"];
    let out = server.run(&library, &args).unwrap();
    for shown in [
        "albumartist_sort:\n    - Me, Sorted\n    - You, Sorted\n    + Me, Sorted\n",
        "artist:\n    - Me\n    - You\n    + Me\n",
        "genre:\n    - Noise\n    - Drone\n    + Noise\n",
        "title:\n    - One\n    - Uno\n    + One\n",
    ] {
        assert!(out.contains(shown), "{shown}: {out}");
    }
    library.assert_settled();
    assert_eq!(
        library.read("Me/Demo/.jeeves/overrides.toml"),
        "[item]\nalbum = \"Demo\"\nalbumartist = \"Me\"\n\
         albumartist_sort = \"Me, Sorted\"\ngenre = \"Noise\"\n\
         compilation = true\nartist = \"Me\"\ndisc = 1\n\n\
         [file.1-03]\ntitle = \"One\"\nnumber = 3\n"
    );
}

#[test]
fn input_that_cannot_be_imported() {
    let server = Server::new();
    let fails = |library: &Library, path: &str, problem: &str| {
        let base = library.root.parent().unwrap();
        let before = snapshot(base);
        let args = ["import", "--yes", "--metadata", ID, path];
        let err = server.run(library, &args).unwrap_err();
        assert!(err.contains(problem), "{problem}: {err}");
        assert_eq!(snapshot(base), before, "{problem}");
        assert!(!library.exists(".jeeves/import"), "{problem}");
    };

    let library = rip();
    library.write("../rip/03. x.M4A", "ftyp");
    fails(
        &library,
        "../rip",
        "only FLAC, MP3, WAV, and AIFF can be imported: 03. x.M4A",
    );

    let library = rip();
    library.flac("../rip/Bonus/01. x.flac", 4, &[]);
    fails(
        &library,
        "../rip",
        "disc folders such as CD1: Bonus/01. x.flac",
    );

    let library = rip();
    library.flac("../rip/07. x.flac", 4, &[]);
    fails(&library, "../rip", "no match: 07. x.flac");

    let library = rip();
    library.write("../rip/1.01. first.FLAC/x", "a folder with that name");
    fails(&library, "../rip", "1-01 needs a name that is taken");

    let library = rip();
    let path = library.root.join("../rip/CD2/01. third.flac");
    let mut flac = fs::read(&path).unwrap();
    let end = flac.len() - 20;
    flac[end] ^= 0xff;
    fs::write(&path, flac).unwrap();
    fails(&library, "../rip", "the audio is damaged");

    let library = rip();
    library.write("../rip/.jeeves/lock.toml", "");
    fails(&library, "../rip", "already managed by jeeves");
    library.write("new/a.txt", "");
    fails(&library, "new", "already in the library");
    fails(&library, "..", "holds the library");
    library.write("../empty/notes.txt", "");
    fails(&library, "../empty", "nothing to import");

    let library = rip();
    let missing = "33333333-2222-3333-4444-555555555555";
    let args = ["import", "--yes", "--metadata", missing, "../rip"];
    let err = server.run(&library, &args).unwrap_err();
    assert!(err.contains("doesn't exist"), "{err}");
}

#[test]
fn the_prompt_can_keep_the_tags() {
    let (library, server) = (Library::new(MUSIC), Server::new());
    let tags = [("ALBUM", "Demo"), ("ALBUMARTIST", "Me")];
    library.flac("../rip/01. One.flac", 1, &tags);
    server.type_into(&library, &["import", "../rip"], "tags\ny\n");
    let lock = library.read("Me/Demo/.jeeves/lock.toml");
    assert!(lock.contains("metadata = \"none\"\n"), "{lock}");
    library.assert_settled();
}

#[test]
fn covers_are_embedded() {
    let (library, server) = (rip(), Server::new());
    let first = "../rip/CD1/01. first.flac";
    library.embed(first, &[("Front Cover", &common::jpeg(200, 200, 1))]);
    let cover = common::jpeg(300, 300, 2);
    library.write("../rip/cover.jpg", &cover);
    let args = ["import", "--yes", "--metadata", ID, "../rip"];
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("+ 300x300 JPEG"), "{out}");
    let path = format!("{TARGET}/1.01. First.flac");
    assert_eq!(library.covers(&path), common::front(&cover));
    let kept = fs::read(library.root.join(TARGET).join("cover.jpg"));
    assert_eq!(kept.unwrap(), cover);
    library.assert_settled();

    // Without a cover file, the one that is embedded becomes it.
    let library = rip();
    let embedded = common::png(500, 400, 1);
    library.embed(first, &[("Front Cover", &embedded)]);
    let out = server.run(&library, &args).unwrap();
    assert!(out.contains("  cover.png:\n    + 500x400 PNG"), "{out}");
    assert!(
        out.contains("from the cover in CD1/01. first.flac\n"),
        "{out}"
    );
    let kept = fs::read(library.root.join(TARGET).join("cover.png"));
    assert_eq!(kept.unwrap(), embedded);
    library.assert_settled();

    // One that can't be read stays as it is, and a readable one replaces it.
    let library = rip();
    library.embed(first, &[("Front Cover", b"not an image")]);
    let before = library.covers(first);
    let out = server.command(&library, &args).output().unwrap();
    assert!(out.status.success(), "{out:?}");
    let warnings = String::from_utf8(out.stderr).unwrap();
    let want = "the cover in CD1/01. first.flac isn't used, since it can't be";
    assert!(warnings.contains(want), "{warnings}");
    assert_eq!(library.covers(&path), before);
    library.assert_settled();

    let library = rip();
    library.embed(first, &[("Front Cover", b"not an image")]);
    library.write("../rip/Folder.jpg", &cover);
    server.run(&library, &args).unwrap();
    assert_eq!(library.covers(&path), common::front(&cover));
    let kept = fs::read(library.root.join(TARGET).join("cover.jpg"));
    assert_eq!(kept.unwrap(), cover);
    assert!(!library.exists(&format!("{TARGET}/Folder.jpg")));
    library.assert_settled();
}
