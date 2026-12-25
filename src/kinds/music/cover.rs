//! Which cover each file embeds.

use std::cmp::Reverse;
use std::fs;
use std::path::Path;

use lofty::picture::{MimeType, Picture, PictureType};

use super::front;
use crate::core::{
    Additions, Cache, ContentHash, Data, Error, File, Folder, Item, NewFile,
    Result, Settings, Value,
};
use crate::kinds::picture::{Info, RULES, describe, embedded};

pub const COVER: &str = "cover";

/// The setting that says where covers come from: one for the album, or each
/// track's own, for folders of unrelated tracks.
pub const ART: &str = "art";
pub const ART_CHOICES: &[&str] = &["album", "track"];

/// What a file holds besides its fields, by name.
type Extra = Vec<(String, Value)>;

/// Fills in the cover each file should embed.
pub fn complete(
    folder: &Folder,
    settings: &Settings,
    item: &mut Item,
) -> Result<Additions> {
    let mut out = Additions::default();
    let names: Vec<_> = folder.others.iter().filter(|n| is_cover(n)).collect();
    let original = match names[..] {
        [] => None,
        [name] => {
            let bytes = read(folder, name)?;
            Info::of(&bytes).map_err(|e| unreadable(name, e))?;
            Some((name, bytes))
        }
        _ => {
            let names: Vec<_> = names.iter().map(|n| n.as_str()).collect();
            let names = names.join(" and ");
            return Err(Error::Other(format!(
                "there can only be one cover, so delete one of {names}"
            )));
        }
    };

    if settings[ART] == "track" {
        if let Some((name, _)) = original {
            out.warnings
                .push(format!("{name} isn't used, since {ART} is \"track\""));
        }
        let files = folder.item.files.iter().zip(folder.paths);
        for (file, (now, path)) in item.files.iter_mut().zip(files) {
            let Some(Value::Data(held)) = now.fields.get(COVER) else {
                continue;
            };
            let bytes = || front(path, held);
            match copy(folder.cache, &held.hash, bytes, |copy| copy == held)? {
                Ok(copy) => {
                    file.fields.insert(COVER.into(), Value::Data(copy));
                }
                Err(e) => {
                    out.warnings.push(format!(
                        "the pictures in {} are left alone, since its cover \
                         can't be read: {e}",
                        now.name
                    ));
                    keep_pictures(file, now);
                }
            }
        }
        return Ok(out);
    }

    let held = |copy: &Data| {
        let mut files = folder.item.files.iter();
        files.all(|file| {
            matches!(file.fields.get(COVER), Some(Value::Data(d)) if d == copy)
        })
    };
    let copy = match original {
        Some((name, bytes)) => {
            let hash = Data::hash(&bytes);
            copy(folder.cache, &hash, || Ok(bytes), held)?
                .map_err(|e| unreadable(name, e))?
        }
        None => match choose(folder, held, &mut out)? {
            Some(copy) => copy,
            None => {
                // Without a cover, any other pictures are better than none.
                for (file, now) in item.files.iter_mut().zip(&folder.item.files)
                {
                    keep_pictures(file, now);
                }
                return Ok(out);
            }
        },
    };
    item.fields.insert(COVER.into(), Value::Data(copy));
    Ok(out)
}

/// Leaves a file's pictures as they are.
fn keep_pictures(file: &mut File, now: &File) {
    if let Some(cover) = now.fields.get(COVER) {
        file.fields.insert(COVER.into(), cover.clone());
    }
    let pictures = now.extra.iter();
    file.extra = pictures
        .filter(|(_, value)| matches!(value, Value::Data(_)))
        .cloned()
        .collect();
}

/// Reads a file in the item's folder.
fn read(folder: &Folder, name: &str) -> Result<Vec<u8>> {
    let path = folder.dir.join(name);
    fs::read(&path).map_err(|e| Error::io(&path, e))
}

/// Whether a file in the item's folder is its cover.
fn is_cover(name: &str) -> bool {
    ["cover.jpg", "cover.png"]
        .iter()
        .any(|cover| name.eq_ignore_ascii_case(cover))
}

/// Whether a file in the item's folder can become its cover.
fn is_named_like_cover(name: &str) -> bool {
    let any = |names: &[&str], name: &str| {
        names.iter().any(|n| name.eq_ignore_ascii_case(n))
    };
    !is_cover(name)
        && name.rsplit_once('.').is_some_and(|(stem, ext)| {
            any(&["cover", "front", "art", "album", "folder"], stem)
                && any(&["jpg", "jpeg", "png"], ext)
        })
}

fn unreadable(name: &str, e: impl std::fmt::Display) -> Error {
    Error::Other(format!("can't read the cover {name}: {e}"))
}

/// An image that can become the cover file.
struct Candidate<'a> {
    /// Where it is, for warnings.
    from: String,
    read: Box<dyn Fn() -> Result<Vec<u8>> + 'a>,
}

