# Jeeves

Jeeves is a command-line tool that keeps folders of media matching their
metadata, starting with music. What it knows about an album lives in a small
folder beside the files, so there is no database to keep in sync, and every
change is shown before it is made.

It is in early development. Try it on copies of files, not on a real library. See [DESIGN.md](DESIGN.md)
for how it is meant to work and the order it is being built in.

## Install

```sh
nix build github:belak/jeeves   # makes result/bin/jeeves
```

This includes `flac`, `kepubify`, `lame`, and `rsgain`, which Jeeves runs. Without Nix, build it with
`go build ./cmd/jeeves` and put those on `PATH`.

## Usage

```sh
jeeves init music     # make the current folder a library
jeeves import ~/rip   # find a rip on MusicBrainz and copy it in
jeeves edit ALBUM     # override fields in $EDITOR
jeeves status         # list albums that are out of date
jeeves fix            # make files match their metadata
jeeves update         # fetch metadata again
jeeves rm FILE        # remove a track

jeeves init --from ~/music   # make the current folder a synced library
jeeves sync                  # fill or update it from ~/music
```

`jeeves COMMAND --help` lists a command's flags.

`status`, `fix`, and `update` cover the current folder and everything below it, or
the folders they are given. Every command that changes files shows the changes
first and asks. `--dry-run` only shows them, and `--yes` makes them without
asking.

`import` uses the release that the rip's tags name. Without one it searches and
asks, unless `--metadata` gives a release's ID or URL. `--keep-tags` uses the
rip's own tags instead, and saves them as overrides. What MusicBrainz says is kept for a day, so
after correcting a release there, use `--refresh` to get the new version.

At its review, Enter or `y` imports, and `n` stops. Answer `e` to set overrides
before anything is copied, then check the new review. It also offers this if a
title is too long for a file name.

It takes FLAC, MP3, WAV, and AIFF files. FLACs are recompressed with `flac -8`, and
WAVs and AIFFs with integer samples are converted to FLAC. The result is decoded,
to check that the audio is exactly the same.

