# Jeeves

Jeeves is a command-line tool that keeps folders of media matching their
metadata, starting with music. What it knows about an album lives in a small
folder beside the files, so there is no database to keep in sync, and every
change is shown before it is made.

It is in early development. Try it on copies of files, not on a real library. See [DESIGN.md](DESIGN.md)
for how it is meant to work and the order it is being built in.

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

`status`, `fix`, and `update` cover the current folder and everything below it, or
the folders they are given. Every command that changes files shows the changes
first and asks. `--dry-run` only shows them, and `--yes` makes them without
asking.

`import` uses the release that the rip's tags name. Without one it searches and
asks, unless `--metadata` gives a release's ID or URL. `--keep-tags` uses the
rip's own tags instead, and saves them as overrides.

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
`convert` makes it copy or convert a file again. Changes to the copies are undone, and
the review says so. It never changes the library it reads, and never replaces files that
it didn't make. `--from DIR` reads the library from another place once, and `--all` shows
all changes to albums that were synced before. Albums that lose something, such as an
edit or a track, come first in the review.

An album that moves to another folder in either library also moves in the synced one, with
your own files in its folder. One that is gone from the library is removed, after the
review has named it, but your own files stay. If it could still be there, as an album with
an error or in a folder that can't be read, it is kept with a warning. If more than half of
the albums would be removed, or have all of their tracks replaced, `sync --yes` stops and
changes nothing. Run it without `--yes` to answer the question yourself.

SD cards and players with FAT32 or exFAT work too. The review says about how much space is
needed and how much is free. If the disk gets full or is unplugged, `sync` stops, albums
that are finished stay, and the next `sync` does the rest. Files such as `.DS_Store` and
`Thumbs.db`, which systems create by themselves, don't keep a folder from being removed.

`status` lists what `sync` would change. If the other library isn't there, it only checks
whether the copies were edited or deleted.

A synced library can be the source of others, so that albums are only converted once:

```sh
cd /Volumes/IPOD/Music
jeeves init --from ~/music-mp3
jeeves sync
```

Sync `~/music-mp3` first, since only that one is read, and not the library that it is from.
If albums went missing in it by themselves, as on a failing disk, nothing can be synced from it
until `sync` there makes them again, or you tell it to forget them, which it asks without
`--yes`.

## Development

The Nix dev shell has every tool needed to build and test:

```sh
nix develop
cargo test
```

## License

MIT, see [LICENSE](LICENSE).
