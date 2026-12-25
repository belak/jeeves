//! The parts of the MusicBrainz web service that music needs.

use std::collections::{BTreeSet, HashMap};
use std::sync::{LazyLock, Mutex, PoisonError};
use std::thread::sleep;
use std::time::{Duration, Instant};

use regex::Regex;
use serde::de::DeserializeOwned;
use serde::{Deserialize, Deserializer};
use ureq::Agent;

use crate::core::{Error, Fields, FileKey, Part, Result, Value, is_date};

const URL: &str = "https://musicbrainz.org/ws/2";
pub const USER_AGENT: &str = concat!(
    "jeeves/",
    env!("CARGO_PKG_VERSION"),
    " ( https://github.com/belak/jeeves )"
);

/// MusicBrainz allows one request per second.
const INTERVAL: Duration = Duration::from_secs(1);
/// How often a request that MusicBrainz was too busy for is sent again.
const RETRIES: u32 = 3;
const MAX_RESPONSE: u64 = 32 << 20;

const RELEASE_INC: &str = "artist-credits+labels+recordings+release-groups\
    +media+recording-level-rels+work-rels+work-level-rels+artist-rels";
const SEARCH_LIMIT: &str = "25";

const VARIOUS_ARTISTS: &str = "89ad4ac3-39f7-470e-963a-56509c546377";

/// Special purpose artists, whose own names are placeholders such as
/// "[theatre]". A credit has the name the release printed.
const SPECIAL_PURPOSE: [&str; 11] = [
    "66ea0139-149f-4a0c-8fbf-5ea9ec4a6e49", // [Disney]
    "f731ccc4-e22a-43af-a747-64213329e088", // [anonymous]
    "90068d37-bae7-4292-be4a-704c145bd616", // [church chimes]
    "33cf029c-63b0-41a0-9855-be2a3665fb3b", // [data]
    "314e1c25-dde7-4e4d-b2f4-0a7b9f7c56dc", // [dialogue]
    "80a8851f-444c-4539-892b-ad2a49292aa9", // [language instruction]
    "eec63d3c-3b81-4ad4-b1e4-7c147d4d2b61", // [no artist]
    "a0ef7e1d-44ff-4039-9435-7d5fefdeecc9", // [theatre]
    "9be7f096-97ec-4615-8957-8d40b5dcbc41", // [traditional]
    "459a4aa6-b6b7-4c89-a42b-03acddbe1f80", // [unknown animal]
    "125ec42a-7229-4250-afc5-e057484327fe", // [unknown]
];

/// An ID that a user gave.
#[derive(Debug, PartialEq, Eq)]
pub enum Id {
    Release(String),
    Group(String),
}

