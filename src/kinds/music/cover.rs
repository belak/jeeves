//! Which cover each file embeds.

use std::cmp::Reverse;
use std::fs;
use std::path::Path;

use lofty::picture::{MimeType, Picture, PictureType};

use super::{Format, flac, front, pcm};
use crate::core::{
    Additions, Cache, ContentHash, Data, Error, File, Folder, Item, NewFile,
    Offer, OnDisk, Origin, Result, Settings, SyncSetting, SyncSettings,
    SyncType, Unused, Value,
};
use crate::kinds::picture::{
    Info, MAX_JPEG_SIDE, MAX_SIZE, RULES, baseline, describe, embedded, scaled,
};

pub const COVER: &str = "cover";

/// The setting that says where covers come from: one for the album, or each
/// track's own, for folders of unrelated tracks.
pub const ART: &str = "art";
pub const ART_CHOICES: &[&str] = &["album", "track"];

const COVER_SIZE: &str = "cover_size";
const COVER_FILE: &str = "cover_file";

/// The `cover_size` of a synced library that doesn't set it. Embedded covers
/// only have one with `convert`.
const DEFAULT_SIZE: u32 = 500;

/// What a synced library can ask for.
pub const SYNC: &[SyncSetting] = &[
    SyncSetting {
        name: COVER_SIZE,
        // Covers never get larger, so the highest ones keep their size.
        ty: SyncType::Number(64..=MAX_JPEG_SIDE as i64),
        example: Value::Int(DEFAULT_SIZE as i64),
        help: "the most pixels for covers, and the default with convert",
        needs_source: false,
    },
    SyncSetting {
        name: COVER_FILE,
        ty: SyncType::Flag,
        example: Value::Bool(true),
        help: "also writes a cover.jpg of that size at most",
        needs_source: true,
    },
];

/// What a file holds besides its fields, by name.
type Extra = Vec<(String, Value)>;

/// Whether the Cover Art Archive's front cover could become the cover file.
pub fn wants_offers(
    others: &[String],
    importing: bool,
    settings: &Settings,
) -> bool {
    settings[ART] != "track"
        && (importing || !others.iter().any(|name| is_cover(name)))
}

/// Checks that the user can choose the cover of a new album.
pub fn allowed(settings: &Settings) -> Result<()> {
    if settings[ART] == "track" {
        return Err(Error::overridable(format!(
            "can't be the cover, since {ART} is \"track\", so each file keeps \
             its own"
        )));
    }
    Ok(())
}

/// Checks an image that the user chose as the cover of a new album.
pub fn check(bytes: Vec<u8>) -> Result<Data> {
    // Decodes all of it, to find damage.
    embedded(bytes.clone()).map_err(Error::Other)?;
    let label = describe(&bytes);
    Ok(Data::new(bytes, label))
}

