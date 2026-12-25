//! Runs the programs that encode audio.

use std::fs::File;
use std::io::{self, ErrorKind, Read, Seek, Write};
use std::process::{Child, ChildStdin, Command, ExitStatus, Stdio};
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Mutex, PoisonError};
use std::thread;
use std::time::{Duration, Instant};

use super::gain::other;
use crate::core::{Error, Result};

const POLL: Duration = Duration::from_millis(5);

/// The most time that counts between two polls. If it was longer, Jeeves or the
/// computer was suspended, and so was the program.
const MOST: Duration = Duration::from_secs(1);

/// How long a program can go on without taking any input.
const PATIENCE: Duration = Duration::from_secs(120);

/// The same for one that has all the input it will get, because it stopped
/// reading or there was an error.
const GRACE: Duration = Duration::from_secs(5);

/// The input of a running program.
pub struct Input<'a> {
    program: &'a str,
    pipe: ChildStdin,
    state: &'a State,
}

#[derive(Default)]
struct State {
    /// How many bytes the program took.
    taken: AtomicU64,
    /// Whether it is being waited for.
    writing: AtomicBool,
    /// Whether it stopped reading.
    closed: AtomicBool,
    /// Whether there won't be more input because of an error.
    failed: AtomicBool,
    /// Whether it was killed although it had no reason to end.
    hung: AtomicBool,
}

impl Input<'_> {
    pub fn write_all(&mut self, mut bytes: &[u8]) -> Result<()> {
        let state = self.state;
        state.writing.store(true, Ordering::Relaxed);
        while !bytes.is_empty() {
            match self.pipe.write(bytes) {
                Ok(size) => {
                    state.taken.fetch_add(size as u64, Ordering::Relaxed);
                    bytes = &bytes[size..];
                }
                Err(e) if e.kind() == ErrorKind::Interrupted => {}
                Err(e) if e.kind() == ErrorKind::BrokenPipe => {
                    state.closed.store(true, Ordering::Relaxed);
                    let program = self.program;
                    return Err(other(format!(
                        "`{program}` stopped before the end of the audio"
                    )));
                }
                Err(e) => return Err(other(e)),
            }
        }
        state.writing.store(false, Ordering::Relaxed);
        Ok(())
    }
}

/// Runs a program on what `write` gives it, and returns what it printed. One
/// that hangs is killed.
pub fn feed(
    program: &str,
    command: &mut Command,
    write: impl FnOnce(&mut Input) -> Result<()> + Send,
) -> Result<String> {
    feed_within(PATIENCE, program, command, write)
}

fn feed_within(
    patience: Duration,
    program: &str,
    command: &mut Command,
    write: impl FnOnce(&mut Input) -> Result<()> + Send,
) -> Result<String> {
    // Files, since a pipe that nobody reads could make the program wait.
    let mut out = tempfile::tempfile().map_err(other)?;
    let mut err = tempfile::tempfile().map_err(other)?;
    command
        .stdin(Stdio::piped())
        .stdout(out.try_clone().map_err(other)?)
        .stderr(err.try_clone().map_err(other)?);
    let mut child = {
        // On macOS, a program that starts while another one's pipe is made can
        // keep that open, so the other one would wait for it.
        static STARTING: Mutex<()> = Mutex::new(());
        let _one = STARTING.lock().unwrap_or_else(PoisonError::into_inner);
        command.spawn().map_err(|e| cannot_run(program, e))?
    };
    let pipe = child.stdin.take().expect("it is piped");
    let state = State::default();
    let (written, status) = thread::scope(|scope| {
        let state = &state;
        let writer = scope.spawn(move || {
            let mut input = Input {
                program,
                pipe,
                state,
            };
            let written = write(&mut input);
            state.failed.store(written.is_err(), Ordering::Relaxed);
            state.writing.store(true, Ordering::Relaxed);
            written
        });
        let status = wait(&mut child, state, patience);
        (writer.join().expect("writing doesn't panic"), status)
    });

    // An error of our own is why the program got too little. Otherwise, why it
    // stopped is more useful than that writing failed.
    if state.hung.load(Ordering::Relaxed) {
        return Err(other(format!("`{program}` hung, so it was stopped")));
    }
    if !state.closed.load(Ordering::Relaxed) {
        written?;
        let status = status.map_err(|e| cannot_run(program, e))?;
        status.map_or(Ok(()), |s| succeeded(program, s, &mut err))?;
    } else {
        if let Ok(Some(status)) = status {
            succeeded(program, status, &mut err)?;
        }
        written?;
    }
    printed(&mut out).map_err(other)
}

