//! Small copies of new images, for the review to draw.

use std::io::{self, IsTerminal};

use rustix::termios::tcgetwinsize;

use super::diff::Change;
use super::{ContentHash, Data, FileKey, Kind, NewFile, Value};

/// The most images that one command draws.
const MOST: usize = 6;
/// The most rows and columns that one takes.
const ROWS: u16 = 12;
const COLUMNS: u16 = 40;
/// How many columns to the right it starts.
pub(super) const INDENT: u16 = 4;

/// A small PNG of an image.
pub struct Thumbnail {
    pub png: Vec<u8>,
    pub width: u32,
    pub height: u32,
}

/// An image that a change adds.
pub struct Preview {
    /// The files that get it. Empty when it is for the whole item.
    pub(super) files: Vec<FileKey>,
    /// The field or file that it is.
    pub(super) name: String,
    pub(super) png: Vec<u8>,
    /// How tall to draw it.
    pub(super) rows: u16,
}

/// Makes the previews for one command, if its output can show any.
pub struct Previews {
    /// The rows and columns of the terminal.
    screen: Option<(u16, u16)>,
    left: usize,
    /// How many images weren't drawn because there were too many.
    pub undrawn: usize,
}

impl Previews {
    pub fn new() -> Self {
        Previews {
            screen: supported().then(size),
            left: MOST,
            undrawn: 0,
        }
    }

    /// Previews each new image of an item once, however many files get it. A
    /// problem with one only means that it isn't drawn.
    pub(super) fn of(
        &mut self,
        kind: &dyn Kind,
        changes: &[Change],
        new: &[NewFile],
    ) -> Vec<Preview> {
        let Some(screen) = self.screen else {
            return Vec::new();
        };
        struct Image<'a> {
            id: &'a ContentHash,
            files: Vec<FileKey>,
            name: &'a str,
            bytes: &'a [u8],
        }
        let added = new.iter().map(|f| (None, f.name.as_str(), &f.data));
        let set = changes.iter().filter_map(|change| match change {
            Change::Set {
                file,
                field,
                after: Some(Value::Data(data)),
                ..
            } => Some((file.as_ref(), *field, data)),
            _ => None,
        });
        let mut images: Vec<Image> = Vec::new();
        for (file, name, data) in added.chain(set) {
            let Data { hash, copy_of, .. } = data;
            let Some(bytes) = data.bytes.as_deref() else {
                continue;
            };
            let id = copy_of.as_ref().unwrap_or(hash);
            match images.iter_mut().find(|image| image.id == id) {
                Some(image) => {
                    if image.name == name {
                        image.files.extend(file.cloned());
                    }
                    // Whichever is quicker to decode.
                    if bytes.len() < image.bytes.len() {
                        image.bytes = bytes;
                    }
                }
                None => images.push(Image {
                    id,
                    files: file.cloned().into_iter().collect(),
                    name,
                    bytes,
                }),
            }
        }

        let mut out = Vec::new();
        for image in images {
            if self.left == 0 {
                self.undrawn += 1;
                continue;
            }
            let Some(small) = kind.thumbnail(image.bytes) else {
                continue;
            };
            let rows = rows(screen, small.width, small.height);
            if rows > 0 {
                self.left -= 1;
                out.push(Preview {
                    files: image.files,
                    name: image.name.to_owned(),
                    png: small.png,
                    rows,
                });
            }
        }
        out
    }
}

/// Whether stdout is a terminal that draws images sent with the Kitty graphics
/// protocol. This only goes by `TERM`, since programs started from such a
/// terminal, other terminals included, inherit its other variables.
fn supported() -> bool {
    let set = |name| std::env::var_os(name).is_some_and(|v| !v.is_empty());
    let term = std::env::var("TERM").unwrap_or_default();
    io::stdout().is_terminal()
        && matches!(term.as_str(), "xterm-ghostty" | "xterm-kitty")
        // These can be set up to keep the outer terminal's `TERM`.
        && !["TMUX", "STY", "ZELLIJ"].into_iter().any(set)
}

/// The rows and columns of the terminal.
fn size() -> (u16, u16) {
    match tcgetwinsize(io::stdout()) {
        Ok(size) if size.ws_row > 0 && size.ws_col > 0 => {
            (size.ws_row, size.ws_col)
        }
        _ => (24, 80),
    }
}

/// How many rows to draw an image in, or 0 if it can't be drawn sensibly. The
/// terminal works out the columns, which are about half as wide as a row is
/// tall.
fn rows(screen: (u16, u16), width: u32, height: u32) -> u16 {
    let columns = u64::from(screen.1.saturating_sub(INDENT).min(COLUMNS));
    let fit = columns * u64::from(height) / (2 * u64::from(width)).max(1);
    // Leaves room for the question and some of the text.
    let most = ROWS.min(screen.0 / 2);
    fit.min(most.into()) as u16
}

#[cfg(test)]
mod tests {
    use super::rows;

    #[test]
    fn images_fit_the_screen() {
        for (screen, (width, height), want) in [
            ((24, 80), (480, 480), 12),
            ((60, 200), (300, 480), 12),
            // As wide as it may be.
            ((24, 80), (480, 240), 10),
            ((24, 80), (480, 48), 2),
            ((24, 80), (480, 1), 0),
            ((24, 80), (1, 480), 12),
            ((10, 80), (480, 480), 5),
            // The indent takes some of the width.
            ((24, 44), (480, 240), 10),
            ((24, 43), (480, 240), 9),
            ((24, 10), (480, 480), 3),
            ((24, 4), (480, 480), 0),
            ((24, 3), (480, 480), 0),
            ((1, 80), (480, 480), 0),
        ] {
            let got = rows(screen, width, height);
            assert_eq!(got, want, "{screen:?} {width}x{height}");
        }
    }
}
