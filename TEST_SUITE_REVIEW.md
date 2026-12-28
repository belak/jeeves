# Test suite review

## What was measured

An uncached Nix dev-shell run at `f6b8f57` took about 80 seconds. The end-to-end package accounted for almost all of it. A comparison at `-parallel=6` took 96 seconds, and an exploratory run excluding the repeated crash, flush, and randomized sweeps took 39 seconds. These runs overlapped tests, so individual test durations are useful for locating expensive scenarios and cannot be added to estimate the total.

All 361 top-level end-to-end tests called `t.Parallel()`. The core suite took 5.50 seconds, including a 5.05-second test of the real lock timeout. With that test filtered out, the core suite took 0.53 seconds.

## Test harness

The old harness called `go build` in `TestMain` for a CLI with `testhooks`, and a second test built the regular CLI. In a temporary checkout, a focused test returned a cached pass after a CLI-only change that caused the same test to fail with `-count=1`. The focus filter excluded the separate source-walking test.

The end-to-end test executable now links the CLI entry point and runs it in subprocesses. Go tracks the CLI and embedded test fixtures as build inputs. Production-mode package tests exercise the regular hook and server implementations with test environment variables set.

## Where to put coverage

| Behavior | Boundary |
| --- | --- |
| Flag combinations and help | CLI parsing and in-process command execution |
| Names, overrides, review, and sync decisions | Core planning and application on a temp tree using a lightweight media kind |
| Codec and metadata round-trips | Music package with real media and independent read-back |
| Signals, terminal behavior, cross-process locks, and interrupted writes | Real subprocesses and on-disk state |

The end-to-end tests generally check user-visible outcomes. The full audio-format matrix runs in the music package and the template errors in the core package, with a few representative cases left end to end. The sync decision table is already a good small contract test.

Sync is tested through the exported API of the core package, with a small text kind in `notes_test.go`. After any change, a synced library has to hold what a new sync would give and what the user put there, and a second sync has to find nothing to do. Recovery tests copy the library at every crash point of one run and sync each copy again. The end-to-end sync tests keep real audio and pictures, processes that are really killed, locks between processes, and the command line.

Fixing, removing files, and finding items are tested the same way. A fixed library has to hold an exact set of files, a second fix has to find nothing to do, and a fix that is refused has to leave every file as it was. The end-to-end tests of these keep real audio, prompts in a terminal, two runs at once, a few real kills, and what the commands print.

Tags, covers, ReplayGain, and importing audio are tested in the music package, on real files and with the real programs, but without starting Jeeves. TagLib, `metaflac`, and `rsgain` check the results. The end-to-end tests of these keep real kills and signals, prompts and drawing in a terminal, and files that change during a run. `internal/audiotest` generates the audio for both.

## Other iteration improvements

- The lock-timeout test exercises the real filesystem lock with an immediate deadline. The usage matrix now runs in the CLI package, with a smaller test for executable exit codes.
- `just test -short ./...` takes about 17 seconds, against 43 seconds for the full suite. `just test ./internal/...` takes about 10 seconds. Recovery sweeps interrupt a command at every seventh point, and the randomized test runs one seed. Two checks that a sweep hits a narrow window are looser or skipped.
- On macOS, most of the wait is for the disk to empty its own cache at each flush. Short runs use the plain `fsync` fallback through the existing failure hook. The full suite keeps the complete flush. Raising `-parallel` made no clear difference.
- The music tests run real programs, since mocks would hide changes in what those accept and print. Most runs take about 5 ms. Starting one makes every page of the test process slow to write to again, so the package keeps its heap small.
- Generated media is encoded once per run. Recovery sweeps whose setup runs Jeeves or other programs copy one pristine library for each attempt.
- Keep in-process tests that change the working directory, environment, or kind registry serial. Additional parallelism is most useful for independent cases with isolated state.
