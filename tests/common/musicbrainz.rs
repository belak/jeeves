//! A fake MusicBrainz server.

use std::collections::BTreeMap;
use std::io::{BufRead, BufReader, Write};
use std::net::{TcpListener, TcpStream};
use std::process::Command;
use std::sync::{Arc, Mutex};

use super::Library;

/// Two discs, with two tracks and one.
pub const ID: &str = "11111111-2222-3333-4444-555555555555";
/// The same album without the second disc.
pub const OTHER: &str = "22222222-2222-3333-4444-555555555555";

pub struct Server {
    url: String,
    state: Arc<Mutex<State>>,
}

#[derive(Default)]
struct State {
    releases: BTreeMap<String, String>,
    requests: Vec<String>,
}

impl Server {
    /// A server with both releases.
    pub fn new() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://{}/ws/2", listener.local_addr().unwrap());
        let state = Arc::new(Mutex::new(State::default()));
        let server = Server {
            url,
            state: state.clone(),
        };
        server.set(ID, &release());
        server.set(OTHER, &other_release());
        std::thread::spawn(move || {
            for stream in listener.incoming() {
                answer(stream.unwrap(), &state);
            }
        });
        server
    }

    pub fn set(&self, id: &str, release: &str) {
        let mut state = self.state.lock().unwrap();
        state.releases.insert(id.into(), release.into());
    }

    pub fn delete(&self, id: &str) {
        self.state.lock().unwrap().releases.remove(id);
    }

    /// The paths and queries asked for so far.
    pub fn requests(&self) -> Vec<String> {
        std::mem::take(&mut self.state.lock().unwrap().requests)
    }

    /// A command that uses this server.
    pub fn command(&self, library: &Library, args: &[&str]) -> Command {
        let mut command = library.command(args);
        command.env("JEEVES_MUSICBRAINZ_URL", &self.url);
        command
    }

    /// Runs a command. Returns what it printed, or its errors if it failed.
    pub fn run(
        &self,
        library: &Library,
        args: &[&str],
    ) -> Result<String, String> {
        let out = self.command(library, args).output().unwrap();
        let stdout = String::from_utf8(out.stdout).unwrap();
        let stderr = String::from_utf8(out.stderr).unwrap();
        match out.status.code() {
            Some(0) => Ok(stdout + &stderr),
            Some(1) => Err(stderr),
            _ => panic!("{args:?}: {}\n{stderr}", out.status),
        }
    }

    /// Runs a command in a terminal, and types `answers`.
    pub fn type_into(
        &self,
        library: &Library,
        args: &[&str],
        answers: &str,
    ) -> String {
        let script = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/pty.py");
        let out = Command::new("python3")
            .args(["-I", script, answers, env!("CARGO_BIN_EXE_jeeves")])
            .args(args)
            .current_dir(&library.root)
            .env("XDG_CACHE_HOME", &library.cache)
            .env("JEEVES_MUSICBRAINZ_URL", &self.url)
            .output()
            .unwrap();
        let out = String::from_utf8(out.stdout).unwrap();
        out.replace("\r\n", "\n")
    }
}

fn answer(mut stream: TcpStream, state: &Mutex<State>) {
    let mut lines = BufReader::new(stream.try_clone().unwrap()).lines();
    let first = lines.next().unwrap().unwrap();
    let head: Vec<_> = lines
        .map(|l| l.unwrap())
        .take_while(|l| !l.is_empty())
        .collect();
    let agent = concat!(
        "user-agent: jeeves/",
        env!("CARGO_PKG_VERSION"),
        " ( https://github.com/belak/jeeves )"
    );
    assert!(
        head.iter().any(|l| l.eq_ignore_ascii_case(agent)),
        "{head:?}"
    );

    let target = first.split(' ').nth(1).unwrap();
    assert!(target.ends_with("fmt=json"), "{target}");
    let mut state = state.lock().unwrap();
    state.requests.push(target.to_owned());
    let (path, _) = target.split_once('?').unwrap();
    let body = match path.strip_prefix("/ws/2/release").unwrap() {
        // A real search has no tracks, but a count for each disc.
        "" => {
            let found = state.releases.values().cloned();
            let found: Vec<_> =
                found.map(|r| r.replace("\"tracks\"", "\"x\"")).collect();
            Some(format!("{{\"releases\": [{}]}}", found.join(",")))
        }
        id => state.releases.get(&id[1..]).cloned(),
    };
    let (status, body) = match body {
        Some(body) => ("200 OK", body),
        None => ("404 Not Found", "{}".into()),
    };
    let length = body.len();
    write!(
        stream,
        "HTTP/1.1 {status}\r\nContent-Length: {length}\r\n\
         Connection: close\r\n\r\n{body}"
    )
    .unwrap();
}

/// Adapted from the made-up release turnip tests with.
pub fn release() -> String {
    include_str!("release.json").to_owned()
}

fn other_release() -> String {
    let start = r#"{"id": "22222222-2222-3333-4444-555555555555",
        "title": "Test Release", "date": "1999", "country": "US",
        "artist-credit": [{"name": "The Band", "joinphrase": "",
            "artist": {"id": "aaaaaaaa-0000-0000-0000-000000000001",
                       "name": "The Band", "sort-name": "Band, The"}}],
        "media": [{"position": 1, "format": "CD", "track-count": 2,
                   "tracks": ["#;
    let tracks = [("ot-1", "First", "rec-1"), ("ot-2", "Other", "rec-9")];
    let tracks: Vec<_> = tracks
        .iter()
        .enumerate()
        .map(|(i, (id, title, recording))| {
            format!(
                r#"{{"id": "{id}", "position": {}, "title": "{title}",
                    "length": 100, "recording": {{"id": "{recording}"}}}}"#,
                i + 1
            )
        })
        .collect();
    format!("{start}{}]}}]}}", tracks.join(","))
}
