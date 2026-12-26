//! Random changes to a library, with errors and crashes in between. The synced
//! one must end up like a new one, without losing anything on the way.
//!
//! `SEEDS=100 cargo test --test random` runs it for longer.

mod common;

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::PathBuf;
use std::process::Command;

use common::musicbrainz::Server;
use common::synced::*;
use common::{Library, MUSIC, snapshot};

const DAP: [&str; 4] = ["-C", "../dap", "sync", "--yes"];
const FOLDERS: [&str; 8] = ["m", "b", "c/d", "c/e", "é", "f", "g/h/i", "k"];
const NAMES: [&str; 8] = ["P", "Q", "R", "S", "T", "U", "V", "Ö"];

/// The same numbers for the same seed, everywhere.
struct Random(u64);

impl Random {
    fn below(&mut self, n: usize) -> usize {
        // xorshift64
        for (left, by) in [(true, 13), (false, 7), (true, 17)] {
            let other = if left { self.0 << by } else { self.0 >> by };
            self.0 ^= other;
        }
        (self.0 >> 16) as usize % n
    }

    fn pick<T: Clone>(&mut self, all: &[T]) -> Option<T> {
        (!all.is_empty()).then(|| all[self.below(all.len())].clone())
    }
}

#[derive(Clone, Debug)]
struct Album {
    folder: String,
    name: String,
    tracks: Vec<i16>,
}

struct World {
    library: Library,
    random: Random,
    albums: Vec<Album>,
    /// Tracks by number, since making one takes long.
    tracks: BTreeMap<i16, (Vec<u8>, String)>,
    notes: BTreeSet<String>,
    log: Vec<String>,
}

impl World {
    fn new(seed: u64) -> Self {
        let library = Library::new(MUSIC);
        configure(&library, "ipod", "", "");
        // A device that is synced from that one.
        configure(&library, "dap", "", "");
        let from = library.root.display().to_string();
        let to = ipod_of(&library).display().to_string();
        replace(&library, "../dap/.jeeves/library.toml", &from, &to);
        let mut world = World {
            library,
            random: Random(seed.wrapping_mul(0x9e37_79b9_7f4a_7c15) | 1),
            albums: Vec::new(),
            tracks: BTreeMap::new(),
            notes: BTreeSet::new(),
            log: vec![format!("seed {seed}")],
        };
        // Without it, everything could be replaced at once, which is refused.
        world.put(&Album {
            folder: "always".into(),
            name: "Always".into(),
            tracks: vec![1000],
        });
        for _ in 0..4 {
            world.add();
        }
        world.library.jeeves(&SYNC).unwrap();
        world
    }

    fn put(&mut self, album: &Album) {
        let folder = &album.folder;
        let _ = fs::remove_dir_all(self.library.root.join(folder));
        let mut lock = format!(
            "version = 1\nmetadata = \"none\"\n[item]\nalbum = \"{}\"\n\
             albumartist = \"A\"\n",
            album.name
        );
        for (i, n) in album.tracks.iter().enumerate() {
            let path = format!("{folder}/{n}.flac");
            let (data, md5) = self.tracks.entry(*n).or_insert_with(|| {
                let md5 = self.library.flac(&path, *n, &[]);
                let data = fs::read(self.library.root.join(&path)).unwrap();
                (data, md5)
            });
            self.library.write(&path, data);
            lock += &format!(
                "[file.\"1-0{0}\"]\nname = \"{n}.flac\"\n\
                 hash = \"flac-md5:{md5}\"\ntitle = \"T{n}\"\ndisc = 1\n\
                 number = {0}\n",
                i + 1
            );
        }
        self.library
            .write(&format!("{folder}/.jeeves/lock.toml"), lock);
    }

    fn free(&mut self, all: &[&str], of: fn(&Album) -> &String) -> String {
        let used: Vec<_> = self.albums.iter().map(of).collect();
        let free = all.iter().filter(|x| !used.iter().any(|y| y == *x));
        let free: Vec<_> = free.map(|x| (*x).to_owned()).collect();
        self.random.pick(&free).unwrap()
    }

