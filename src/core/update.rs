//! Refreshes an item's lockfile from its metadata source.

use std::path::Path;
use std::time::Duration;

use super::cache::Cache;
use super::config::{Lock, NO_METADATA, Overrides, Texts};
use super::diff::Change;
use super::edit::remove_field;
use super::import::today;
use super::plan::{Plan, ask, load, normalize, others, plan_with, resolve};
use super::spool::Spool;
use super::{
    Error, FileKey, InputFile, Item, Library, Previews, Result, Source, Value,
};

/// How far a file's length may be from what its entry says.
const TOLERANCE: Duration = Duration::from_secs(3);

/// New metadata for an item, for review.
pub struct Update {
    /// Makes the files match, and saves the new metadata. `None` if there is
    /// nothing new.
    pub plan: Option<Plan>,
    /// Changes that an override hides.
    pub masked: Vec<Masked>,
    /// Files whose length differs from the entry's, after switching to
    /// another one.
    pub lengths: Vec<Length>,
    /// What went wrong, besides the plan's own warnings.
    pub warnings: Vec<String>,
}

/// A change in the metadata source to a field that is overridden.
pub struct Masked {
    /// `None` when the override is for the whole item.
    pub file: Option<FileKey>,
    pub field: &'static str,
    /// The new values, one for each file unless they are the same.
    pub source: Vec<Option<Value>>,
    /// Whether the override now says the same, and is removed.
    pub removed: bool,
}

/// A file whose length isn't what its entry says.
#[derive(Clone)]
pub struct Length {
    pub key: FileKey,
    pub file: Duration,
    pub entry: Duration,
}

/// Works out what fetching an item's metadata again changes, or switching it
/// to the entry `id`. Downloads are kept in `spool`.
pub fn update(
    library: &Library,
    source: &dyn Source,
    cache: &Cache,
    spool: &mut Spool,
    previews: &mut Previews,
    item: &Path,
    id: Option<&str>,
) -> Result<Update> {
    let before = load(library, item)?;
    let schema = library.kind.schema();
    let root = &library.root;
    let old = Lock::parse(root, item, &before.lock, schema)?;
    let text = before.overrides.as_deref();
    let overrides = Overrides::parse(root, &old, text, schema)?;
    let id = id.unwrap_or(&old.metadata);
    let mut update = Update {
        plan: None,
        masked: Vec::new(),
        lengths: Vec::new(),
        warnings: Vec::new(),
    };
    if id == NO_METADATA {
        return Ok(update);
    }

    let entry = source.fetch(id)?;
    let mut new = old.clone();
    new.metadata.clone_from(&entry.id);
    new.item.fields.clone_from(&entry.fields);
    new.ids.clear();
    let parts = assign(library, source, &old, &overrides, &entry.parts)?;
    let mut unmatched = Vec::new();
    for (file, part) in new.item.files.iter_mut().zip(&parts) {
        let Some(part) = part.map(|i| &entry.parts[i]) else {
            unmatched.push(file.name.clone().into());
            continue;
        };
        file.fields.clone_from(&part.fields);
        new.ids.insert(file.key.clone(), part.id.clone());
    }
    if !unmatched.is_empty() {
        let files = unmatched;
        let id = entry.id;
        let error = Error::Unmatched { id, files };
        return Err(Error::invalid(item, error));
    }
    let mut offers = ask(
        library,
        source,
        &new.metadata,
        &others(library, &old)?,
        false,
        &overrides,
        &mut update.warnings,
    );
    let mut kept = None;
    if let Some(found) = &offers {
        let all = found.iter().map(|offer| spool.keep(offer));
        match all.collect::<Result<Vec<_>>>() {
            Ok(all) => kept = Some(all),
            Err(e) => {
                let problem = format!("can't store a download: {e}");
                update.warnings.push(problem);
                offers = None;
            }
        }
    }
    if offers.is_none() {
        let advice = "run `jeeves update` again to retry the download";
        update.warnings.push(advice.into());
    }
    let offers = offers.as_deref();
    if (&new.metadata, &new.item, &new.ids)
        == (&old.metadata, &old.item, &old.ids)
    {
        if offers.is_none_or(<[_]>::is_empty) {
            return Ok(update);
        }
        let after = before.clone();
        let mut plan = plan_with(library, cache, item, before, after, offers)?;
        // Without a file to add, there is still nothing new.
        let adds = |change: &Change| matches!(change, Change::File { .. });
        if plan.changes.iter().any(adds) {
            plan.offers = kept;
            plan.preview(library, previews);
            plan.forget_content();
            update.plan = Some(plan);
        } else {
            update.warnings.extend(plan.warnings);
        }
        return Ok(update);
    }
    new.fetched = Some(today());

    let mut text = before.overrides.clone();
    update.masked = masked(library, &old.item, &new.item, &overrides)?;
    for change in update.masked.iter().filter(|m| m.removed) {
        text = text
            .map(|t| remove_field(&t, change.file.as_ref(), change.field))
            .transpose()
            .map_err(|e| Error::invalid(item, e))?;
    }
    let after = Texts {
        lock: new.to_text(schema),
        overrides: text,
    };
    let mut plan = plan_with(library, cache, item, before, after, offers)?;
    if new.metadata != old.metadata {
        let files = new.item.files.iter().zip(&plan.files).zip(&parts);
        update.lengths = compare_lengths(files.map(|((file, found), part)| {
            let expected = part.and_then(|i| entry.parts[i].length);
            let hashed = || library.kind.hash(&found.path).ok();
            let length = found.length.or_else(|| hashed()?.length);
            (&file.key, length, expected)
        }));
    }
    plan.offers = kept;
    plan.preview(library, previews);
    plan.forget_content();
    update.plan = Some(plan);
    Ok(update)
}

