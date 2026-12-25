//! A fake server for MusicBrainz and the Cover Art Archive.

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
    base: String,
    state: Arc<Mutex<State>>,
}

#[derive(Default)]
struct State {
    releases: BTreeMap<String, String>,
    requests: Vec<String>,
    /// What the Cover Art Archive has, by path: everything of a response
    /// after "HTTP/1.1 ".
    covers: BTreeMap<String, Vec<u8>>,
    cover_requests: Vec<String>,
}

impl Server {
    /// A server with both releases.
    pub fn new() -> Self {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let base = format!("http://{}", listener.local_addr().unwrap());
        let state = Arc::new(Mutex::new(State::default()));
        let server = Server {
            base,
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

    /// Gives a release a front cover, listed after a back cover. As in the
    /// real archive, a redirect leads to the image.
    pub fn set_cover(&self, id: &str, image: &[u8]) {
        let base = &self.base;
        let listing = format!(
            r#"{{"images": [
                {{"id": 1, "front": false, "approved": true,
                  "image": "{base}/caa/release/{id}/1.jpg"}},
                {{"id": "2", "front": true, "approved": true,
                  "image": "{base}/caa/release/{id}/2.jpg"}}]}}"#
        );
        self.set_listing(id, "200 OK", &listing);
        let to = format!("302 Found\r\nLocation: {base}/caa/stored/{id}");
        self.respond(&format!("release/{id}/2.jpg"), &to, b"");
        self.respond(&format!("stored/{id}"), "200 OK", image);
    }

    pub fn set_listing(&self, id: &str, status: &str, body: &str) {
        self.respond(&format!("release/{id}"), status, body.as_bytes());
    }

    /// Sets the Cover Art Archive's response for a path. `head` is the status
    /// and any headers.
    pub fn respond(&self, path: &str, head: &str, body: &[u8]) {
        let length = body.len();
        let head = format!("{head}\r\nContent-Length: {length}\r\n");
        let mut response = head.into_bytes();
        response.extend(b"Connection: close\r\n\r\n");
        response.extend(body);
        let mut state = self.state.lock().unwrap();
        state.covers.insert(format!("/caa/{path}"), response);
    }

    /// The paths asked of the Cover Art Archive since the last time.
    pub fn cover_requests(&self) -> Vec<String> {
        std::mem::take(&mut self.state.lock().unwrap().cover_requests)
    }

    fn urls(&self) -> [(&'static str, String); 2] {
        [
            ("JEEVES_MUSICBRAINZ_URL", format!("{}/ws/2", self.base)),
            ("JEEVES_COVERART_URL", format!("{}/caa", self.base)),
        ]
    }

    /// A command that uses this server.
    pub fn command(&self, library: &Library, args: &[&str]) -> Command {
        let mut command = library.command(args);
        command.envs(self.urls());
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
        self.type_after(library, args, answers, "")
    }

    /// Like `type_into`, but in a terminal that these variables describe.
    pub fn type_in(
        &self,
        library: &Library,
        terminal: &[(&str, &str)],
        args: &[&str],
        answers: &str,
    ) -> String {
        self.terminal(library, args, answers, terminal)
    }

    /// Like `type_into`, but runs a shell command while a review is shown.
    pub fn type_after(
        &self,
        library: &Library,
        args: &[&str],
        answers: &str,
        meanwhile: &str,
    ) -> String {
        let env = [("TERM", "xterm-256color"), ("MEANWHILE", meanwhile)];
        self.terminal(library, args, answers, &env)
    }

    /// Runs a command in a terminal that these variables describe, and types
    /// `answers`. The progress that was shown is left out, since it depends on
    /// what is cached.
    fn terminal(
        &self,
        library: &Library,
        args: &[&str],
        answers: &str,
        env: &[(&str, &str)],
    ) -> String {
        let out = self.raw_terminal(library, args, answers, env);
        let line = r"\r\x1b\[\?7l[^\x1b]*\x1b\[K\x1b\[\?7h|\r\x1b\[K";
        let line = regex::Regex::new(line).unwrap();
        line.replace_all(&out, "").into_owned()
    }

    /// Like `terminal`, but returns everything.
    pub fn raw_terminal(
        &self,
        library: &Library,
        args: &[&str],
        answers: &str,
        env: &[(&str, &str)],
    ) -> String {
        let script = concat!(env!("CARGO_MANIFEST_DIR"), "/tests/pty.py");
        let mut command = Command::new("python3");
        // The tests can run in any terminal.
        for name in ["TERM", "TMUX", "STY", "ZELLIJ", "MEANWHILE"] {
            command.env_remove(name);
        }
        let out = command
            .args(["-I", script, answers, env!("CARGO_BIN_EXE_jeeves")])
            .args(args)
            .current_dir(&library.root)
            .env("XDG_CACHE_HOME", &library.cache)
            .envs(self.urls())
            .envs(env.iter().copied())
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
    let mut state = state.lock().unwrap();
    if target.starts_with("/caa/") {
        state.cover_requests.push(target.to_owned());
        let missing = b"404 Not Found\r\nContent-Length: 0\r\n\r\n";
        let response = state.covers.get(target);
        let response = response.map_or(&missing[..], Vec::as_slice);
        // Jeeves hangs up on one that is too large.
        let _ = stream.write_all(b"HTTP/1.1 ");
        let _ = stream.write_all(response);
        return;
    }
    assert!(target.ends_with("fmt=json"), "{target}");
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
