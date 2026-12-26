//! Slow work on several files at once.

use std::cell::Cell;
use std::collections::VecDeque;
use std::io::{IsTerminal, Write, stderr};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Condvar, Mutex, MutexGuard, PoisonError, mpsc};
use std::thread;

use super::{Result, printable};

thread_local! {
    /// Whether this thread does one of several jobs.
    static WORKING: Cell<bool> = const { Cell::new(false) };
}

/// Does `count` jobs on as many threads as there are cores, and returns the
/// results in order. If some fail, the error is that of the first one. `what`
/// tells the user what is taking so long. A job that uses this itself does its own
/// jobs one by one, since the other threads are busy too.
pub fn in_parallel<T: Send>(
    what: &str,
    count: usize,
    job: impl Fn(usize) -> Result<T> + Sync,
) -> Result<Vec<T>> {
    if WORKING.get() {
        return (0..count).map(job).collect();
    }
    let cores = thread::available_parallelism().map_or(1, usize::from);
    let mut results: Vec<_> = (0..count).map(|_| None).collect();
    let (next, failed) = (AtomicUsize::new(0), AtomicBool::new(false));
    let (sender, receiver) = mpsc::channel();
    let progress = Progress::new(what, count);
    if count == 1 {
        return Ok(vec![job(0)?]);
    }
    thread::scope(|scope| {
        for _ in 0..cores.min(count) {
            let sender = sender.clone();
            let (next, failed, job) = (&next, &failed, &job);
            scope.spawn(move || {
                WORKING.set(true);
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

/// Does jobs that can each return more, on as many threads as there are cores.
/// Those go before the ones that haven't started, so that what was begun gets
/// finished first. `count` is how much there is to do for the user, and a job
/// says how much of that it did by calling its second argument. Jobs handle
/// their own errors, so that one doesn't stop the others. One of `jobs` only
/// starts once `may_start` returns true, which is asked again after each step.
pub fn in_steps<J: Send>(
    what: &str,
    count: usize,
    jobs: Vec<J>,
    may_start: impl Fn(&J) -> bool + Sync,
    step: impl Fn(J, &(dyn Fn(usize) + Sync)) -> Vec<J> + Sync,
) {
    let cores = thread::available_parallelism().map_or(1, usize::from);
    let threads = cores.min(count.max(jobs.len()));
    let steps = Steps {
        queue: Mutex::new(Queue {
            begun: VecDeque::new(),
            waiting: jobs.into(),
            busy: 0,
        }),
        changed: Condvar::new(),
    };
    let progress = Progress::new(what, count);
    let done = Mutex::new(0);
    let done = |more| {
        let mut done = done.lock().unwrap_or_else(PoisonError::into_inner);
        *done += more;
        progress.show(*done);
    };
    thread::scope(|scope| {
        for _ in 0..threads {
            scope.spawn(|| {
                WORKING.set(true);
                while let Some(job) = steps.next(&may_start) {
                    // Counts as busy until dropped, even by a panic.
                    let _busy = Busy(&steps);
                    let more = step(job, &done);
                    steps.lock().begun.extend(more);
                }
            });
        }
    });
}

struct Steps<J> {
    queue: Mutex<Queue<J>>,
    changed: Condvar,
}

struct Queue<J> {
    begun: VecDeque<J>,
    waiting: VecDeque<J>,
    /// How many threads have a job, and so could add more.
    busy: usize,
}

impl<J> Steps<J> {
    fn lock(&self) -> MutexGuard<'_, Queue<J>> {
        self.queue.lock().unwrap_or_else(PoisonError::into_inner)
    }

    /// Waits for a job. Returns `None` once there can't be any more.
    fn next(&self, may_start: impl Fn(&J) -> bool) -> Option<J> {
        let mut queue = self.lock();
        loop {
            let mut job = queue.begun.pop_front();
            // With nothing under way, nothing would change by waiting.
            let is_idle = queue.busy == 0;
            if job.is_none()
                && let Some(next) = queue.waiting.front()
                && (may_start(next) || is_idle)
            {
                job = queue.waiting.pop_front();
            }
            if job.is_some() {
                queue.busy += 1;
                return job;
            }
            if is_idle {
                return None;
            }
            let woken = self.changed.wait(queue);
            queue = woken.unwrap_or_else(PoisonError::into_inner);
        }
    }
}

struct Busy<'a, J>(&'a Steps<J>);

impl<J> Drop for Busy<'_, J> {
    fn drop(&mut self) {
        self.0.lock().busy -= 1;
        self.0.changed.notify_all();
    }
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
    fn jobs_can_have_jobs() {
        let got = in_parallel("test", 20, |i| {
            in_parallel("test", 3, |j| Ok(i * j)).map(|all| all[2])
        });
        assert_eq!(got.unwrap(), (0..20).map(|i| i * 2).collect::<Vec<_>>());
    }

    #[test]
    fn steps_add_steps() {
        for count in [0, 1, 3, 100] {
            let (seen, total) = (Mutex::new(vec![]), AtomicUsize::new(0));
            let jobs = (0..count).map(|i| (i, None)).collect();
            let step = |(i, part), done: &(dyn Fn(usize) + Sync)| match part {
                None => (0..4).map(|part| (i, Some(part))).collect(),
                Some(part) => {
                    done(1);
                    total.fetch_add(1, Ordering::Relaxed);
                    seen.lock().unwrap().push((i, part));
                    vec![]
                }
            };
            in_steps("test", count * 4, jobs, |_| true, step);
            let mut seen = seen.into_inner().unwrap();
            seen.sort();
            let all = (0..count).flat_map(|i| (0..4).map(move |j| (i, j)));
            assert!(seen.into_iter().eq(all));
            assert_eq!(total.into_inner(), count * 4);
        }
    }

    #[test]
    fn jobs_wait_until_they_may_start() {
        let (running, done) = (AtomicUsize::new(0), AtomicUsize::new(0));
        let alone = |_: &usize| {
            let was = running.fetch_max(1, Ordering::Relaxed);
            was == 0
        };
        let step = |i, _: &(dyn Fn(usize) + Sync)| {
            assert_eq!(running.swap(0, Ordering::Relaxed), 1);
            done.fetch_add(i, Ordering::Relaxed);
            vec![]
        };
        in_steps("test", 50, (0..50).collect(), alone, step);
        assert_eq!(done.into_inner(), 49 * 25);
        // Nothing hangs if they never may.
        let step = |_, _: &(dyn Fn(usize) + Sync)| vec![];
        in_steps("test", 9, (0..9).collect(), |_| false, step);
    }

    #[test]
    fn a_panic_in_a_step_doesnt_hang() {
        let run = || {
            let step = |i, _: &(dyn Fn(usize) + Sync)| {
                assert_ne!(i, 7);
                vec![]
            };
            in_steps("test", 20, (0..20).collect(), |_| true, step);
        };
        assert!(std::panic::catch_unwind(run).is_err());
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