/// Waits for a program to end. Returns `None` if it had to be killed.
fn wait(
    child: &mut Child,
    state: &State,
    patience: Duration,
) -> io::Result<Option<ExitStatus>> {
    let (mut idle, mut taken) = (Duration::ZERO, 0);
    let mut polled = Instant::now();
    let result = loop {
        match child.try_wait() {
            Ok(None) => {}
            result => break result,
        }
        idle += polled.elapsed().min(MOST);
        polled = Instant::now();
        let now = state.taken.load(Ordering::Relaxed);
        // It has nothing to do while the next input is worked out.
        if now != taken || !state.writing.load(Ordering::Relaxed) {
            (idle, taken) = (Duration::ZERO, now);
        }
        let limit = match state.failed.load(Ordering::Relaxed) {
            true => GRACE.min(patience),
            false => patience,
        };
        if idle >= limit {
            let hung = !state.failed.load(Ordering::Relaxed);
            state.hung.store(hung, Ordering::Relaxed);
            break Ok(None);
        }
        thread::sleep(POLL);
    };
    if !matches!(result, Ok(Some(_))) {
        let _ = child.kill();
        let _ = child.wait();
    }
    result
}

pub fn cannot_run(program: &str, e: io::Error) -> Error {
    match e.kind() {
        ErrorKind::NotFound => other(format!("can't find `{program}` on PATH")),
        _ => other(format!("can't run `{program}`: {e}")),
    }
}

pub fn killed(program: &str, status: ExitStatus) -> Error {
    other(format!("`{program}` was stopped by a {status}"))
}

/// Fails with what the program said if it didn't work.
fn succeeded(program: &str, status: ExitStatus, err: &mut File) -> Result<()> {
    match status.code() {
        Some(0) => Ok(()),
        Some(_) => Err(failed(program, &printed(err).unwrap_or_default())),
        None => Err(killed(program, status)),
    }
}

pub fn failed(program: &str, problem: &str) -> Error {
    other(format!("`{program}` failed: {}", problem.trim()))
}

/// The start of what a program wrote to a file.
fn printed(file: &mut File) -> io::Result<String> {
    let mut bytes = Vec::new();
    file.rewind()?;
    file.take(4096).read_to_end(&mut bytes)?;
    Ok(String::from_utf8_lossy(&bytes).into_owned())
}

#[cfg(test)]
mod tests {
    use super::*;

    const SHORT: Duration = Duration::from_millis(200);

    fn run(
        patience: Duration,
        script: &str,
        write: impl FnOnce(&mut Input) -> Result<()> + Send,
    ) -> Result<String, String> {
        let mut sh = Command::new("sh");
        let sh = sh.args(["-c", script]);
        feed_within(patience, "it", sh, write).map_err(|e| e.to_string())
    }

    #[test]
    fn programs_that_hang_are_killed() {
        let hung = Err("`it` hung, so it was stopped".to_owned());
        let closed = Err("`it` stopped before the end of the audio".to_owned());
        let all = |input: &mut Input| input.write_all(&[0; 1 << 20]);
        assert_eq!(run(SHORT, "exec sleep 60", |_| Ok(())), hung);
        // Killing it is what ends the writing here.
        assert_eq!(run(SHORT, "exec sleep 60", all), hung);
        assert_eq!(run(SHORT, "cat > /dev/null; exec sleep 60", all), hung);
        // Long enough for it to start on a busy computer.
        assert_eq!(run(SHORT * 10, "exec 0<&-; exec sleep 60", all), closed);
    }

    #[test]
    fn slow_input_isnt_a_hang() {
        let slow = |input: &mut Input| {
            input.write_all(b"a")?;
            thread::sleep(SHORT * 8);
            input.write_all(b"b")
        };
        assert_eq!(run(SHORT * 5, "cat", slow).unwrap(), "ab");
    }

    #[test]
    fn the_first_problem_is_returned() {
        let bad = |_: &mut Input| Err(other("bad input"));
        assert_eq!(run(PATIENCE, "cat", bad), Err("bad input".into()));
        assert_eq!(run(PATIENCE, "exit 3", bad), Err("bad input".into()));
        let all = |input: &mut Input| input.write_all(&[0; 1 << 20]);
        let failed = Err("`it` failed: full".to_owned());
        assert_eq!(run(PATIENCE, "echo full >&2; exit 1", all), failed);
        assert!(
            run(PATIENCE, "kill -9 $$", all)
                .unwrap_err()
                .contains("by a signal")
        );
    }
}
