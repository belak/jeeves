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

The end-to-end tests generally check user-visible outcomes. Some use a subprocess for behavior that can be asserted closer to the implementation. The CLI usage matrix and the full audio-format matrix are candidates. The sync decision table is already a good small contract test. A test that requires two internal tag tables to share an ordering also couples their representations. Compare membership if field coverage is the intended assertion.

## Other iteration improvements

- The lock-timeout test exercises the real filesystem lock with an immediate deadline. The usage matrix now runs in the CLI package, with a smaller test for executable exit codes.
- Consider `testing.Short()` for exhaustive recovery and randomized sweeps while keeping representative failures in routine coverage. Keep the complete sweeps available through the standard full run.
- Build pristine media fixtures once for repeated recovery cases and copy them for individual attempts. The sync crash tests already use this approach. An experiment replacing a fixture-only `metaflac` invocation with a hash of the exact input samples took one focused run from 5.14 seconds to 4.83 seconds.
- Keep in-process tests that change the working directory, environment, or kind registry serial. Additional parallelism is most useful for independent cases with isolated state.