/// Finds the part each file is: the one it was before, or else whichever the
/// kind says.
fn assign(
    library: &Library,
    source: &dyn Source,
    old: &Lock,
    overrides: &Overrides,
    parts: &[super::Part],
) -> Result<Vec<Option<usize>>> {
    let mut out: Vec<_> = old
        .item
        .files
        .iter()
        .map(|file| {
            let id = old.ids.get(&file.key)?;
            parts.iter().position(|part| part.id == *id)
        })
        .collect();

    // What the metadata source said comes first, since an override can
    // renumber a file.
    let resolved = resolve(library, old.item.clone(), overrides)?;
    let (mut files, mut wanted) = (Vec::new(), Vec::new());
    for (i, file) in old.item.files.iter().enumerate() {
        if out[i].is_some() {
            continue;
        }
        let mut fields = resolved.fields.clone();
        fields.extend(resolved.files[i].fields.clone());
        fields.extend(old.item.fields.clone());
        fields.extend(file.fields.clone());
        wanted.push(i);
        files.push(InputFile {
            name: file.name.clone().into(),
            fields,
            length: None,
        });
    }
    let free: Vec<_> = (0..parts.len())
        .filter(|i| !out.contains(&Some(*i)))
        .collect();
    let free_parts: Vec<_> = free.iter().map(|i| parts[*i].clone()).collect();
    let assigned = source.assign(&files, &free_parts);
    for (file, part) in wanted.into_iter().zip(assigned) {
        out[file] = part.map(|part| free[part]);
    }
    Ok(out)
}

/// Finds the changes that overrides hide, after the tidy-up rules, since that
/// is what overrides replace.
fn masked(
    library: &Library,
    old: &Item,
    new: &Item,
    overrides: &Overrides,
) -> Result<Vec<Masked>> {
    let old = normalize(library, old.clone(), overrides)?;
    let new = normalize(library, new.clone(), overrides)?;
    let mut out = Vec::new();
    let mut check = |file: Option<&FileKey>, name: &str, own: &Value| {
        let values = |item: &Item| -> Vec<Option<Value>> {
            let files = item.files.iter();
            files
                .filter(|f| file.is_none_or(|key| f.key == *key))
                .map(|f| item.value(f, name).cloned())
                .collect()
        };
        let mut source = values(&new);
        let Some(def) = library.kind.schema().field(name) else {
            return;
        };
        if values(&old) == source {
            return;
        }
        let own = Some(own).filter(|v| !v.is_empty());
        // Without the override for the file, the item's would apply.
        let covered = file.is_some() && overrides.item.contains_key(name);
        let removed = !covered && source.iter().all(|v| v.as_ref() == own);
        source.dedup();
        out.push(Masked {
            file: file.cloned(),
            field: def.name,
            source,
            removed,
        });
    };
    for (name, value) in &overrides.item {
        check(None, name, value);
    }
    for (key, fields) in &overrides.files {
        for (name, value) in fields {
            check(Some(key), name, value);
        }
    }
    Ok(out)
}

/// The files whose length is off, from each one's key, own length, and the
/// length its entry says.
pub fn compare_lengths<'a>(
    files: impl Iterator<Item = (&'a FileKey, Option<Duration>, Option<Duration>)>,
) -> Vec<Length> {
    files
        .filter_map(|(key, file, entry)| {
            let (file, entry) = (file?, entry?);
            (file.abs_diff(entry) > TOLERANCE).then(|| Length {
                key: key.clone(),
                file,
                entry,
            })
        })
        .collect()
}
