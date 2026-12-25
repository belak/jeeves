//! Matches files to the tracks of a release.

use std::collections::BTreeMap;
use std::path::Path;
use std::sync::LazyLock;
use std::time::Duration;

use regex::Regex;

use super::musicbrainz::Release;
use crate::core::{InputFile, Part, Value, count};

/// How far a file's length may be from its track's to fit.
const TOLERANCE: Duration = Duration::from_secs(3);

/// What a file's tags say it is, or else its folder and name.
pub struct Position {
    pub disc: i64,
    /// 0 is a pregap track.
    pub number: Option<i64>,
    pub title: Option<String>,
}

pub fn position(file: &InputFile) -> Position {
    static NAMES: LazyLock<Regex> = LazyLock::new(|| {
        Regex::new(
            r"(?x)^(?:
                (?<disc>\d{1,3})-(?<number>\d{1,4})\s+
              | (?<dot>\d{1,4})(?:\.\s+ | \s+-\s+)
            )(?<title>\S.*)$",
        )
        .expect("the pattern is valid")
    });
    let mut disc = match file.fields.get("disc") {
        Some(Value::Int(disc)) if *disc > 0 => Some(*disc),
        _ => folder_disc(&file.name),
    };
    let mut number = match file.fields.get("number") {
        Some(Value::Int(number)) => Some(*number),
        _ => None,
    };
    let mut title = text(file, "title").map(str::to_owned);

    let name = file.name.file_stem().unwrap_or_default().to_string_lossy();
    if (number.is_none() || title.is_none())
        && let Some(found) = NAMES.captures(&name)
    {
        let int = |group| found.name(group)?.as_str().parse().ok();
        disc = disc.or_else(|| int("disc").filter(|disc| *disc > 0));
        number = number.or_else(|| int("number").or_else(|| int("dot")));
        title = title.or_else(|| Some(found["title"].trim().to_owned()));
    }
    Position {
        disc: disc.unwrap_or(1),
        number,
        title,
    }
}

/// The disc that a file's folder is for, as in `CD1/` or `Disc 2 - Live/`.
pub fn folder_disc(name: &Path) -> Option<i64> {
    static FOLDER: LazyLock<Regex> = LazyLock::new(|| {
        Regex::new(r"(?i)^(?:cd|dis[ck])[ _-]*(\d{1,3})\b")
            .expect("the pattern is valid")
    });
    let folder = name.parent().filter(|f| f.components().count() == 1)?;
    let folder = folder.to_string_lossy();
    let disc = FOLDER.captures(&folder)?[1].parse().ok()?;
    (disc > 0).then_some(disc)
}

pub fn text<'a>(file: &'a InputFile, field: &str) -> Option<&'a str> {
    match file.fields.get(field) {
        Some(Value::Text(s)) if !s.is_empty() => Some(s),
        _ => None,
    }
}

/// Finds each file's track: by release track ID, then by recording ID when
/// only one free track has it, then by disc and number, whatever the lengths.
pub fn assign(files: &[InputFile], parts: &[Part]) -> Vec<Option<usize>> {
    let mut out = vec![None; files.len()];
    let mut free = vec![true; parts.len()];
    let has = |part: &Part, field: &str, value: &str| matches!(part.fields.get(field), Some(Value::Text(s)) if s == value);

    // Files that claim the same track are copies of each other, or tagged
    // wrong, so only the first gets one.
    let mut claimed = vec![false; files.len()];
    for (i, file) in files.iter().enumerate() {
        let Some(id) = text(file, "mb_releasetrackid") else {
            continue;
        };
        if let Some(part) = parts.iter().position(|p| p.id == id) {
            claimed[i] = true;
            if free[part] {
                free[part] = false;
                out[i] = Some(part);
            }
        }
    }
    for (i, file) in files.iter().enumerate() {
        let Some(id) = text(file, "mb_trackid").filter(|_| !claimed[i]) else {
            continue;
        };
        let mut found = (0..parts.len())
            .filter(|&p| free[p] && has(&parts[p], "mb_trackid", id));
        if let (Some(part), None) = (found.next(), found.next()) {
            free[part] = false;
            out[i] = Some(part);
        }
    }

    let mut places = BTreeMap::new();
    for (i, part) in parts.iter().enumerate() {
        if let (Some(Value::Int(disc)), Some(Value::Int(number))) =
            (part.fields.get("disc"), part.fields.get("number"))
        {
            places.insert((*disc, *number), i);
        }
    }
    for (i, file) in files.iter().enumerate() {
        let place = position(file);
        if out[i].is_none()
            && !claimed[i]
            && let Some(number) = place.number
            && let Some(&part) = places.get(&(place.disc, number))
            && free[part]
        {
            free[part] = false;
            out[i] = Some(part);
        }
    }
    out
}