    fn add(&mut self) {
        if self.albums.len() == 7 {
            return;
        }
        let folder = self.free(&FOLDERS, |album| &album.folder);
        let name = self.free(&NAMES, |album| &album.name);
        // Few enough that albums share some.
        let mut tracks = BTreeSet::new();
        for _ in 0..1 + self.random.below(3) {
            tracks.insert(100 + self.random.below(25) as i16);
        }
        let tracks = tracks.into_iter().collect();
        let album = Album {
            folder,
            name,
            tracks,
        };
        self.put(&album);
        self.albums.push(album);
    }

    fn remove(&mut self, i: usize) -> String {
        let folder = self.albums.remove(i).folder;
        rm(&self.library, &folder);
        self.prune();
        folder
    }

    /// An empty folder looks like a disk that isn't mounted.
    fn prune(&self) {
        for dir in ["c", "g/h", "g"] {
            let _ = fs::remove_dir(self.library.root.join(dir));
        }
    }

    fn change(&mut self) {
        let count = self.albums.len();
        let kind = self.random.below(9);
        if count < 3 || kind == 0 {
            return self.add();
        }
        let (i, j) = (self.random.below(count), self.random.below(count - 1));
        let j = if j >= i { j + 1 } else { j };
        let old = self.albums[i].clone();
        match kind {
            1 => {
                self.remove(i);
            }
            // Into the folder of one that is gone.
            2 => {
                let from = self.albums[j].folder.clone();
                self.albums[j].folder = old.folder.clone();
                self.remove(i);
                mv(&self.library, &from, &old.folder);
                self.prune();
            }
            3 => {
                let to = self.free(&FOLDERS, |album| &album.folder);
                mv(&self.library, &old.folder, &to);
                self.albums[i].folder = to;
                self.prune();
            }
            4 | 5 => {
                let other = self.albums[j].folder.clone();
                mv(&self.library, &old.folder, "t");
                mv(&self.library, &other, &old.folder);
                mv(&self.library, "t", &other);
                self.albums[j].folder = old.folder.clone();
                self.albums[i].folder = other;
            }
            6 => {
                self.albums[i].name = self.free(&NAMES, |album| &album.name);
                self.put(&self.albums[i].clone());
            }
            7 => {
                self.albums[i].name = self.albums[j].name.clone();
                self.albums[j].name = old.name.clone();
                self.put(&self.albums[i].clone());
                self.put(&self.albums[j].clone());
            }
            _ => {
                let n = 100 + self.random.below(25) as i16;
                if !old.tracks.contains(&n) {
                    let last = self.albums[i].tracks.len() - 1;
                    self.albums[i].tracks[last] = n;
                    self.put(&self.albums[i].clone());
                }
            }
        }
        self.log.push(format!("{kind}: {old:?}, {:?}", self.albums));
    }

    /// The folders of the items here, with the tracks that each one has.
    fn items(&self) -> Vec<(String, BTreeSet<String>)> {
        let texts = manifests(&self.library, "ipod").into_iter();
        let items = texts.map(|text| {
            let value = |line: &str| line.split('"').nth(1).unwrap().to_owned();
            let all = |start: &str| {
                let lines = text.lines().filter(|line| line.starts_with(start));
                lines.map(value).collect::<BTreeSet<_>>()
            };
            let path = all("path = ").pop_first().unwrap();
            (path, all("source = \"flac-md5:"))
        });
        items.collect()
    }

    fn note(&mut self) {
        let Some((path, _)) = self.random.pick(&self.items()) else {
            return;
        };
        let text = format!("note {}", self.notes.len());
        let name = format!("../ipod/{path}/{text}.txt");
        self.library.write(&name, &text);
        self.notes.insert(text);
    }

