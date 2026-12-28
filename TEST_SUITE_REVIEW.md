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

The `e2e` package has a normal run of each command, and what needs a real process: a few kills and signals, locks between processes, and terminal prompts. It doesn't repeat rules or edge cases that a package test can check. The full audio-format matrix runs in the music package and the template errors in the core package.

Sync, fixing, importing, editing, removing files, and finding items are tested through the exported API of the core package, with a small text kind in `notes_test.go`. After any change, a synced library has to hold what a new sync would give and what the user put there, and a second sync has to find nothing to do. Recovery tests copy the library at every crash point of one run and finish each copy. The randomized test in `random_test.go` makes changes along a chain of synced libraries, and stands in for a kill by putting back the copy from a random crash point. `JEEVES_SEED` runs one seed again, and `JEEVES_RANDOM=10m` runs new seeds for that long.

Tags, covers, ReplayGain, syncing to MP3, switching releases, and importing audio are tested in the music package, on real files and with the real programs, but without starting Jeeves. TagLib, `metaflac`, and `rsgain` check the results. `internal/audiotest` generates the audio for both.

## Other iteration improvements

- The lock-timeout test exercises the real filesystem lock with an immediate deadline. The usage matrix now runs in the CLI package, with a smaller test for executable exit codes.
- `just test -short ./...` takes about 10 seconds, against 13 for the full suite. Short runs try fewer random seeds, one case for each rule about failing programs, and skip the music format matrix and the 16 MB pictures.
- On macOS, most of the wait is for the disk to empty its own cache at each flush. Short runs use the plain `fsync` fallback through the existing failure hook. The full suite keeps the complete flush. Raising `-parallel` made no clear difference.
- The music tests run real programs, since mocks would hide changes in what those accept and print. Most runs take about 5 ms. Starting one makes every page of the test process slow to write to again, so the package keeps its heap small.
- Generated media is encoded once per run. Recovery sweeps whose setup runs Jeeves or other programs copy one pristine library for each attempt.
- Keep in-process tests that change the working directory, environment, or kind registry serial. Additional parallelism is most useful for independent cases with isolated state.