/// How well a release fits the files. The smallest is the best.
#[derive(Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct Fit {
    /// How many more or fewer tracks it has.
    missing: usize,
    lengths: Lengths,
}

#[derive(Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Lengths {
    /// Each is close enough. Holds the total difference.
    Fit(Duration),
    /// The release has no tracks yet, or some lengths aren't known.
    Unknown,
    /// Some are off. Holds the total difference.
    Off(Duration),
    /// This many files are none of its tracks.
    Unmatched(usize),
}

impl Fit {
    /// Compares a release with the files, only by its track count unless
    /// `full` says that it was looked up.
    pub fn of(release: &Release, full: bool, files: &[InputFile]) -> Self {
        // A rip may or may not have the pregap tracks.
        let tracks = release.track_count();
        let missing = tracks
            .abs_diff(files.len())
            .min((tracks + release.pregap_count()).abs_diff(files.len()));
        let lengths = match full && missing == 0 {
            true => lengths(&release.parts(), files),
            false => Lengths::Unknown,
        };
        Fit { missing, lengths }
    }

    /// Whether looking the release up could show a better fit. A search
    /// doesn't count pregap tracks.
    pub fn is_close(release: &Release, files: &[InputFile]) -> bool {
        let tracks = release.track_count();
        tracks == files.len() || tracks + 1 == files.len()
    }

    pub fn describe(&self, files: usize) -> String {
        if self.missing > 0 {
            return format!("not the {} here", count(files, "file"));
        }
        let clock = |d: &Duration| {
            let seconds = (d.as_millis() + 500) / 1000;
            format!("{}:{:02}", seconds / 60, seconds % 60)
        };
        match &self.lengths {
            Lengths::Fit(_) => "lengths fit".into(),
            Lengths::Unknown => "lengths unknown".into(),
            Lengths::Off(d) => format!("lengths off by {} in total", clock(d)),
            Lengths::Unmatched(n) => {
                format!("no track for {}", count(*n, "file"))
            }
        }
    }
}

