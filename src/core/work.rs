//! Slow work on several files at once.

use std::io::{IsTerminal, Write, stderr};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::mpsc;
use std::thread;

use super::{Result, printable};

/// Does `count` jobs on as many threads as there are cores, and returns the
/// results in order. If some fail, the error is that of the first one. `what`
/// tells the user what is taking so long.
pub fn in_parallel<T: Send>(
    what: &str,
    count: usize,
    job: impl Fn(usize) -> Result<T> + Sync,
) -> Result<Vec<T>> {
    let cores = thread::available_parallelism().map_or(1, usize::from);
    let mut results: Vec<_> = (0..count).map(|_| None).collect();
    let (next, failed) = (AtomicUsize::new(0), AtomicBool::new(false));
    let (sender, receiver) = mpsc::channel();
    let progress = Progress::new(what, count);
    thread::scope(|scope| {
        for _ in 0..cores.min(count) {
            let sender = sender.clone();
            let (next, failed, job) = (&next, &failed, &job);
            scope.spawn(move || {
                while !failed.load(Ordering::Relaxed) {
                    let i = next.fetch_add(1, Ordering::Relaxed);
                    if i >= count {
                        break;
                    }
                    let result = job(i);
                    if result.is_err() {
                        failed.store(true, Ordering::Relaxed);
                    }
                    let _ = sender.send((i, result));
                }
            });
        }
        drop(sender);
        for (done, (i, result)) in receiver.iter().enumerate() {
            progress.show(done + 1);
            results[i] = Some(result);
        }
    });
    // Jobs start in order, so every one before a failed one has a result.
    results.into_iter().flatten().collect()
}

/// A line on stderr that is replaced as work gets done, and then removed. Only
/// a terminal that can do so gets it.
struct Progress<'a> {
    what: &'a str,
    count: usize,
    shown: bool,
}

impl<'a> Progress<'a> {
    fn new(what: &'a str, count: usize) -> Self {
        let term = std::env::var_os("TERM");
        let shown = count > 0
            && stderr().is_terminal()
            && term.is_some_and(|term| !term.is_empty() && term != "dumb");
        let progress = Progress { what, count, shown };
        progress.show(0);
        progress
    }

    fn show(&self, done: usize) {
        if self.shown {
            let (what, count) = (printable(self.what), self.count);
            // Without wrapping, a long line stays one that can be replaced.
            let _ = write!(
                stderr(),
                "\r\x1b[?7l{done} of {count}: {what}\x1b[K\x1b[?7h"
            );
        }
    }
}

impl Drop for Progress<'_> {
    fn drop(&mut self) {
        if self.shown {
            let _ = write!(stderr(), "\r\x1b[K");
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::core::Error;

    #[test]
    fn results_are_in_order() {
        let got = in_parallel("test", 100, |i| Ok(i * 2)).unwrap();
        assert_eq!(got, (0..100).map(|i| i * 2).collect::<Vec<_>>());
        assert!(in_parallel("test", 0, |_| Ok(())).unwrap().is_empty());
    }

    #[test]
    fn the_first_error_is_returned() {
        for _ in 0..50 {
            let got = in_parallel("test", 100, |i| match i {
                0..20 => Ok(()),
                _ => Err(Error::Other(i.to_string())),
            });
            assert_eq!(got.unwrap_err().to_string(), "20");
        }
    }
}
