use std::path::PathBuf;

use super::{Data, FileKey, Item, Schema, Scope, Value};

/// One difference between an item's current and desired state. `file` is
/// `None` when the change is to the whole item.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Change {
    Set {
        file: Option<FileKey>,
        field: &'static str,
        before: Option<Value>,
        after: Option<Value>,
    },
    /// Removes something the file holds that isn't in the schema.
    Drop {
        file: FileKey,
        name: String,
        value: Value,
    },
    /// Adds a file to the item's folder. `before` is only for an import, and is
    /// the input's file of that name, which isn't copied.
    File {
        name: String,
        before: Option<Data>,
        after: Option<Data>,
    },
    /// Renames a file within its folder, or moves the item's folder within
    /// the library.
    Rename {
        file: Option<FileKey>,
        from: PathBuf,
        to: PathBuf,
    },
}

/// Compares two states of an item, whose files are in the same order.
pub fn diff(schema: &Schema, current: &Item, desired: &Item) -> Vec<Change> {
    let mut shared = Vec::new();
    let mut per_file: Vec<Vec<Change>> = vec![Vec::new(); current.files.len()];

    for def in schema.fields.iter().filter(|def| def.in_files()) {
        let values: Vec<_> = current
            .files
            .iter()
            .zip(&desired.files)
            .map(|(before, after)| {
                (
                    current.value(before, def.name).cloned(),
                    desired.value(after, def.name).cloned(),
                )
            })
            .collect();

        let same = values.windows(2).all(|pair| pair[0] == pair[1]);
        if def.scope != Scope::File && same {
            if let Some((before, after)) = values.into_iter().next()
                && before != after
            {
                shared.push(Change::Set {
                    file: None,
                    field: def.name,
                    before,
                    after,
                });
            }
            continue;
        }
        for (i, (before, after)) in values.into_iter().enumerate() {
            if before != after {
                per_file[i].push(Change::Set {
                    file: Some(current.files[i].key.clone()),
                    field: def.name,
                    before,
                    after,
                });
            }
        }
    }

    if current.path != desired.path {
        shared.push(Change::Rename {
            file: None,
            from: current.path.clone(),
            to: desired.path.clone(),
        });
    }
    let files = current.files.iter().zip(&desired.files);
    for (changes, (before, after)) in per_file.iter_mut().zip(files) {
        let lost = before.extra.iter().filter(|e| !after.extra.contains(e));
        for (name, value) in lost {
            changes.push(Change::Drop {
                file: before.key.clone(),
                name: name.clone(),
                value: value.clone(),
            });
        }
        if before.name != after.name {
            changes.push(Change::Rename {
                file: Some(before.key.clone()),
                from: before.name.clone().into(),
                to: after.name.clone().into(),
            });
        }
    }

    shared.extend(per_file.into_iter().flatten());
    shared
}