fn lengths(parts: &[Part], files: &[InputFile]) -> Lengths {
    let assigned = assign(files, parts);
    let unmatched = assigned.iter().filter(|part| part.is_none()).count();
    if unmatched > 0 {
        return Lengths::Unmatched(unmatched);
    }
    let mut total = Duration::ZERO;
    let mut fit = true;
    for (file, part) in files.iter().zip(assigned) {
        let expected = part.and_then(|part| parts[part].length);
        let (Some(length), Some(expected)) = (file.length, expected) else {
            return Lengths::Unknown;
        };
        let gap = length.abs_diff(expected);
        total += gap;
        fit &= gap <= TOLERANCE;
    }
    match fit {
        true => Lengths::Fit(total),
        false => Lengths::Off(total),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::{Fields, FileKey};

    fn file(name: &str, fields: &[(&str, Value)]) -> InputFile {
        let fields = fields.iter().map(|(k, v)| (k.to_string(), v.clone()));
        InputFile {
            name: name.into(),
            fields: fields.collect(),
            length: None,
        }
    }

    fn text(s: &str) -> Value {
        Value::Text(s.into())
    }

    fn at(disc: i64, number: i64) -> Vec<(&'static str, Value)> {
        vec![("disc", Value::Int(disc)), ("number", Value::Int(number))]
    }

    /// Three tracks on disc 1 and one on disc 2, with IDs such as `t-1-1`.
    fn parts() -> Vec<Part> {
        let places = [(1, 1), (1, 2), (1, 3), (2, 1)];
        let part = |(disc, number)| {
            let mut fields: Fields = at(disc, number)
                .into_iter()
                .map(|(k, v)| (k.to_owned(), v))
                .collect();
            let recording = format!("r-{disc}-{number}");
            fields.insert("mb_trackid".into(), Value::Text(recording));
            Part {
                key: FileKey(format!("{disc}-{number:02}")),
                id: format!("t-{disc}-{number}"),
                fields,
                length: Some(Duration::from_secs(100)),
            }
        };
        places.map(part).into()
    }

    #[test]
    fn assigns_by_id_then_position() {
        let files = [
            file("a.flac", &at(1, 2)),
            // The ID wins over the position.
            file(
                "b.flac",
                &[at(9, 9), vec![("mb_releasetrackid", text("t-2-1"))]]
                    .concat(),
            ),
            file("c.flac", &[("mb_trackid", text("r-1-1"))]),
            file("d.flac", &at(1, 2)), // its track is taken
            file("e.flac", &at(1, 4)), // no such track
            file("03. Three.flac", &[("mb_releasetrackid", text("gone"))]),
        ];
        assert_eq!(
            assign(&files, &parts()),
            [Some(1), Some(3), Some(0), None, None, Some(2)]
        );
    }

    #[test]
    fn copies_of_one_track_get_no_other() {
        let id = ("mb_releasetrackid", text("t-1-1"));
        let files = [
            file("a.flac", std::slice::from_ref(&id)),
            file("b.flac", &[at(1, 2), vec![id]].concat()),
        ];
        assert_eq!(assign(&files, &parts()), [Some(0), None]);
    }

    #[test]
    fn a_recording_on_two_tracks_says_nothing() {
        let mut parts = parts();
        let same = parts[0].fields["mb_trackid"].clone();
        parts[1].fields.insert("mb_trackid".into(), same.clone());
        let files = [file("a.flac", &[("mb_trackid", same)])];
        assert_eq!(assign(&files, &parts), [None]);
    }

    #[test]
    fn positions_from_names() {
        let title = ("title", text("Tagged"));
        let number = ("number", Value::Int(3));
        for (name, fields, disc, number, want) in [
            ("01. Intro.flac", vec![], 1, Some(1), Some("Intro")),
            ("07 - A Song.flac", vec![], 1, Some(7), Some("A Song")),
            ("2-03 Deep.flac", vec![], 2, Some(3), Some("Deep")),
            ("00. Hidden.flac", vec![], 1, Some(0), Some("Hidden")),
            ("Intro.flac", vec![], 1, None, None),
            ("99 Problems.flac", vec![], 1, None, None),
            (
                "03. X.flac",
                vec![title.clone()],
                1,
                Some(3),
                Some("Tagged"),
            ),
            ("CD2/03. X.flac", vec![], 2, Some(3), Some("X")),
            ("Disc 2 - Live/1-03 X.flac", vec![], 2, Some(3), Some("X")),
            // Tags that are complete say it all.
            (
                "2-04 X.flac",
                vec![title, number],
                1,
                Some(3),
                Some("Tagged"),
            ),
            ("CD2/03. X.flac", at(1, 4), 1, Some(4), Some("X")),
        ] {
            let got = position(&file(name, &fields));
            assert_eq!(
                (got.disc, got.number, got.title.as_deref()),
                (disc, number, want),
                "{name}"
            );
        }
    }

    #[test]
    fn disc_folders() {
        let disc = |folder: &str| folder_disc(&Path::new(folder).join("x"));
        for folder in ["CD1", "cd 01", "Disc_1", "Disk 1 (Live)"] {
            assert_eq!(disc(folder), Some(1), "{folder}");
        }
        for folder in ["", "Bonus", "CD", "Discovery", "CD0", "CD1/more"] {
            assert_eq!(disc(folder), None, "{folder}");
        }
    }

    #[test]
    fn ranks_by_count_then_lengths() {
        let release = |count: usize, length: u64| -> Release {
            let track = |n| {
                format!(
                    r#"{{"id": "{n}", "position": {n}, "length": {length}}}"#
                )
            };
            let tracks: Vec<_> = (1..=count).map(track).collect();
            let tracks = tracks.join(",");
            let json = format!(
                r#"{{"id": "r", "media": [
                    {{"position": 1, "tracks": [{tracks}]}}]}}"#
            );
            serde_json::from_str(&json).unwrap()
        };
        let mut files = vec![file("1", &at(1, 1)), file("2", &at(1, 2))];
        for file in &mut files {
            file.length = Some(Duration::from_secs(100));
        }
        let fit =
            |count, length| Fit::of(&release(count, length), true, &files);
        let ranked = [
            fit(2, 100_000),
            fit(2, 102_000),
            Fit::of(&release(2, 0), true, &files),
            fit(2, 105_000),
            fit(3, 100_000),
            fit(5, 100_000),
        ];
        assert!(ranked.is_sorted(), "{ranked:?}");
        let described = ranked.map(|fit| fit.describe(2));
        assert_eq!(
            described,
            [
                "lengths fit",
                "lengths fit",
                "lengths unknown",
                "lengths off by 0:10 in total",
                "not the 2 files here",
                "not the 2 files here",
            ]
        );
    }
}