/// Reads an ID, or the URL of a release or release group.
pub fn parse_id(text: &str) -> Option<Id> {
    static PATTERN: LazyLock<Regex> = LazyLock::new(|| {
        Regex::new(
            r"(?ix)^
            (?: musicbrainz:
              | (?:https?://)? (?:[a-z0-9-]+\.)* musicbrainz\.org/
                (release|release-group)/ )?
            ([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})
            (?: [/?\#] .* )?$",
        )
        .expect("the pattern is valid")
    });
    let found = PATTERN.captures(text.trim())?;
    let id = found[2].to_lowercase();
    let group = found.get(1).is_some_and(|kind| {
        kind.as_str().eq_ignore_ascii_case("release-group")
    });
    Some(if group {
        Id::Group(id)
    } else {
        Id::Release(id)
    })
}

pub fn release(id: &str) -> Result<Release> {
    let params = [("inc", RELEASE_INC)];
    client()
        .get(&format!("release/{id}"), &params)?
        .ok_or_else(|| Error::NoEntry(format!("musicbrainz:{id}")))
}

/// Finds releases by title and artist, either of which can be empty.
pub fn search(title: &str, artist: &str) -> Result<Vec<Release>> {
    let terms: Vec<_> = [("release", title), ("artist", artist)]
        .iter()
        .filter(|(_, text)| !text.is_empty())
        .map(|(field, text)| format!("{field}:{}", phrase(text)))
        .collect();
    if terms.is_empty() {
        return Ok(Vec::new());
    }
    query(&terms.join(" AND "))
}

/// Finds the releases in a release group.
pub fn search_group(id: &str) -> Result<Vec<Release>> {
    query(&format!("rgid:{id}"))
}

fn query(query: &str) -> Result<Vec<Release>> {
    #[derive(Deserialize)]
    struct Found {
        #[serde(default)]
        releases: Vec<Release>,
    }
    let params = [("query", query), ("limit", SEARCH_LIMIT)];
    let found: Option<Found> = client().get("release", &params)?;
    Ok(found.map(|found| found.releases).unwrap_or_default())
}

/// Quotes text for a Lucene query.
fn phrase(text: &str) -> String {
    let text = text.replace('\\', r"\\").replace('"', "\\\"");
    format!("\"{text}\"")
}

/// Everything goes through one client, which is what limits the requests.
fn client() -> std::sync::MutexGuard<'static, Client> {
    static CLIENT: LazyLock<Mutex<Client>> =
        LazyLock::new(|| match test_server() {
            Some(url) => Mutex::new(Client::new(url, Duration::ZERO)),
            None => Mutex::new(Client::new(URL.into(), INTERVAL)),
        });
    CLIENT.lock().unwrap_or_else(PoisonError::into_inner)
}

/// The server that tests use instead of the real one.
fn test_server() -> Option<String> {
    if cfg!(debug_assertions) {
        std::env::var("JEEVES_MUSICBRAINZ_URL").ok()
    } else {
        None
    }
}

struct Client {
    agent: Agent,
    url: String,
    interval: Duration,
    last: Option<Instant>,
    /// Responses, since a release that was looked at to rank it is needed
    /// again when it is chosen.
    seen: HashMap<String, String>,
}

impl Client {
    fn new(url: String, interval: Duration) -> Self {
        let config = Agent::config_builder()
            .timeout_global(Some(Duration::from_secs(30)))
            .http_status_as_error(false)
            .user_agent(USER_AGENT)
            .accept("application/json")
            .build();
        Client {
            agent: config.into(),
            url,
            interval,
            last: None,
            seen: HashMap::new(),
        }
    }

    /// Returns `None` if there is no such thing.
    fn get<T: DeserializeOwned>(
        &mut self,
        path: &str,
        params: &[(&str, &str)],
    ) -> Result<Option<T>> {
        let failed = |e: &dyn std::fmt::Display| {
            Error::Other(format!("can't read from MusicBrainz: {e}"))
        };
        let key = format!("{path} {params:?}");
        if !self.seen.contains_key(&key) {
            match self.fetch(path, params).map_err(|e| failed(&e))? {
                Some(text) => self.seen.insert(key.clone(), text),
                None => return Ok(None),
            };
        }
        serde_json::from_str(&self.seen[&key])
            .map(Some)
            .map_err(|e| failed(&e))
    }

    fn fetch(
        &mut self,
        path: &str,
        params: &[(&str, &str)],
    ) -> Result<Option<String>, ureq::Error> {
        let mut tries = 0;
        loop {
            self.wait();
            let mut response = self
                .agent
                .get(format!("{}/{path}", self.url))
                .query_pairs(params.iter().copied())
                .query("fmt", "json")
                .call()?;
            match response.status().as_u16() {
                200 => {
                    let body = response.body_mut().with_config();
                    return body.limit(MAX_RESPONSE).read_to_string().map(Some);
                }
                404 => return Ok(None),
                503 if tries < RETRIES => {
                    tries += 1;
                    sleep(self.interval * tries);
                }
                status => return Err(ureq::Error::StatusCode(status)),
            }
        }
    }

    /// Waits until the next request may be sent.
    fn wait(&mut self) {
        if let Some(last) = self.last {
            sleep(self.interval.saturating_sub(last.elapsed()));
        }
        self.last = Some(Instant::now());
    }
}

/// Reads null as the default, which MusicBrainz uses for what it doesn't
/// know.
pub fn nullable<'de, D, T>(deserializer: D) -> Result<T, D::Error>
where
    D: Deserializer<'de>,
    T: Default + Deserialize<'de>,
{
    Ok(Option::deserialize(deserializer)?.unwrap_or_default())
}

/// A release. Those from a search have no tracks.
#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub struct Release {
    pub id: String,
    #[serde(default, deserialize_with = "nullable")]
    title: String,
    #[serde(default, deserialize_with = "nullable")]
    date: String,
    #[serde(default, deserialize_with = "nullable")]
    country: String,
    #[serde(default, deserialize_with = "nullable")]
    artist_credit: Vec<Credit>,
    #[serde(default, deserialize_with = "nullable")]
    release_group: Group,
    #[serde(default, deserialize_with = "nullable")]
    label_info: Vec<LabelInfo>,
    #[serde(default, deserialize_with = "nullable")]
    pub media: Vec<Medium>,
    #[serde(default, deserialize_with = "nullable")]
    track_count: usize,
    #[serde(default, deserialize_with = "nullable")]
    pub score: i64,
}

#[derive(Debug, Default, Deserialize)]
struct Credit {
    /// The name as printed on the release.
    #[serde(default, deserialize_with = "nullable")]
    name: String,
    #[serde(default, deserialize_with = "nullable")]
    joinphrase: String,
    #[serde(default, deserialize_with = "nullable")]
    artist: Artist,
}

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
struct Artist {
    #[serde(default, deserialize_with = "nullable")]
    id: String,
    #[serde(default, deserialize_with = "nullable")]
    name: String,
    #[serde(default, deserialize_with = "nullable")]
    sort_name: String,
}

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
struct Group {
    #[serde(default, deserialize_with = "nullable")]
    id: String,
    #[serde(default, deserialize_with = "nullable")]
    first_release_date: String,
}

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
struct LabelInfo {
    #[serde(default, deserialize_with = "nullable")]
    catalog_number: String,
    #[serde(default, deserialize_with = "nullable")]
    label: Label,
}

#[derive(Debug, Default, Deserialize)]
struct Label {
    #[serde(default, deserialize_with = "nullable")]
    name: String,
}

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub struct Medium {
    #[serde(default, deserialize_with = "nullable")]
    position: i64,
    #[serde(default, deserialize_with = "nullable")]
    format: String,
    /// Doesn't count the pregap track.
    #[serde(default, deserialize_with = "nullable")]
    track_count: usize,
    #[serde(default, deserialize_with = "nullable")]
    tracks: Vec<Track>,
    /// The hidden track before the first one, at position 0.
    pregap: Option<Track>,
}

#[derive(Debug, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
struct Track {
    #[serde(default, deserialize_with = "nullable")]
    id: String,
    #[serde(default, deserialize_with = "nullable")]
    position: i64,
    #[serde(default, deserialize_with = "nullable")]
    title: String,
    #[serde(default, deserialize_with = "nullable")]
    length: u64,
    #[serde(default, deserialize_with = "nullable")]
    artist_credit: Vec<Credit>,
    #[serde(default, deserialize_with = "nullable")]
    recording: Recording,
}

#[derive(Debug, Default, Deserialize)]
struct Recording {
    #[serde(default, deserialize_with = "nullable")]
    id: String,
    #[serde(default, deserialize_with = "nullable")]
    length: u64,
    #[serde(default, deserialize_with = "nullable")]
    relations: Vec<Relation>,
}

#[derive(Debug, Default, Deserialize)]
struct Relation {
    #[serde(default, rename = "type", deserialize_with = "nullable")]
    ty: String,
    work: Option<Work>,
    artist: Option<Artist>,
}

#[derive(Debug, Default, Deserialize)]
struct Work {
    #[serde(default, deserialize_with = "nullable")]
    relations: Vec<Relation>,
}

impl Release {
    /// The values that describe the whole album.
    pub fn fields(&self) -> Fields {
        let artist = flatten(&self.artist_credit);
        let compilation = artist.name == super::album::VARIOUS_ARTISTS
            || self
                .artist_credit
                .first()
                .is_some_and(|credit| credit.artist.id == VARIOUS_ARTISTS);
        let discs = self.media.len() as i64;
        fields([
            ("album", text(&self.title)),
            ("albumartist", text(&artist.name)),
            ("albumartist_sort", text(&artist.sort)),
            ("mb_albumartistid", list(artist.ids)),
            ("date", date(&self.date)),
            (
                "original_date",
                date(&self.release_group.first_release_date),
            ),
            ("compilation", compilation.then_some(Value::Bool(true))),
            ("discs", (discs > 0).then_some(Value::Int(discs))),
            ("mb_albumid", text(&self.id)),
            ("mb_releasegroupid", text(&self.release_group.id)),
        ])
    }

    /// The tracks of every disc in order, each disc's pregap track first.
    pub fn parts(&self) -> Vec<Part> {
        let mut out = Vec::new();
        for medium in &self.media {
            for track in medium.pregap.iter().chain(&medium.tracks) {
                out.push(self.part(medium.position, track));
            }
        }
        out
    }

    fn part(&self, disc: i64, track: &Track) -> Part {
        let credit = match track.artist_credit.is_empty() {
            true => &self.artist_credit,
            false => &track.artist_credit,
        };
        let (composer, composer_sort) = track.recording.composers();
        let number = track.position;
        let length = match track.length {
            0 => track.recording.length,
            length => length,
        };
        Part {
            key: FileKey(format!("{disc}-{number:02}")),
            id: track.id.clone(),
            fields: fields([
                ("title", text(&track.title)),
                ("artist_credit", list(alternate(credit))),
                ("mb_artistid", list(flatten(credit).ids)),
                ("composer", text(&composer)),
                ("composer_sort", text(&composer_sort)),
                ("disc", Some(Value::Int(disc))),
                ("number", Some(Value::Int(number))),
                ("mb_trackid", text(&track.recording.id)),
                ("mb_releasetrackid", text(&track.id)),
            ]),
            length: (length > 0).then(|| Duration::from_millis(length)),
        }
    }

    /// How many tracks there are, besides pregap tracks.
    pub fn track_count(&self) -> usize {
        let count = |m: &Medium| m.tracks.len().max(m.track_count);
        match self.media.iter().map(count).sum() {
            0 => self.track_count,
            count => count,
        }
    }

    pub fn pregap_count(&self) -> usize {
        self.media.iter().filter(|m| m.pregap.is_some()).count()
    }

    /// The title, artist, year and country, labels, format, and track count.
    pub fn describe(&self) -> String {
        let year = self.date.get(..4).unwrap_or(&self.date);
        let labels: Vec<_> = self
            .label_info
            .iter()
            .map(|info| join(" ", &[&info.label.name, &info.catalog_number]))
            .filter(|label| !label.is_empty())
            .collect();
        let tracks = crate::core::count(self.track_count(), "track");
        join(
            " | ",
            &[
                &self.title,
                &flatten(&self.artist_credit).name,
                &join(" ", &[year, &self.country]),
                &labels.join(", "),
                &self.formats(),
                &tracks,
            ],
        )
    }

    /// Such as "2xCD" or "CD + DVD".
    fn formats(&self) -> String {
        let mut counts: Vec<(&str, usize)> = Vec::new();
        for format in self.media.iter().map(|m| m.format.as_str()) {
            match counts.iter_mut().find(|(name, _)| *name == format) {
                Some((_, count)) => *count += 1,
                None => counts.push((format, 1)),
            }
        }
        let formats = counts.iter().filter(|(name, _)| !name.is_empty());
        let formats = formats.map(|(name, count)| match count {
            1 => name.to_string(),
            _ => format!("{count}x{name}"),
        });
        formats.collect::<Vec<_>>().join(" + ")
    }
}

impl Recording {
    /// The composers of the works this is a performance of, and their sort
    /// names. Each is listed once, even in a medley.
    fn composers(&self) -> (String, String) {
        let works = self
            .relations
            .iter()
            .filter(|r| r.ty == "performance")
            .filter_map(|r| r.work.as_ref());
        let mut seen = BTreeSet::new();
        let (mut names, mut sorts) = (Vec::new(), Vec::new());
        for relation in works.flat_map(|work| &work.relations) {
            let Some(artist) = &relation.artist else {
                continue;
            };
            let key = first_of(&artist.id, &artist.name);
            if relation.ty == "composer" && seen.insert(key) {
                names.push(artist.name.as_str());
                sorts.push(first_of(&artist.sort_name, &artist.name));
            }
        }
        (names.join(", "), sorts.join(", "))
    }
}

/// An artist credit as one name.
struct Flat {
    name: String,
    sort: String,
    ids: Vec<String>,
}

fn flatten(credits: &[Credit]) -> Flat {
    let join = |name: fn(&Credit) -> &str| {
        let parts = credits.iter().map(|c| [name(c), &c.joinphrase]);
        parts.flatten().collect()
    };
    let ids = credits.iter().map(|c| c.artist.id.clone());
    Flat {
        name: join(Credit::artist_name),
        sort: join(Credit::sort_name),
        ids: ids.filter(|id| !id.is_empty()).collect(),
    }
}

/// An artist credit as names and the phrases between them, alternating.
fn alternate(credits: &[Credit]) -> Vec<String> {
    let mut out = Vec::new();
    for credit in credits {
        out.push(credit.artist_name().to_owned());
        out.push(credit.joinphrase.clone());
    }
    // Text after the last name has no name to be between.
    if let Some(end) = out.pop()
        && let Some(last) = out.last_mut()
    {
        last.push_str(&end);
    }
    out
}

impl Credit {
    fn is_placeholder(&self) -> bool {
        !self.name.is_empty()
            && (self.artist.name.is_empty()
                || SPECIAL_PURPOSE.contains(&self.artist.id.as_str()))
    }

    /// The artist's own name, rather than the one on this release.
    fn artist_name(&self) -> &str {
        match self.is_placeholder() {
            true => &self.name,
            false => &self.artist.name,
        }
    }

    fn sort_name(&self) -> &str {
        match self.is_placeholder() {
            true => &self.name,
            false => first_of(&self.artist.sort_name, &self.artist.name),
        }
    }
}

fn first_of<'a>(a: &'a str, b: &'a str) -> &'a str {
    if a.is_empty() { b } else { a }
}

fn join(separator: &str, parts: &[&str]) -> String {
    let parts = parts.iter().filter(|part| !part.is_empty());
    parts.copied().collect::<Vec<_>>().join(separator)
}

fn text(s: &str) -> Option<Value> {
    (!s.is_empty()).then(|| Value::Text(s.to_owned()))
}

fn list(l: Vec<String>) -> Option<Value> {
    (!l.is_empty()).then_some(Value::List(l))
}

/// As much of a date as is known. MusicBrainz has some like "????-05".
fn date(s: &str) -> Option<Value> {
    let known = [10, 7, 4].into_iter().filter_map(|len| s.get(..len));
    known
        .map(str::to_owned)
        .find(|s| is_date(s))
        .map(Value::Text)
}

fn fields<const N: usize>(pairs: [(&str, Option<Value>); N]) -> Fields {
    let known = pairs.into_iter();
    known
        .filter_map(|(name, value)| Some((name.to_owned(), value?)))
        .collect()
}

#[cfg(test)]
mod tests {
    use std::io::{Read, Write};
    use std::net::TcpListener;

    use super::*;

    const ID: &str = "11111111-2222-3333-4444-555555555555";

    #[test]
    fn ids() {
        let release = Some(Id::Release(ID.into()));
        for text in [
            ID.to_owned(),
            format!(" musicbrainz:{ID}\n"),
            format!("https://musicbrainz.org/release/{ID}"),
            format!("beta.musicbrainz.org/release/{ID}/discids?x#y"),
        ] {
            assert_eq!(parse_id(&text), release, "{text}");
        }
        assert_eq!(
            parse_id(&format!("https://musicbrainz.org/release-group/{ID}")),
            Some(Id::Group(ID.into()))
        );
        for text in [
            "Kind of Blue",
            "",
            &format!("https://musicbrainz.org/artist/{ID}"),
            &format!("https://example.com/release/{ID}"),
            &format!("{ID}0"),
        ] {
            assert_eq!(parse_id(text), None, "{text}");
        }
    }

    #[test]
    fn quotes_searches() {
        assert_eq!(phrase(r#"a "b" \c"#), r#""a \"b\" \\c""#);
    }

    #[test]
    fn dates() {
        let known = |s| Some(Value::Text(String::from(s)));
        assert_eq!(date("1959-08-17"), known("1959-08-17"));
        assert_eq!(date("1959"), known("1959"));
        assert_eq!(date("1959-??-17"), known("1959"));
        assert_eq!(date("????-08"), None);
        assert_eq!(date(""), None);
    }

    #[test]
    fn credits() {
        let credits: Vec<Credit> = serde_json::from_str(
            r#"[
                {"name": "Printed", "joinphrase": " feat. ",
                 "artist": {"id": "a", "name": "Own", "sort-name": "Own, S"}},
                {"name": "Company", "joinphrase": " (live)", "artist": {
                    "id": "a0ef7e1d-44ff-4039-9435-7d5fefdeecc9",
                    "name": "[theatre]", "sort-name": "[theatre]"}}
            ]"#,
        )
        .unwrap();
        let flat = flatten(&credits);
        assert_eq!(flat.name, "Own feat. Company (live)");
        assert_eq!(flat.sort, "Own, S feat. Company (live)");
        assert_eq!(flat.ids.len(), 2);
        assert_eq!(alternate(&credits), ["Own", " feat. ", "Company (live)"]);
    }

    /// MusicBrainz sends null for much of what it doesn't know.
    #[test]
    fn missing_values() {
        let release: Release = serde_json::from_str(
            r#"{"id": "r", "title": "T", "date": null, "country": null,
                "label-info": [{"catalog-number": null, "label": null}],
                "media": [
                    {"position": 1, "format": null, "tracks": [
                        {"id": "t", "position": 1, "title": "A",
                         "length": null, "recording": {"id": "x"}}],
                     "pregap": {"id": "p", "position": 0, "title": "P",
                                "length": 5000}}]}"#,
        )
        .unwrap();
        assert_eq!(release.describe(), "T | 1 track");
        assert_eq!((release.track_count(), release.pregap_count()), (1, 1));
        let parts = release.parts();
        let keys: Vec<_> = parts.iter().map(|p| p.key.0.as_str()).collect();
        assert_eq!(keys, ["1-00", "1-01"]);
        assert_eq!(parts[0].fields["number"], Value::Int(0));
        assert_eq!(parts[0].length, Some(Duration::from_secs(5)));
        assert_eq!(parts[1].length, None);
    }

    /// Answers each request with the next of these statuses.
    fn server<const N: usize>(statuses: [&'static str; N]) -> String {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        std::thread::spawn(move || {
            for status in statuses {
                let (mut stream, _) = listener.accept().unwrap();
                let _ = stream.read(&mut [0; 4096]).unwrap();
                let head = "Content-Length: 2\r\nConnection: close";
                write!(stream, "HTTP/1.1 {status}\r\n{head}\r\n\r\n{{}}")
                    .unwrap();
            }
        });
        url
    }

    #[test]
    fn requests_are_spaced_and_retried() {
        let interval = Duration::from_millis(60);
        let busy = "503 Service Unavailable";
        let url = server(["200 OK", busy, "200 OK", "404 Not Found"]);
        let mut client = Client::new(url, interval);
        let mut get = |path| client.get::<serde_json::Value>(path, &[]);

        let start = Instant::now();
        assert!(get("a").unwrap().is_some());
        // Answered from memory. Another request would use up a status, and "b"
        // would get the 404.
        assert!(get("a").unwrap().is_some());
        assert!(get("b").unwrap().is_some());
        assert!(start.elapsed() >= interval * 2);
        assert!(get("c").unwrap().is_none());
        assert!(start.elapsed() >= interval * 3);
    }

    #[test]
    fn gives_up_when_always_busy() {
        let busy = "503 Service Unavailable";
        let mut client =
            Client::new(server([busy; 4]), Duration::from_millis(1));
        let got = client.get::<serde_json::Value>("a", &[]);
        assert!(got.unwrap_err().to_string().contains("503"));
    }
}
