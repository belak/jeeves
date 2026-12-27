# Rewriting Jeeves in Go

Or: The Butler Did It, Again

Start here if you are picking this up in a new session. Jeeves works in Rust, tagged
`rust-mvp`, but nobody uses it yet. It is being written again in Go, mainly for faster
builds, and to be simpler where the first version was careful about things that can be
made again anyway. Books come next, so keeping music out of core matters more than
matching the old code. Delete this file when the last step is done.

[DESIGN.md](../DESIGN.md) is the spec. If it and the Rust code disagree, DESIGN.md wins,
since it was trimmed for this. If DESIGN.md seems wrong or more complicated than the use
needs, ask.

## How it is used

The archive is FLAC. All of it is converted to an MP3 library for everyday listening, and
a part of that is copied to MP3 players. So `sync` from a synced library, and choosing what
to sync, both matter. Each `sync` is still only from one library into another: filling a
player doesn't check that the MP3 library is up to date with the archive.

## Steps

Do one at a time, on the local branch `belak/go-rewrite`, and go on to the next without
waiting. Only stop for design decisions that need Kaleb. Port the tests of a step before
its code, and tick it here with anything the next session has to know.

- [x] **1. Compare.** Items, config, lockfile, overrides, templates, and the review
  screen. Read FLAC and EPUB. Done when `fix --dry-run ITEM` works for an album and a
  book, and a test shows that core imports neither kind. Tests: `compare`.
  - Nothing measures ReplayGain yet, so `keepMeasured` in core takes what files hold as
    right. It goes away in step 4. Embedded pictures aren't read or shown, so until then
    `fix` must leave them alone.
  - Left for step 2: MP3s, FLACs without an MD5, the letter case of shared parent folders,
    and listing what an ID3v2 tag in front of a FLAC holds, which only shows its size now.
  - TagLib leaves out empty tags and cuts values at a NUL, so the FLAC reader compares its
    result with the raw comments. The channel mask is skipped there, so writing has to
    keep it.
- [x] **2. `init`, `status`, `fix`.** MP3 tags, safe writes, renames, crash recovery.
  Done when a second `fix` changes nothing, and killing it anywhere loses nothing.
  Tests: `fix`, `status`.
  - Embedded pictures are kept as they are, and not shown, until step 4.
  - MP3s with anything between the tags and the first frame are refused, as in turnip. So
    are damaged ID3v2 tags, including the wrong frame sizes that old iTunes versions wrote.
  - TagLib can't read an ID3v2.3 tag with an extended header. Its values are listed as
    lost, and those of the lockfile are written.
  - A read-only parent folder leaves an item interrupted until that is solved. Rewritten
    files lose extended attributes, their owner, and hard links.
  - `status` tests about synced libraries are left for step 5.
- [x] **3. `import`, `edit`, `update`, `rm`.** MusicBrainz, with a local fake server in
  tests. Done when a rip becomes a settled item. Tests: `import`, `edit`, `review`.
  - Not tried against the real MusicBrainz yet.
  - Left for step 4: covers, `--cover`, the Cover Art Archive (also in `update`),
    compressing, WAV and AIFF, measuring ReplayGain, and the four `review` tests about
    covers and measuring. Errors about covers that an override could solve have to be a
    `core.OverridableError`, so that the editor is offered.
  - `tomledit` counts lines wrong after a `'''` string, so it only removes overrides.
- [ ] **4. Covers, loudness, conversion.** Done when `.git/jeeves-turnip-compare` shows no
  difference that DESIGN.md doesn't list. Tests: `covers`, `coverart`, `gain`,
  `recompress`, `convert`, `preview`.
  - Replace the ID3v2 reader in `internal/kinds/music/id3.go` with `bogem/id3v2`, and
    let TagLib handle pictures if its Go wrapper keeps them intact. A tag that
    `bogem/id3v2` can't read, such as any ID3v2.2 one, is shown as "other ID3v2 data that
    can't be listed". It skips some damaged frames without an error, so those can be lost
    without being shown. Kaleb accepted that for having less code. Change DESIGN.md's
    library table and its rule about showing every lost value in the same commit.
- [ ] **5. `sync`.** Fill, update, `include` and `exclude`, then from another synced
  library, then devices. Done when a random
  series of changes gives the same library as a new sync. Tests: `sync`, `fill`, `mp3`,
  `sync_covers`, `keep`, `moves`, `chain`, `devices`, `random`. Most of `lost` and
  `losses`, and a good part of `chain`, test what was cut.
- [ ] **6. Clean up.** Remove the Rust code, update README.md, and remove Rust from
  `flake.nix`.

Ask before changing `flake.nix`, and before any CI change. `just check` runs the
formatters, the linter, and the tests.

## Tests

The Rust tests in `tests/` run the program from outside. Use them as a list of cases, not
as something to match word for word: port what DESIGN.md still asks for, and drop the rest.
Say in the commit which cases were dropped. Go tests should also run the built program
from outside where they can, so that the code below can change freely.

Changing the servers' addresses, and causing crashes and disk errors, goes behind the
`testhooks` build tag. Tests must refuse a program without it, since it would reach the
real MusicBrainz.

## What was tried

Each library in DESIGN.md was tried on generated files on macOS. The code is in
`.git/jeeves-go-spikes`, which is only on the machine it was made on. It is throwaway, but
two parts are worth reading: `gj`, which finds unknown fields in every branch of a
template, and `strip`, which cuts an MP3 down to its audio before writing tags.

- Loudness from `rsgain` was the same as in the Rust version for five FLACs from 16 to 32
  bits. It takes about half a second for a track of 4 minutes and uses one core, so measure
  several albums at once.
- `flac | lame` gave the same MP3 audio as the Rust version, byte for byte, at 16, 24, and
  32 bits.
- `flac` writes raw samples only at 8, 16, 24, and 32 bits. Use WAV between programs, which
  works for any depth.
- TagLib takes about 0.2 seconds the first time it runs on a machine, and keeps the
  compiled result in the temporary folder.
- TagLib names MusicBrainz IDs in MP3s in capitals, as in `MUSICBRAINZ ALBUM ID`. The Rust
  version wrote `MusicBrainz Album Id`.
- Go's JPEG encoder always halves the color resolution.
- gonja's own tree walker stops at `if`, so the check for unknown fields has to walk the
  nodes itself.

Not tried yet: running on Linux, FAT and exFAT, and `flac --warnings-as-errors` on WAVs
that are fine but have unusual chunks. If that refuses real files, compare the length in
the header with the result instead.

## Working on it

- One session leads: it plans a step, hands parts to a subagent with a cheaper model, has
  another one review the result against DESIGN.md, and reports. Give moving and deleting
  files a full review.
- Use the standard library, well-supported libraries, or common programs instead of
  writing our own, even if a rare edge case is then an error or isn't handled. It is less
  code to maintain, and security fixes come for free. Ask Kaleb before writing a parser
  for a file format.
- Never push. Commit each finished step to the local branch without asking.
- Don't make disk images on this Mac, and don't touch a real library or the host `freya`.
- Generate test media. Turnip (`~/Code/turnip`) is written in Go and has working code for
  MusicBrainz, file names, and renames that is worth reading first.
