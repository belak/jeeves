# Go rewrite review handoff

Address the five findings below. Keep the shared workflow centered on reading current state, computing desired state, reviewing the diff, and applying the approved changes. Core owns staging, approval, filesystem safety, and publication. Each kind owns its media validation, metadata behavior, and format-specific file production.

Use the project’s Nix dev shell for builds and tests. The baseline at `708b5c0` passed `nix develop -c just test`. A temporary end-to-end test reproduced finding 1. The reproduction steps below use helpers already in the repository.

Use a small test kind to prove that offline import and copy-only sync work through their normal entry points. A production EPUB writer, metadata provider, and e-reader conversion are outside this handoff. Preserve the existing music CLI behavior and account for libraries created before these changes.

## 1. Rebuild synced files when playback properties change

**P2 · Reproduced.** FLAC files with the same PCM samples can share a sample hash while playing at different rates. The music reader already exposes the playback properties in `FileData.Shape`. Sync uses the source hash and conversion preset to decide whether to remake a file. After a sample-rate change, it can take the retag path and reuse the old MP3 audio.

Give sync a persisted source fingerprint supplied by the kind. Music’s fingerprint needs to account for playback properties that affect the output. Check how the fingerprint is carried through archive sources, manifests for chained syncs, and revalidation after approval. Define how older manifests without a fingerprint acquire one. Keep existing lockfiles readable and preserve their file identity checks.

To reproduce using the helpers in [e2e/sync_test.go](e2e/sync_test.go) and [e2e/audio_test.go](e2e/audio_test.go):

1. Generate a 1.5-second `cd` fixture in a one-track `untagged` library and run `src.fix(".")`. Find the resulting `.flac` under `A/Name`.
2. Create `newSynced(t, src, "convert = \"mp3-v5\"")`, sync, and assert that `s.encoded()` returns `1`.
3. Replace the archive FLAC in place with `src.raw(name, long.data(0), 32_000)`. Assert that `src.hash(name)` is unchanged.
4. Sync again. The baseline reports `change tags of 1 file` and `s.encoded()` returns `0`. The fixed version should encode once and then settle. A tag-only edit should continue to reuse the existing MP3 audio.

Code references: [FLAC playback properties](internal/kinds/music/flac.go#L53), [sync decision](internal/core/synccompare.go#L199), [retag path](internal/core/syncapply.go#L602), [manifest representation](internal/core/manifest.go).

## 2. Allow offline import without a metadata provider

**P2.** `--keep-tags` still goes through `Library.Source()`. The `Source` interface combines local file validation and description with search, ID parsing, fetch, and part matching. `ReadInput` and `Unmatched` therefore require a kind to implement provider methods even when it only imports embedded metadata.

Give local input validation and description their own contract. Resolve the provider capability when import or update needs provider behavior. Keep staged-copy verification in the local path. Preserve music’s explicit metadata selection, tag-based identification, interactive matching, and `--keep-tags` behavior.

Acceptance: a kind with local read, write, content identity, validation, and description can complete `import --keep-tags` without implementing provider methods. An explicit metadata request for that kind reports the missing capability.

Code references: [Source](internal/core/source.go#L7), [ReadInput](internal/core/input.go#L58), [Unmatched](internal/core/import.go#L143), [CLI import](cmd/jeeves/import.go#L37), [Update](internal/core/update.go#L41).

## 3. Put import production order and review wording behind the kind

**P2.** `encodeFile` writes metadata before recompression and after format conversion. That order comes from the music codecs. The CLI also labels every format conversion `converted to FLAC`.

Let the kind describe the planned output and produce the staged file in the order its format requires. Keep the approved output name, read-back verification, source revalidation, and publication in the shared workflow. Use the kind’s output description in the review. Keep final encoding after approval and retain FLAC import behavior for both recompression and WAV/AIFF conversion.

Acceptance: existing music conversion and safety tests pass. A test kind can produce an output with a different extension and review description through the same import workflow, and the review uses the planned format.

Code references: [Converter](internal/core/kind.go#L110), [import copy and encoding](internal/core/import.go#L779), [staged-item verification](internal/core/import.go#L898), [CLI review text](cmd/jeeves/import.go#L298), [music conversion](internal/kinds/music/convert.go#L94).

## 4. Provide a shared copy-only sync path

**P2.** `init --from` and synced-library config require `Syncer` even when `convert` is empty. The resulting `Target` still exposes conversion checks, estimates, conversion, adaptation, embedded-content reads, and target-specific writing. A kind that needs ordinary copies should be able to reuse the shared sync loop with its regular media capabilities.

Provide a default copy path for kinds that can support sync’s content identity and verification checks. Request conversion and adaptation capabilities for targets that use them. Preserve sync’s treatment of local edits, foreign files, and stale plans. Keep capability errors explicit for a kind without the content identity needed to verify its copies.

Acceptance: a kind with stable content identity and regular read/write support can run `init --from`, `sync --dry-run`, and `sync --yes` without a codec target. Repeated sync settles and a managed source update reaches the copy. Existing music conversion, artwork, and chained-sync tests pass.

Code references: [Syncer and Target](internal/core/syncer.go#L5), [config and init gates](internal/core/synced.go#L92), [archive-to-target planning](internal/core/wanted.go#L49), [media production](internal/core/syncapply.go#L589).

## 5. Move ReplayGain measurement policy out of core

**P3.** `Completer` requires a measurement pass even for a kind that only needs folder-based enrichment. Core defines the measurement cache identity and carries measured values across import conversion. The decision that measurements remain valid for an output depends on the media and conversion.

Expose a completion hook that can use a cache. Let music own ReplayGain measurement, its cache keys, and whether it can reuse measurements after conversion. Preserve the use of cached values across tag edits and the ability to review measured fields before apply. Examine compatibility with existing cache entries. Cache loss should cost time and leave results correct.

Acceptance: a test kind can complete fields or choose a sidecar without a measurement method. The existing gain tests still pass, including cache reuse and the sample-rate case. Music import, fix, and sync continue to use the intended gain values.

Code references: [Completer](internal/core/kind.go#L44), [measurement cache](internal/core/measure.go), [import cache transfer](internal/core/import.go#L711), [music measurement and completion](internal/kinds/music/measure.go), [gain tests](internal/kinds/music/gain_test.go).

## Final verification

Run `nix develop -c just test` and report its result. Include focused coverage for the sample-rate regression and the local-import and copy-only-sync boundaries. State how older manifests are handled and note any on-disk changes that existing users will observe.