An album's cover is `cover.jpg` or `cover.png` in its folder, and every file
embeds a copy of up to 1024 pixels. `import` makes it from the largest of the rip's
cover file, images named like `folder.jpg`, the covers the files embed, and the
front cover in the [Cover Art Archive](https://coverartarchive.org). For an album
without a cover file, `update` chooses in the same way, and `fix` does so without
the Cover Art Archive. To choose a cover yourself, use `import --cover FILE`, or
replace an album's cover file and run `fix`. In Ghostty and Kitty, new covers are
shown before you approve them. Setting `art = "track"` under `[normalize]`, in
`library.toml` or an album's `overrides.toml`, keeps each file's own cover
instead.

Files get ReplayGain tags for the track and the album, with the same values as
`rsgain`. Measuring reads all of the audio, so the first `status` or `fix` of a
library takes a while. The results are cached. Setting `gain = "track"` under
`[normalize]` leaves out the album values.

Files also get a `JEEVES_ID` tag, which says which file of the library they are. With it, a
track whose audio you edited is a change to review, and not an error. An existing library
gets these tags from the next `fix`, and its synced libraries from the `sync` after that.
Neither encodes any audio again.

Libraries of books are newer, and can do less. `jeeves init books` makes one, and
`jeeves import FOLDER` adds the EPUBs and KEPUBs in a folder, as one book or as books of one series.
`jeeves import FILE` adds a single book.
It finds them on [Hardcover](https://hardcover.app), which needs a token of your own in
`HARDCOVER_TOKEN`. [Make one](https://hardcover.app/account/api) with only the scope `read:catalog`.
The ISBN, publisher, language, and translator stay as they are in the file. For a book that Hardcover
doesn't have, use `--keep-tags`, which needs no token.

If [wooster](https://forgejo.elwert.cloud/belak/wooster) is on `PATH`, every book goes through it
first. Without it, only EPUB 3s without DRM, Kobo's markup, or obfuscated fonts can be imported. It makes a clean EPUB 3 of a KEPUB, an EPUB 2, or a book with small mistakes, and the review
says what it fixed. If it can unlock books, `import` has it do so. Books that still have DRM
afterwards are refused.

To import a book from a connected Kobo, use its path there, since unlocking needs the Kobo's keys.
`wooster-unlock-kobo`, which is part of wooster, lists them:

```sh
wooster-unlock-kobo --list /Volumes/KOBOeReader   # paths, titles, and authors
jeeves import /Volumes/KOBOeReader/.kobo/kepub/ID
```

Importing more books of a series that is in the library adds them to it. `--to ITEM` names the series
yourself, which a book that Hardcover doesn't have needs:
`jeeves import --keep-tags --to "Terry Pratchett/Discworld" FOLDER`.

A synced library is a copy of another library, for a device such as an iPod.
`init --from` copies the kind and the name templates of the other one. Set `convert`
in its `library.toml` to get MP3s, from `mp3-v0` (best) to `mp3-v9` (smallest). This
needs `lame`. Albums with surround sound, which MP3s can't hold, or with sample rates
that `lame` doesn't take, below 8 or above 192 kHz, are skipped with an error. Start with
an empty folder, since a mirror that turnip made can't be taken over.

With `convert`, embedded covers are scaled down to 500 pixels. `cover_size` under
`[sync]` sets another size, and also works without `convert`, where covers otherwise stay
as they are. Covers are never scaled up, so a large value keeps their size.
`cover_file = true` also writes a `cover.jpg` for each album, a baseline JPEG of at most
`cover_size` pixels, or 500 if that isn't set.

`sync` adds the albums that the synced library doesn't have, with the tags and covers
that `fix` would give them, and updates the ones it has. Only new audio or another
`convert` makes it copy or convert a file again. `include` and `exclude` under `[sync]`
list the folders to sync, for a device that can't hold everything. `--from DIR` reads the
library from another place once.

It never changes the library it reads, and never replaces files that it didn't make. Tags
that were changed in a copy are written again. A copy whose audio was edited is replaced if
it still has its `JEEVES_ID` tag, and is otherwise an error, since it could be a file of
yours. An album that is gone from the library is removed, after
the review has named it. It is kept if it could still be there, as an album with an error
or in a folder that can't be read. If more than half of the albums would be removed,
`--yes` isn't enough, and `sync` asks. Your own files stay in the folder that they are in,
also when the album moves to another one.

A crash or a pulled cable loses nothing that can't be made again: the next `sync` finishes
the job, which can mean converting an album twice.

SD cards and players with FAT32 or exFAT work too. The review says about how much space is
needed and how much is free. If the disk gets full or is unplugged, `sync` stops, albums
that are finished stay, and the next `sync` does the rest.

`status` lists what `sync` would change, for which it needs the other library too.

A synced library can be the source of others, so that albums are only converted once:

```sh
cd /Volumes/IPOD/Music
jeeves init --from ~/music-mp3
jeeves sync
```

Sync `~/music-mp3` first, since only that one is read, and not the library that it is from.

Books can be synced to an e-reader in the same way. For a Kobo, set `convert = "kepub"`, which makes
KEPUBs with [kepubify](https://pgaskin.net/kepubify/). Without it they are copied as EPUBs.

`sync` builds a library, and doesn't keep track of what you read. Files of the reader, such as
KOReader's `.sdr` folders, are never changed, but a book that is renamed or updated on the device can
lose its position and highlights. So settle its metadata before you start reading.

## Known issues

These are rare, and not worth fixing until someone runs into them.

- Some MP3 data is removed without being named in the review, such as play counts and
  ratings (`POPM`), `PRIV`, and `GEOB`. The Go wrapper for TagLib doesn't report it, so
  showing it needs a patch there.
- A cover with the right image but the wrong image type, or one in a FLAC comment instead of
  a picture block, isn't corrected. Some players may not show it.
- A FLAC whose only picture is an icon without dimensions can't be imported if there is no
  cover to replace it. `flac` refuses it, which only shows after the review.
- A WAV or AIFF with more than 16 MiB of tags can't be imported, since `flac` refuses it.
  This is usually a very large picture.
- Albums named like `CON` or `NUL` get folders that Windows can't open.

## Development

The Nix dev shell has every tool needed to build and test:

```sh
nix develop
just build   # makes tmp/jeeves
just test-unit
just test    # includes the subprocess tests
just test -short ./...    # the same, with fewer cases
just check   # formatting, lint, and tests
```

The tests in `e2e` launch the Go test executable in CLI mode on generated
media. Run them with `just test ./e2e` or `go test -tags testhooks ./e2e`.
They use local servers for MusicBrainz, the Cover Art Archive, and Hardcover.

With `-short`, the randomized test runs fewer seeds, the music and books
tests skip some cases, and the tests in `e2e` don't wait for the disk to empty its cache.
Run the full suite before committing.

## License

MIT, see [LICENSE](LICENSE).