/// The images that can become the cover file: first the files named like one,
/// then the covers that the media embeds.
fn candidates<'a>(folder: &'a Folder) -> Vec<Candidate<'a>> {
    let mut out = Vec::new();
    for name in folder.others.iter().filter(|n| is_named_like_cover(n)) {
        if !folder.dir.join(name).is_dir() {
            let read = Box::new(move || read(folder, name));
            let from = name.clone();
            out.push(Candidate { from, read });
        }
    }

    let mut covers: Vec<(&Data, &Path, Vec<&str>)> = Vec::new();
    for (file, path) in folder.item.files.iter().zip(folder.paths) {
        let Some(Value::Data(held)) = file.fields.get(COVER) else {
            continue;
        };
        match covers.iter_mut().find(|(data, _, _)| *data == held) {
            Some((_, _, names)) => names.push(&file.name),
            None => covers.push((held, path, vec![&file.name])),
        }
    }
    out.extend(covers.into_iter().map(|(held, path, names)| Candidate {
        from: format!("the cover in {}", names.join(", ")),
        read: Box::new(move || front(path, held)),
    }));
    out
}

/// Makes the largest candidate that can be read the cover file, and returns
/// the copy of it to embed. The first one wins a tie.
fn choose(
    folder: &Folder,
    held: impl Fn(&Data) -> bool,
    out: &mut Additions,
) -> Result<Option<Data>> {
    let skipped = |from: &str, e| {
        format!("{from} isn't used, since it can't be read: {e}")
    };
    let mut found = Vec::new();
    for candidate in candidates(folder) {
        match Info::of(&(candidate.read)()?) {
            Ok(info) => found.push((info, candidate)),
            Err(e) => out.warnings.push(skipped(&candidate.from, e)),
        }
    }
    found.sort_by_key(|(info, _)| Reverse(info.shorter_side()));

    // Damage only shows when decoding, so the next largest may be needed.
    for (info, candidate) in found {
        let bytes = (candidate.read)()?;
        let hash = Data::hash(&bytes);
        match copy(folder.cache, &hash, || Ok(bytes.clone()), &held)? {
            Ok(copy) => {
                let label = describe(&bytes);
                out.files.push(NewFile {
                    name: format!("cover.{}", info.extension()),
                    data: Data::new(bytes, label),
                });
                return Ok(Some(copy));
            }
            Err(e) => out.warnings.push(skipped(&candidate.from, e)),
        }
    }
    if !out.warnings.is_empty() {
        out.warnings.push(
            "no cover can be read, so the files keep their pictures".into(),
        );
    }
    Ok(None)
}

/// The copy to embed of the image with this hash. Its content is left out if
/// the files already hold it, so that nothing has to be decoded. The inner
/// error is about the image, and the outer one about getting it.
fn copy(
    cache: &Cache,
    original: &ContentHash,
    bytes: impl FnOnce() -> Result<Vec<u8>>,
    held: impl Fn(&Data) -> bool,
) -> Result<Result<Data, String>> {
    let key = format!("{RULES} {original}");
    let cached = cache.recall(&key).and_then(|text| {
        let (hash, label) = text.split_once(' ')?;
        Some(Data {
            hash: ContentHash::parse(hash)?,
            label: label.to_owned(),
            bytes: None,
        })
    });
    if let Some(copy) = cached.filter(held) {
        return Ok(Ok(copy));
    }
    let copy = match embedded(bytes()?) {
        Ok(copy) => copy,
        Err(e) => return Ok(Err(e)),
    };
    let label = describe(&copy);
    let copy = Data::new(copy, label);
    cache.note(&key, &format!("{} {}", copy.hash, copy.label));
    Ok(Ok(copy))
}

/// Sorts a file's pictures into its cover, which is the first one marked as
/// the front, and the others.
pub fn split(pictures: &[Picture]) -> (Option<Data>, Extra) {
    let first = pictures.iter().position(is_front);
    let mut cover = None;
    let mut others = Extra::new();
    for (i, picture) in pictures.iter().enumerate() {
        let data = data(picture);
        match first == Some(i) {
            true => cover = Some(data),
            false => others.push((name(picture), Value::Data(data))),
        }
    }
    (cover, others)
}

/// Changes a file's pictures to the wanted cover and the others to keep. A
/// cover that is already right is left as it is, description included.
pub fn arrange<T>(
    pictures: Vec<T>,
    picture: impl Fn(&T) -> &Picture,
    new: impl FnOnce(Picture) -> T,
    cover: Option<&Value>,
    keep: &[(String, Value)],
) -> Result<Vec<T>> {
    let first = pictures.iter().position(|p| is_front(picture(p)));
    let mut out = Vec::new();
    let mut found = false;
    for (i, item) in pictures.into_iter().enumerate() {
        let value = Value::Data(data(picture(&item)));
        if first == Some(i) {
            if cover == Some(&value) {
                found = true;
                out.push(item);
            }
        } else if keep.contains(&(name(picture(&item)), value)) {
            out.push(item);
        }
    }
    if let Some(Value::Data(cover)) = cover
        && !found
    {
        let bytes = cover.bytes.as_deref().ok_or_else(|| {
            Error::Other("the cover's content is missing".into())
        })?;
        let cover = Picture::unchecked(bytes.to_vec())
            .pic_type(PictureType::CoverFront)
            .mime_type(MimeType::Jpeg)
            .build();
        out.insert(0, new(cover));
    }
    Ok(out)
}

pub fn is_front(picture: &Picture) -> bool {
    picture.pic_type() == PictureType::CoverFront
}

fn data(picture: &Picture) -> Data {
    let bytes = picture.data();
    Data {
        hash: Data::hash(bytes),
        label: describe(bytes),
        bytes: None,
    }
}

/// What the review calls a picture that isn't the cover.
fn name(picture: &Picture) -> String {
    match picture.pic_type() {
        PictureType::CoverFront => "extra front cover",
        PictureType::CoverBack => "back cover",
        _ => "picture",
    }
    .into()
}