    /// All notes are still there, and where.
    fn check_notes(&self) -> Vec<PathBuf> {
        let mut found = BTreeMap::new();
        for (path, data) in snapshot(&ipod_of(&self.library)) {
            if path.extension().is_some_and(|ext| ext == "txt") {
                found.insert(String::from_utf8(data).unwrap(), path);
            }
        }
        let texts: BTreeSet<_> = found.keys().cloned().collect();
        assert_eq!(texts, self.notes, "{:#?}", self.log);
        found.into_values().collect()
    }

    /// Syncs, and says yes to everything.
    fn sync(&mut self) -> (bool, String) {
        let out = self.library.command(&SYNC).output().unwrap();
        let mut err = String::from_utf8(out.stderr).unwrap();
        let mut ok = out.status.success();
        if err.contains("isn't enough") {
            let args = ["-C", "../ipod", "sync"];
            err = Server::new().type_into(&self.library, &args, "y\n");
            ok = !err.contains("error: ");
        }
        self.log.push(format!("sync {ok}: {err}"));
        assert!(!err.contains("panicked"), "{:#?}", self.log);
        self.check_notes();
        (ok, err)
    }

    /// Syncs the device, which may be killed. While the library that it is from
    /// is only half done, nothing can happen to it.
    fn device(&mut self) {
        if self.random.below(2) == 0 {
            let at = 1 + self.random.below(40);
            let mut command = self.library.command(&DAP);
            command.env("JEEVES_CRASH_AT", at.to_string());
            let out = command.output().unwrap();
            self.log
                .push(format!("kill of the device at {at}: {out:?}"));
        }
        let before = media(&self.library, "dap");
        let half_done = self.library.exists("../ipod/.jeeves/syncing");
        let out = self.library.command(&DAP).output().unwrap();
        let mut err = String::from_utf8(out.stderr).unwrap();
        if err.contains("isn't enough") {
            err = Server::new().type_into(&self.library, &DAP[..3], "y\n");
        }
        self.log.push(format!(
            "device: {err}{}",
            String::from_utf8_lossy(&out.stdout)
        ));
        assert!(!err.contains("panicked"), "{:#?}", self.log);
        let refused = err.contains("its own last sync was interrupted");
        assert!(refused || !half_done, "{:#?}", self.log);
        if refused {
            // Only what was begun before can be finished.
            if out.stdout.is_empty() {
                let now = media(&self.library, "dap");
                assert!(now == before, "{:#?}", self.log);
            }
            return;
        }
        // Notes in the folder of a removed item keep it on the device.
        if err.contains("warning: kept") {
            return;
        }
        assert!(!err.contains("error: "), "{:#?}", self.log);
        self.assert_new("dap");
    }

    /// Checks that a synced library is the same as a new one.
    fn assert_new(&self, dir: &str) {
        let _ = fs::remove_dir_all(self.library.root.join("../new"));
        let settings = format!("../{dir}/.jeeves/library.toml");
        let settings = self.library.read(&settings);
        self.library.write("../new/.jeeves/library.toml", settings);
        let new = ["-C", "../new", "sync", "--yes"];
        self.library.jeeves(&new).unwrap();
        let state = |dir| {
            let mut texts = manifests(&self.library, dir);
            texts.sort();
            let files = media(&self.library, dir).into_keys();
            let files = files.filter(|path| !path.ends_with(".txt"));
            (texts, files.collect::<Vec<_>>())
        };
        assert_eq!(state(dir), state("new"), "{:#?}", self.log);
    }