/// Fills in the cover each file should embed.
pub fn complete(
    folder: &Folder,
    settings: &Settings,
    item: &mut Item,
) -> Result<Additions> {
    let mut out = Additions::default();
    let names: Vec<_> = folder.others.iter().filter(|n| is_cover(n)).collect();
    let original = match names[..] {
        // The user's choice settles any problem with these.
        _ if folder.cover.is_some() => None,
        [] => None,
        [name] => {
            let bytes = read(folder.dir, name)?;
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
        let files = folder.item.files.iter().zip(folder.files);
        for (file, (now, on_disk)) in item.files.iter_mut().zip(files) {
            let Some(Value::Data(held)) = now.fields.get(COVER) else {
                continue;
            };
            let bytes = || front(on_disk.path, held);
            match copy(folder.cache, &held.hash, bytes, |copy| copy == held)? {
                Ok(copy) => {
                    check_room(on_disk.path, now, |data| data == held)?;
                    file.fields.insert(COVER.into(), Value::Data(copy));
                }
                Err(e) => {
                    out.warnings.push(format!(
                        "the pictures in {} are left alone, since its cover \
                         can't be read: {e}",
                        now.name
                    ));
                    keep_pictures(file, now, on_disk)?;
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
        // The cover file of a folder to import is only the first candidate.
        Some((name, bytes)) if !folder.importing => {
            let hash = Data::hash(&bytes);
            let copy = copy(folder.cache, &hash, || Ok(bytes), held)?;
            Some(copy.map_err(|e| unreadable(name, e))?)
        }
        // With a cover file, the archive would never be asked again.
        None if !folder.importing && folder.offers.is_none() => None,
        _ => choose(folder, held, &mut out)?,
    };
    if folder.importing && folder.offers.is_none() {
        out.warnings.push(retry(folder, &out.files));
    }
    let Some(copy) = copy else {
        // Without a cover, any other pictures are better than none.
        let files = folder.item.files.iter().zip(folder.files);
        for (file, (now, on_disk)) in item.files.iter_mut().zip(files) {
            keep_pictures(file, now, on_disk)?;
        }
        return Ok(out);
    };
    item.fields.insert(COVER.into(), Value::Data(copy));
    Ok(out)
}

/// Changes the covers of an item to what a synced library asks for.
pub fn adapt(
    from: &Origin,
    settings: &SyncSettings,
    converts: bool,
    item: &mut Item,
) -> Result<Vec<NewFile>> {
    let size = match settings.get(COVER_SIZE) {
        Some(Value::Int(most)) => Some(*most as u32),
        _ => None,
    };
    if let Some(most) = size.or(converts.then_some(DEFAULT_SIZE)) {
        // If only the item has a cover, and not its content, all files hold it.
        let shared = from.files.first().map(|path| (&mut item.fields, path));
        let own = item.files.iter_mut().map(|file| &mut file.fields);
        let mut done: Vec<(Data, Option<Data>)> = Vec::new();
        for (fields, path) in shared.into_iter().chain(own.zip(from.files)) {
            let Some(Value::Data(cover)) = fields.get_mut(COVER) else {
                continue;
            };
            let smaller = match done.iter().find(|(known, _)| known == cover) {
                Some((_, smaller)) => smaller.clone(),
                None => {
                    let smaller = shrink(from, cover, path, most)?;
                    done.push((cover.clone(), smaller.clone()));
                    smaller
                }
            };
            if let Some(smaller) = smaller {
                *cover = smaller;
            }
        }
    }

    // Otherwise the item doesn't use its cover file.
    if !settings.contains_key(COVER_FILE) || from.settings[ART] == "track" {
        return Ok(Vec::new());
    }
    let new = from.new.iter().find(|new| is_cover(&new.name));
    let (name, bytes) = match new {
        Some(NewFile { name, data, .. }) => {
            (name, data.bytes.as_deref().unwrap_or_default().to_vec())
        }
        None => match from.others.iter().find(|name| is_cover(name)) {
            Some(name) => (name, read(from.dir, name)?),
            None => return Ok(Vec::new()),
        },
    };
    let file = cover_file(from, bytes, size.unwrap_or(DEFAULT_SIZE));
    Ok(vec![file.map_err(|e| unreadable(name, e))?])
}

/// The cover file for a synced library, made from the source's. Its content is
/// left out if only its hash is needed and that is cached.
fn cover_file(
    from: &Origin,
    original: Vec<u8>,
    most: u32,
) -> Result<NewFile, String> {
    let file = |size, data| NewFile {
        name: "cover.jpg".into(),
        size,
        data,
    };
    let hash = Data::hash(&original);
    let key = format!("{RULES} file {most} {hash}");
    let known = from.cache.recall(&key).and_then(|text| {
        let (size, image) = text.split_once(' ')?;
        Some(file(size.parse().ok()?, parse_note(image)?))
    });
    if let Some(known) = known.filter(|_| !from.writing) {
        return Ok(known);
    }
    let bytes = baseline(original, most)?;
    let label = describe(&bytes);
    let made = file(bytes.len() as u64, Data::new(bytes, label));
    let note = format!("{} {}", made.size, note_of(&made.data));
    from.cache.note(&key, &note);
    Ok(made)
}

/// The copy of a cover with no side over `most`. `None` if it stays as it is,
/// because it fits, or because it can't be read, which `fix` accepts too. `path`
/// is a file that holds it, unless its content is known.
fn shrink(
    from: &Origin,
    cover: &Data,
    path: &Path,
    most: u32,
) -> Result<Option<Data>> {
    let key = format!("{RULES} {most} {}", cover.hash);
    if let Some(known) = recall(from.cache, &key) {
        if known == *cover {
            return Ok(None);
        }
        if !from.writing {
            return Ok(Some(known));
        }
    }
    let bytes = match &cover.bytes {
        Some(bytes) => bytes.to_vec(),
        None => front(path, cover)?,
    };
    let smaller = match scaled(bytes, most) {
        Ok(bytes) => {
            let label = describe(&bytes);
            Data::new(bytes, label)
        }
        Err(_) => cover.clone(),
    };
    note(from.cache, &key, &smaller);
    Ok(Some(smaller).filter(|smaller| smaller != cover))
}

/// How to ask the Cover Art Archive again after an import that couldn't.
fn retry(folder: &Folder, new: &[NewFile]) -> String {
    let Some(NewFile { name, .. }) = new.first() else {
        return "run `jeeves update` on the item to retry the download".into();
    };
    // Under another name, the cover still competes in its original size.
    let ext = name.rsplit_once('.').map_or("", |(_, ext)| ext);
    let names = ["front", "folder", "album", "art"];
    let mut names = names.iter().map(|stem| format!("{stem}.{ext}"));
    let free = names.find(|name| {
        !folder.others.iter().any(|n| n.eq_ignore_ascii_case(name))
    });
    let step = match free {
        Some(free) => format!("rename the item's {name} to {free}"),
        None => format!("move {name} out of the item"),
    };
    format!("to retry the download, {step} and run `jeeves update`")
}

/// Leaves a file's pictures as they are.
fn keep_pictures(file: &mut File, now: &File, on_disk: &OnDisk) -> Result<()> {
    check_room(on_disk.path, now, |_| true)?;
    if let Some(cover) = now.fields.get(COVER) {
        file.fields.insert(COVER.into(), cover.clone());
    }
    let pictures = now.extra.iter();
    file.extra = pictures
        .filter(|(_, value)| matches!(value, Value::Data(_)))
        .cloned()
        .collect();
    Ok(())
}

/// Checks that a file to convert has no picture that the item needs but that a
/// FLAC can't hold.
fn check_room(
    path: &Path,
    now: &File,
    needed: impl Fn(&Data) -> bool,
) -> Result<()> {
    if !matches!(Format::of(path)?, Format::Pcm) {
        return Ok(());
    }
    for picture in pcm::pictures(path)? {
        let size = flac::size(&picture);
        if size > MAX_SIZE && needed(&described(picture.data())) {
            let what = match is_front(&picture) {
                true => "front cover".into(),
                false => name(&picture),
            };
            let problem = format!(
                "its {what} takes {size} bytes, but a FLAC can only hold \
                 {MAX_SIZE}, so make it smaller or remove it"
            );
            // The other choice of `art` can do without it.
            let problem = Error::overridable(problem);
            return Err(problem.within(Path::new(&now.name)));
        }
    }
    Ok(())
}

/// Reads a file in the item's folder.
fn read(dir: &Path, name: &str) -> Result<Vec<u8>> {
    let path = dir.join(name);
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
    /// The same for the review, which only needs one place.
    short: String,
    /// Its name, if it is a file in the folder.
    file: Option<&'a str>,
    read: Box<dyn Fn() -> Result<Vec<u8>> + 'a>,
}

/// The images that can become the cover file: the one that a folder to import
/// has, other files named like one, the covers that the media embeds, and what
/// the metadata source offers.
fn candidates<'a>(folder: &'a Folder) -> Vec<Candidate<'a>> {
    let mut out = Vec::new();
    let covers = folder.others.iter().filter(|n| is_cover(n));
    let named = folder.others.iter().filter(|n| is_named_like_cover(n));
    for name in covers.chain(named) {
        if !folder.dir.join(name).is_dir() {
            out.push(Candidate {
                from: name.clone(),
                short: name.clone(),
                file: Some(name),
                read: Box::new(move || read(folder.dir, name)),
            });
        }
    }

    let mut covers: Vec<(&Data, &Path, Vec<&str>)> = Vec::new();
    for (file, on_disk) in folder.item.files.iter().zip(folder.files) {
        let Some(Value::Data(held)) = file.fields.get(COVER) else {
            continue;
        };
        match covers.iter_mut().find(|(data, _, _)| *data == held) {
            Some((_, _, names)) => names.push(&file.name),
            None => covers.push((held, on_disk.path, vec![&file.name])),
        }
    }
    out.extend(covers.into_iter().map(|(held, path, names)| Candidate {
        from: format!("the cover in {}", names.join(", ")),
        short: match names.len() - 1 {
            0 => format!("the cover in {}", names[0]),
            more => format!("the cover in {} and {more} more", names[0]),
        },
        file: None,
        read: Box::new(move || front(path, held)),
    }));
    out.extend(folder.offers.unwrap_or_default().iter().map(offered));
    out
}

fn offered(offer: &Offer) -> Candidate<'_> {
    Candidate {
        from: format!("the cover from {}", offer.from),
        short: offer.from.clone(),
        file: None,
        read: Box::new(move || {
            Ok(offer.data.bytes.as_deref().unwrap_or_default().to_vec())
        }),
    }
}

/// Makes the largest candidate that can be read the cover file, and returns
/// the copy of it to embed. The first one wins a tie, and the user's choice
/// always wins. An import leaves out the file it is made from, and the cover
/// file it replaces.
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
        let bytes = (candidate.read)()?;
        match Info::of(&bytes) {
            Ok(info) => found.push((info, described(&bytes), candidate)),
            Err(e) => out.warnings.push(skipped(&candidate.from, e)),
        }
    }
    found.sort_by_key(|(info, _, _)| Reverse(info.shorter_side()));
    if let Some(offer) = folder.cover {
        let mut chosen = offered(offer);
        let same = found.iter().filter(|(_, data, _)| *data == offer.data);
        chosen.file = same.filter_map(|(_, _, c)| c.file).next();
        let info = Info::of(&(chosen.read)()?)
            .map_err(|e| unreadable(&chosen.from, e))?;
        found.insert(0, (info, offer.data.clone(), chosen));
    }

    // Damage only shows when decoding, so the next largest may be needed.
    let mut found = found.into_iter();
    while let Some((info, _, candidate)) = found.next() {
        let bytes = (candidate.read)()?;
        let hash = Data::hash(&bytes);
        match copy(folder.cache, &hash, || Ok(bytes.clone()), &held)? {
            Ok(copy) => {
                if folder.importing {
                    let used = |name: &&String| {
                        is_cover(name) || Some(name.as_str()) == candidate.file
                    };
                    for name in folder.others.iter().filter(used) {
                        let bytes = read(folder.dir, name)?;
                        // Damage in a smaller one wasn't noticed yet.
                        if Some(name.as_str()) != candidate.file
                            && let Err(e) = embedded(bytes.clone())
                        {
                            let by = match folder.cover {
                                Some(_) => "the chosen cover",
                                None => "a larger image",
                            };
                            out.warnings.push(format!(
                                "{name} can't be read, and is replaced by \
                                 {by}: {e}"
                            ));
                        }
                        out.left_out.push(NewFile {
                            name: name.clone(),
                            size: bytes.len() as u64,
                            data: described(&bytes),
                        });
                    }
                }
                out.unused = unused(
                    &hash,
                    found.map(|(_, data, candidate)| (data, candidate.short)),
                );
                let label =
                    format!("{}, from {}", describe(&bytes), candidate.short);
                out.files.push(NewFile {
                    name: format!("cover.{}", info.extension()),
                    size: bytes.len() as u64,
                    data: Data::new(bytes, label),
                });
                return Ok(Some(copy));
            }
            Err(e) if folder.cover.is_some() => {
                return Err(unreadable(&candidate.from, e));
            }
            Err(e) if candidate.file.is_some_and(is_cover) => {
                // With `art = "track"`, it isn't used.
                return Err(Error::overridable(unreadable(&candidate.from, e)));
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

/// The images that lost to the one with this hash, each only once.
fn unused(
    chosen: &ContentHash,
    lost: impl Iterator<Item = (Data, String)>,
) -> Vec<Unused> {
    let mut out: Vec<Unused> = Vec::new();
    for (data, from) in lost.filter(|(data, _)| data.hash != *chosen) {
        match out.iter_mut().find(|unused| unused.data == data) {
            Some(unused) => {
                unused.from.push_str(", ");
                unused.from.push_str(&from);
            }
            None => out.push(Unused {
                name: COVER,
                from,
                data,
            }),
        }
    }
    out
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
    let cached = recall(cache, &key).map(|copy| Data {
        copy_of: Some(original.clone()),
        ..copy
    });
    if let Some(copy) = cached.filter(held) {
        return Ok(Ok(copy));
    }
    let copy = match embedded(bytes()?) {
        Ok(copy) => copy,
        Err(e) => return Ok(Err(e)),
    };
    let label = describe(&copy);
    let copy = Data {
        copy_of: Some(original.clone()),
        ..Data::new(copy, label)
    };
    note(cache, &key, &copy);
    Ok(Ok(copy))
}

/// Remembers which image was made, but not its content.
fn note(cache: &Cache, key: &str, image: &Data) {
    cache.note(key, &note_of(image));
}

fn recall(cache: &Cache, key: &str) -> Option<Data> {
    parse_note(&cache.recall(key)?)
}

fn note_of(image: &Data) -> String {
    format!("{} {}", image.hash, image.label)
}

fn parse_note(text: &str) -> Option<Data> {
    let (hash, label) = text.split_once(' ')?;
    Some(Data {
        hash: ContentHash::parse(hash)?,
        label: label.to_owned(),
        copy_of: None,
        bytes: None,
    })
}

/// Sorts a file's pictures into its cover, which is the first one marked as
/// the front, and the others.
pub fn split(pictures: &[Picture]) -> (Option<Data>, Extra) {
    let first = pictures.iter().position(is_front);
    let mut cover = None;
    let mut others = Extra::new();
    for (i, picture) in pictures.iter().enumerate() {
        let data = described(picture.data());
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
        let value = Value::Data(described(picture(&item).data()));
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

/// An image without its content.
fn described(bytes: &[u8]) -> Data {
    Data {
        hash: Data::hash(bytes),
        label: describe(bytes),
        copy_of: None,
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
