//! Holds downloads until they are approved, since a run on a whole library
//! has too many to keep in memory.

use std::fs::File;
use std::os::unix::fs::FileExt;
use std::rc::Rc;

use super::{Data, Error, Offer, Result};

/// A temporary file without a name, so that nothing is left behind. It is
/// made when it is first needed.
#[derive(Default)]
pub struct Spool {
    file: Option<Rc<File>>,
    end: u64,
}

/// An offered file whose content is in a spool.
pub(super) struct Spooled {
    from: String,
    /// Without its content.
    data: Data,
    spool: Rc<File>,
    start: u64,
    size: usize,
}

impl Spool {
    pub(super) fn keep(&mut self, offer: &Offer) -> Result<Spooled> {
        let bytes = offer.data.bytes.as_deref().unwrap_or_default();
        let failed = |e| Error::io(&std::env::temp_dir(), e);
        let spool = match &self.file {
            Some(file) => file,
            None => {
                let file = tempfile::tempfile().map_err(failed)?;
                self.file.insert(Rc::new(file))
            }
        };
        spool.write_all_at(bytes, self.end).map_err(failed)?;
        let start = self.end;
        self.end += bytes.len() as u64;
        Ok(Spooled {
            from: offer.from.clone(),
            data: Data {
                bytes: None,
                ..offer.data.clone()
            },
            spool: spool.clone(),
            start,
            size: bytes.len(),
        })
    }
}

impl Spooled {
    /// The file as it was offered.
    pub fn load(&self) -> Result<Offer> {
        let mut bytes = vec![0; self.size];
        let read = self.spool.read_exact_at(&mut bytes, self.start);
        read.map_err(|e| Error::io(&std::env::temp_dir(), e))?;
        let data = Data::new(bytes, self.data.label.clone());
        if data != self.data {
            return Err(Error::Other(
                "a download didn't read back as written".into(),
            ));
        }
        Ok(Offer {
            from: self.from.clone(),
            data,
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn content_reads_back() {
        let offer = |text: &str| Offer {
            from: text.into(),
            data: Data::new(text.into(), format!("label {text}")),
        };
        let mut spool = Spool::default();
        let offers = ["one", "", "three"].map(offer);
        let kept: Vec<_> =
            offers.iter().map(|o| spool.keep(o).unwrap()).collect();
        for (offer, kept) in offers.iter().zip(&kept) {
            let loaded = kept.load().unwrap();
            assert_eq!(loaded.from, offer.from);
            assert_eq!(loaded.data.label, offer.data.label);
            assert_eq!(loaded.data.bytes, offer.data.bytes);
        }
    }
}