    /// Syncs while some items have errors, or get them during the review. No
    /// copy of an album or a track that is still there can go.
    fn with_errors(&mut self) {
        let before = self.items();
        let (mut broken, mut script) = (Vec::new(), String::new());
        self.library.write("../other", &self.tracks[&1000].0);
        for _ in 0..1 + self.random.below(2) {
            let album = self.random.pick(&self.albums).unwrap();
            let folder = &album.folder;
            let lock = format!("{folder}/.jeeves/lock.toml");
            let (path, how) = match self.random.below(3) {
                0 => (lock, "cp ../other"),
                1 => (lock, "rm -f"),
                _ => {
                    let path = format!("{folder}/{}.flac", album.tracks[0]);
                    (path, "cp ../other")
                }
            };
            let real = fs::read(self.library.root.join(&path)).unwrap();
            script += &format!("{how} '{path}'; ");
            broken.push((path, real));
        }
        self.log.push(format!("broken: {script}"));
        if self.random.below(3) == 0 {
            let args = ["-C", "../ipod", "sync"];
            let server = Server::new();
            let err = server.type_after(&self.library, &args, "y\n", &script);
            self.log.push(format!("broken during the review: {err}"));
            assert!(!err.contains("panicked"), "{:#?}", self.log);
            self.check_notes();
        } else {
            let mut command = Command::new("sh");
            command
                .args(["-c", &script])
                .current_dir(&self.library.root);
            assert!(command.status().unwrap().success());
            let (ok, _) = self.sync();
            assert!(!ok, "{:#?}", self.log);
        }
        let after = self.items();
        let holds = |items: &[(_, BTreeSet<_>)], track: &String| {
            items.iter().any(|(_, tracks)| tracks.contains(track))
        };
        for album in &self.albums {
            let md5 = |n| format!("flac-md5:{}", self.tracks[n].1);
            let own: BTreeSet<_> = album.tracks.iter().map(md5).collect();
            let has = |items: &[(_, BTreeSet<_>)]| {
                items.iter().any(|(_, tracks)| *tracks == own)
            };
            assert!(
                !has(&before) || has(&after),
                "lost {album:?}: {:#?}",
                self.log
            );
            for track in &own {
                assert!(
                    !holds(&before, track) || holds(&after, track),
                    "lost {track} of {album:?}: {:#?}",
                    self.log
                );
            }
        }
        // The first one is the real one if both are the same.
        for (path, real) in broken.into_iter().rev() {
            self.library.write(&path, real);
        }
    }

    fn step(&mut self) {
        for _ in 0..1 + self.random.below(4) {
            self.change();
        }
        if self.random.below(3) == 0 {
            self.note();
        }
        if self.random.below(2) == 0 {
            self.with_errors();
        }
        for _ in 0..self.random.below(3) {
            let at = 1 + self.random.below(40) as u32;
            // It can be done by then, or fail because of a note.
            let mut command = self.library.command(&SYNC);
            command.env("JEEVES_CRASH_AT", at.to_string());
            let out = command.output().unwrap();
            self.log.push(format!("kill at {at}: {out:?}"));
            assert!(
                matches!(out.status.code(), None | Some(0 | 1)),
                "{:#?}",
                self.log
            );
            self.check_notes();
            if self.random.below(3) == 0 {
                self.change();
            }
            if self.random.below(3) == 0 {
                self.device();
            }
        }
        // Notes can be in the way, until the user moves them.
        for _ in 0..4 {
            let (ok, err) = self.sync();
            if ok {
                break;
            }
            let own = ["in the way", "by the files from others", "still taken"];
            let is_known = own.iter().any(|text| err.contains(text));
            assert!(is_known, "{:#?}", self.log);
            for path in self.check_notes() {
                fs::remove_file(&path).unwrap();
                let _ = fs::remove_dir(path.parent().unwrap());
            }
            self.notes.clear();
        }
        let (ok, _) = self.sync();
        assert!(ok, "{:#?}", self.log);

        self.assert_new("ipod");
        assert_synced(&self.library);
        self.device();
    }
}

#[test]
fn random_changes() {
    let seeds = std::env::var("SEEDS").ok();
    let seeds = seeds.map_or(5, |seeds| seeds.parse().unwrap());
    let next = std::sync::atomic::AtomicU64::new(0);
    std::thread::scope(|scope| {
        for _ in 0..4 {
            scope.spawn(|| {
                loop {
                    let seed =
                        next.fetch_add(1, std::sync::atomic::Ordering::Relaxed);
                    if seed >= seeds {
                        break;
                    }
                    let mut world = World::new(seed);
                    for _ in 0..5 {
                        world.step();
                    }
                }
            });
        }
    });
}
