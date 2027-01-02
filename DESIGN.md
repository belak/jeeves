# Jeeves design

Jeeves is a command-line tool that keeps folders of media matching their
metadata. It imports music, books, and eventually video into a tidy archive,
and builds smaller converted copies for players and e-readers.

Status: music works, but hasn't been used on a real library yet. The first version was
written in Rust, which is tagged `rust-mvp`. Anything
marked *(proposed)* fills a gap and hasn't been discussed in detail.

The first version (the MVP) replaces [turnip](https://github.com/belak/turnip)
for music. Anything marked *(later)* is recorded so the design allows for it,
and shouldn't be built yet.

## Goals

- Simple to explain: one comparison, eight commands.
- Safe: every change is shown before it is made, and originals are not touched.
- Durable: metadata choices survive renames, retags, and changes upstream.
- No central database. Copying a folder copies everything known about it.
- Adding a kind of media doesn't change the shared code.

## Not goals

- Browsing, reading, or playing media.
- Reading turnip's files. Any migration is a separate, one-time process.
- Plugins.
- Syncing what a device does. `sync` builds a library for it, and doesn't carry reading progress,
  highlights, or play counts along.
- Removing DRM. Input must already be readable, and Jeeves says so plainly when
  it isn't. A separate tool ("wooster") may handle this, but Jeeves doesn't
  know about it.
- A built-in web server. A web app would be separate and use `--json` *(later)*.

## Rules

1. **The item folder holds the truth.** Everything else can be rebuilt.
2. **Nothing changes without showing the changes first.**
3. **Core knows nothing about any kind.** Kinds never depend on each other.

## Terms

| Term | Meaning |
|---|---|
| Library | A root folder holding one kind of item |
| Kind | Music, books, or video |
| Item | One folder with one metadata entry: an album, book series, movie, or season |
| Input | Files being imported |
| Metadata source | MusicBrainz and similar services |
| Lockfile | Saved copy of what the metadata source said, and the list of managed files |
| Overrides | Values the user chose |
| Normalize | Apply tidy-up rules, such as how featured artists are written |
| Current | What the files contain now |
| Desired | What the files should contain |
| Changes | The difference between current and desired |
| Synced library | A library built from another one, such as the music on an iPod |

## How it works

```
current = read(folder)
desired = name(derive(override(normalize(lockfile))))
changes = diff(current, desired)
apply(changes)              # after approval
```

For example, with the genre set as an override:

| Field | Current | Desired | Change |
|---|---|---|---|
| Album | Kind Of Blue | Kind of Blue | yes |
| Genre | *(none)* | Jazz | yes |
| Date | 1959 | 1959 | no |

Deriving fills in fields that are calculated from others, such as `year` from
`date` and the number of tracks on a disc. It comes after the overrides so that
changing a date also changes the year.

Everything needed to work out the changes is gathered while reading, so
nothing is "known after apply". At this point covers are chosen, and ReplayGain
is measured, cached by audio hash, and added to the desired values. The first
`status` or `fix` of a library therefore has to read all of its audio. The cache
is saved after each item, so one that is interrupted doesn't start over.

Approval is checked again before writing: Jeeves recomputes the changes and
stops if they differ from what was approved. For `import`, that means that the
copies hold what the review showed, and that the item would become what it
showed.

## Files on disk

```
music/
  .jeeves/
    library.toml
  Miles Davis/
    Kind of Blue (1959)/
      .jeeves/
        lock.toml
        overrides.toml      # only if something is overridden
      cover.jpg
      01. So What.flac
```

- Items can't be nested. Discs of one album share its folder.
- Files Jeeves doesn't recognize, such as subtitles, are left as they are and
  move with the folder.
- Every managed item has a lockfile. A folder without one is never changed.
- Absolute paths are never stored, except `sync_from` in a synced library.

### library.toml

Marks the library root and sets its kind. Commands refuse to use a root
without it, so an unmounted drive isn't mistaken for an empty library.

```toml
version = 1
kind = "music"

[normalize]
featured_artists = "artist"   # or "title", "none"
art = "album"   # or "track", to keep each file's own cover
gain = "album"   # or "track", for no album ReplayGain

[names]
# One template per folder level, then the file name.
path = [
  "{{ albumartist }}",
  "{{ album }}{% if year %} ({{ year }}){% endif %}",
]
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ number | pad(2) }}. {{ title }}{% if compilation and artist %} ({{ artist }}){% endif %}"
ascii = false   # true spells names without accents or other scripts
```

A synced library also has `sync_from`, and can have `convert` and `[sync]`. See
[sync](#sync).

As in turnip, `ascii` changes names but not tags: `Ágætis` becomes `Agaetis`.

Templates use Jinja syntax through gonja, with only `if` and two filters: `pad(2)`,
which adds leading zeros, and `join(", ")`. Each level is rendered and made safe
separately, so a `/` in a title can't create a folder. Field names not in the
schema are errors, even in a branch that isn't taken. Folder templates can only use
fields that describe the whole item, and none can use what is measured, such as
ReplayGain. A field the item doesn't have is empty, and a name that comes out empty
is an error. So is a missing field that the kind requires, such as a title, since
`03. ` isn't empty but is still wrong. Two files with the same name are an error too. The file extension is added automatically.

### lock.toml

Written only by Jeeves, never by hand. It holds the metadata source's values
*before* normalizing, so a change to the tidy-up rules can be applied without
fetching anything.

```toml
version = 1
metadata = 'musicbrainz:7e2d1c3a-...'
fetched = 2026-12-24   # when these values were saved, if they were new

[item]
album = 'Kind of Blue'
albumartist = 'Miles Davis'
date = '1959-08-17'

[file.'1-03']
name = '03. Blue in Green.flac'
hash = 'flac-md5:60303ae22b998861bce3b28f33eec1be'
metadata_id = '...'
title = 'Blue in Green'
artist_credit = ['Miles Davis']
disc = 1
number = 3
```

Some values are stored in more detail than files hold, because normalizing needs
it. `artist_credit` alternates names and the phrases that join them, as in
`["A", " feat. ", "B"]`. The joined text isn't enough to find the featured
artists again: "Little Feat & Friends" has none. Overrides and templates use
`artist`, which is made from it.

`metadata_id` is the file's own ID in the metadata source, such as a
MusicBrainz release track. `update` finds each file's new values with it.

Each file has a **key**, such as `1-03` (disc 1, track 3) or `s01e03` (season 1,
episode 3). Jeeves picks it at import from the file's position, and it never
changes afterwards, even if the file is renumbered. It is only a label that
overrides use to refer to the file. Files that `import --keep-tags` finds no track
number for, such as singles that aren't on an album, get `x-01`, `x-02`, and so on.

**Finding files.** There is one rule: a file is found by the `name` in the
lockfile. Jeeves never guesses.

| Situation | Result |
|---|---|
| Name exists | That's the file |
| Name exists, but its audio hash is different | Error. Two files may have been swapped |
| Name is missing | Error. Nothing in the item is changed |
| File isn't in the lockfile | Left alone, with a warning if it is media |

Renaming managed files outside Jeeves isn't supported. The error lists the
missing name and any unmanaged files in the folder, so the user can rename the
file back, or use `jeeves rm` if it was deleted on purpose. Jeeves doesn't
suggest a match.

```
error: files don't match the lockfile: Miles Davis/Kind of Blue (1959)
  missing: 03. Blue in Green.flac (1-03)
  unmanaged: blue in green.flac
help: restore missing files, or remove them with `jeeves rm`
```

To change a name on purpose, override the field it comes from or change the
library's template. Editing tags in another tool is fine: it shows up as a
change to review.

**Hashes.** The prefix says how the hash was made. `flac-md5` is the audio MD5
stored in the FLAC header, so reading it is instant, and neither retagging nor
recompressing changes it. If the encoder left it out, it is calculated. `mpeg-md5` is the MD5 of an MP3's audio frames, without its tags, as in
turnip. Retagging doesn't change it either, so it can tell that two files were
swapped. Other files use `sha256` of the whole file.

Books use `epub-text-sha256`, the SHA-256 of the text of the chapters in
reading order, without white space. Markup, styles, fonts, and images don't count, so cleaning
up a book or replacing its cover doesn't change it, and neither does making a KEPUB. A book
without any text uses all of its images, in any order and with the cover. Chapters have to be
valid XML, as EPUB requires, so a book with one that isn't is an error.

Everything but the metadata that Jeeves writes goes into the fingerprint instead, which only
tells `sync` to make a copy again. It uses the checksums in the ZIP, so it is quick to read.
The package document is the exception, since it holds the metadata. It is read, and counts
without its metadata, except for what [stays](#fields) because it changes how the book is shown.

Other hashes, and that of a FLAC without an MD5, need the whole file, which is
slow over a network, so they are only computed:

- during import, from the input, to find or cache its measurements, and again
  from the copy
- after Jeeves writes to the file
- for files whose size or modified time differs from the cache: by `sync`, and
  for MP3s, FLACs without an MD5, and books by `status` and `fix`

An item with no entry in any metadata source uses `metadata = "none"` and gets
its values from overrides. `import --keep-tags` makes one, and fills in its
overrides from the files' tags. *(proposed)*

### File IDs

A hash can't tell an edited file from the wrong one. So a kind can have its files hold an ID too,
which is random, made by Jeeves, and the same as the one of the file in the lockfile. The kind
declares a field for it with a role of its own, here `id`:

```toml
[file.'b01']
name = '01 - The Colour of Magic.epub'
hash = 'epub-text-sha256:91ac...'
metadata_id = '5678'
id = '0b9f6c1e-...'
```

The key stays what overrides use, and `name` is still the only way that a file is found. The ID
and the hash then say whether it is the right one:

| ID | Hash | Result |
|---|---|---|
| Same | Same | The right file |
| Same | Different | The right file, with other content. This is a change to review, and `fix` saves the new hash |
| Missing or different | Same | The right file. `fix` writes the ID |
| Missing or different | Different | Error. It is probably another file |

The hash is always checked, since an ID says where a file came from, and not that it is whole.

- **Files without one:** `import` gives each file an ID. If the lockfile has none, `fix` makes
  one, but only for a file whose hash is right. The review says `added`, without the value. The
  lockfile is saved before the file is written, so that `fix` can finish after a crash.
- **Input that has one** is a copy of a file that Jeeves manages. It is an error if this library
  has that file, and otherwise gets a new ID.
- **Synced libraries:** a copy has the ID of its source, and so does its entry in the manifest.
  `sync` never adds one to the source. An ID that the source gained is written like any other
  metadata, without making the copy again. Items that moved are paired by ID first, and then by
  hash. A copy with the right ID and other content was edited there, so it is replaced, and the
  review names it. One with neither is an error, as before.

Music uses this, and books will. The hash of music covers nothing but the audio, so retagging
never needed an ID, but editing the audio does: a track that was trimmed or repaired keeps its
tags, and is then a change to review instead of an error. A kind without IDs works as if all of
them were missing.

### overrides.toml

Belongs to the user, and holds only what they chose. `import` can create it.
After that, Jeeves changes it only in `edit`, in `rm` for the files removed, and in
`update` for overrides that are no longer needed. It keeps comments when
it does, but can tidy up spacing and quotes. A comment directly above an override goes
with it when `rm` or `update` removes that override.

```toml
[item]
genre = "Jazz"

[file."1-03"]   # Blue in Green
composer = "Bill Evans"
```

From weakest to strongest, a file's value comes from the lockfile's `[item]`, the
lockfile's entry for the file, the overrides' `[item]`, and the overrides' entry
for the file. So `artist` under `[item]` applies to every track, although the
lockfile has one for each. Fields that always differ by file, such as `title`,
can't be set under `[item]`.

A key that isn't in the lockfile is an error. Setting a field to an empty value
clears it. Removing the line goes back to the lockfile's value.

Three more tables cover cases turnip needed:

```toml
[normalize]             # replaces the library's setting for this item
featured_artists = "none"

[item.path]             # what the name templates see; tags keep the real value
album = "Cross"

[file."1-03".path]      # the same for one file, such as an overlong title
title = "Blue"
```

### What is stored where

| Data | Where | If it's lost |
|---|---|---|
| Media, lockfile, overrides | Item folder | Real loss |
| Measurements, file stats | Cache | Rebuilt |
| Responses of metadata sources | Cache | Fetched again |
| Converted copies | Synced library | Built again by `sync` |
| Its settings | Its `library.toml` | Set again with `init` |

## Commands

| Command | Does |
|---|---|
| `init` | Creates a library in the current folder |
| `import INPUT` | Finds a match, writes the lockfile, converts to the archive format, and adds the item |
| `status` | Lists items that are out of date or have missing files |
| `edit ITEM` | Changes overrides, showing every field, its value, and where it came from |
| `fix` | Makes files match their lockfile and overrides |
| `update` | Fetches metadata again, shows what changed, and makes the files match |
| `rm FILE...` | Removes files, their lockfile entries, and their overrides |
| `sync` | Updates a synced library from the one it came from |

Commands that change files show the changes and ask first. `--yes` skips the
question, and `--dry-run` stops after showing them. Without a terminal and
without `--yes`, they stop with an error. Answers can be in any letter case. An
answer that isn't recognized gets the same question again, and the end of the
input means no. Just Enter means no too, except that it accepts an import or an
offer to open the editor.

Exit codes: 0 for success, 1 for an error, 2 for wrong usage. *(proposed)*

### Where commands work

Jeeves finds the library by looking upward from the current folder for
`.jeeves/library.toml`, as Git does for a repository. There is no list of
libraries to configure.

- `status`, `fix`, and `update` cover the current folder and everything below
  it. Inside an item, they cover that item. A path narrows or changes this.
- `import` adds to the current library.
- In a synced library, only `sync` and `status` work.
- `-C DIR` runs as if started in `DIR`, for scripts.

### init

```sh
jeeves init music                   # a new library
jeeves init --from ~/media/music    # a synced library
```

Writes `.jeeves/library.toml` with default settings to edit. It refuses a
folder that is already inside a library.

`--from` takes the root of a library, which can be a synced one too. The new
library gets the same kind, and `sync_from` with the absolute path, without
symlinks. `[names]` is copied along with its comments, so that a layout or `ascii`
carries over. `convert` and `[sync]` aren't set, but commented lines offer what the
kind has of them.

A synced library can't be inside the library it syncs from, hold it, or be the same
folder.

### status

Changes nothing and uses no network. It gives one summary per item; `fix`
shows the details. An item with an error doesn't stop the others, here or in
`fix`, but the exit code is 1. A folder below the given one that the user isn't
allowed to read is left out with a warning, and so is one with a `.jeeves` folder but
no lockfile, here and in `fix`. An item inside another one stops the command.

In a synced library, it lists the items that `sync` would change, in the words of its
review.

### rm

Also works when the file is already gone, like `git rm`. To remove a whole
item, delete its folder. `rm` refuses to remove an item's last file.

Values that counted the file, such as the number of tracks on a disc and the
album's ReplayGain, are left for `fix`.

### edit

Opens `overrides.toml` in `$VISUAL` or `$EDITOR`. Lines that start with `#=` show
every field, its value, and where it came from, below the table that would
override it:

```toml
[item]   #= the whole item
#= album = 'Kind of Blue'   # from musicbrainz
#= genre = ""   # not set
#= year is 1959, which is calculated
```

Taking the `#= ` off a line overrides that field. Saving removes the other `#=`
lines and every table that wasn't used. The changes to the files are then shown
and made as in `fix`. If something is wrong, the text isn't lost: the editor can
be opened again, and otherwise the error says where the text is. If the editor
deletes the file, that is the text it was opened with.

A field that Jeeves raised above the metadata source's value, such as the number of
discs, is shown as calculated.

`import` opens the same text for an item that isn't in the library yet.

### import

- Works in a staging folder in the library's `.jeeves/`, and moves the finished
  item into place. A crash leaves all of it or nothing.
- Leaves the input alone. Jeeves doesn't keep a copy of the original.
- Compression and format conversion happen here, never in `fix` or `update`.
- Every copy is read back and compared, and FLACs are decoded to check them
  against their audio MD5.
- Files are compressed or converted after approval, since it is slow and changes
  nothing else that the review shows. The review has the names that files will
  have, and says which files it is for unless it is all of them, so `--dry-run`
  doesn't need to do it.
  The space it saved, if any, is reported at the end. If it goes wrong for any
  file, nothing is imported.
- The cover is chosen as described under Music, and the Cover Art Archive is
  asked for one. The input's own cover file can lose to a larger image. The review
  shows the images of the input that aren't kept.
- `--cover FILE` uses that JPEG or PNG as the cover instead, whatever else there
  is, and the Cover Art Archive isn't asked. The file is checked before anything
  else and left alone. It is an error with `art = "track"`, where each file keeps
  its own cover, unless an override changes that before the import, and for kinds
  that have no covers. Existing items don't need the option: replace the cover
  file and run `fix`.
- Uses the release ID in the input's tags if there is one. Otherwise it searches
  and asks which match is right. `--metadata ID` answers in advance, and also
  takes a URL. `--keep-tags` uses no metadata source.
- If a field that holds one value has several in a file's tags, the first is used,
  both to match files and with `--keep-tags`. The review shows any that differ as
  lost.
- The review asks `Import this? [Y/n/e]`. Answering `e` opens the item's
  overrides, as `edit` does. After saving, the names, tags, and covers are worked
  out again, and a new review asks the same question. The list of input files is
  read only once, so files added since then aren't noticed. This can be repeated,
  and `--keep-tags` starts with the overrides it made. Nothing is written to the
  library until the answer is yes. After an edit, no keeps the text in a temporary
  file and says where it is.
  - An error that an override could solve offers the editor instead of stopping.
    That is a name that is too long, empty, or taken, a missing field, or a cover
    or picture that can't be used with this `art` setting. Turning the offer down
    ends the import, and says where any edits were saved.
  - Audio isn't read again after an edit, except to measure the album if `gain`
    changes from `"track"` to `"album"`. The Cover Art Archive is asked at most
    once, and only when the settings need it.
  - If the editor fails or nothing changed, the same question is asked again.
  - With `--yes` or `--dry-run`, or without a terminal, the editor never opens.
- `--refresh` asks the metadata source again, instead of using what it said
  [in the last day](#metadata-sources). It can't be used with `--keep-tags`.
- `--to ITEM` [adds the files](#adding-books) to that item, and matches them to its entry. With
  `--keep-tags`, it is how to add a book that the metadata source doesn't have. It can't be used with
  `--metadata`, and only works for kinds whose items grow, such as books.
- `--yes` never picks a match. Without an ID, it stops with an error.
- Every file has to match a part of the entry. Parts without a file are a
  warning.
- Other files in the input, such as logs and cue sheets, are copied too, except
  hidden ones such as `.DS_Store`.
- An item's folder that already exists is an error, which an override can solve as
  described above. [Adding books](#adding-books) to a series is an exception.
  Input that has a `.jeeves` folder is always refused, since copying it by hand keeps its
  overrides.
- Input that is in a synced library, or that holds one, is refused, so that a
  converted file never replaces an original. So is a `--cover` file in one. A file
  copied out of one can't be recognized, unless it has an [ID](#file-ids).

The `--metadata` and `--yes` behavior is *(proposed)*.

### fix

Uses only the lockfile and overrides for metadata, so an edit on MusicBrainz
never changes a library unexpectedly.

An item isn't moved to a folder that already exists, into itself, or into another
item. Parent folders left empty, apart from [junk](#devices), are removed. On a filesystem that ignores letter
case, a parent folder that other items share keeps the spelling it has, since
items that disagree would otherwise rename it back and forth. Once the others
have left it, the next `fix` can change its spelling.

### update

Compares the old lockfile, the new values, and the overrides:

| Metadata source | Override | Result |
|---|---|---|
| Changed | None | Offer the new value |
| Changed | Different | Keep the override and mention the change |
| Changed | Now the same | Offer to remove the override |

These are all shown at once, along with the changes to the files, and approved
together. An override that is no longer needed is removed as part of that. An
item whose metadata is the same as before isn't touched, even if its files are
out of date. The exception is an item without a cover file, for which `update` asks
the Cover Art Archive too. If that has a cover, the item gets a cover file, along
with any other changes `fix` would make.

If the metadata source has deleted its entry, the lockfile still works, and
`update` only warns about it.

`update` only refreshes files already in the lockfile, so it never brings back
a removed one. `update --metadata ID` switches the item to a different release.
*(proposed)*

### sync

A synced library is a library with `sync_from` in its `library.toml`. It pulls
from that library, much like a Git clone pulls from its origin. A synced library
can be the source of another, so that albums are encoded once and then copied:

```
music (FLAC) -> music-mp3 (all of it, as MP3) -> player (some of it)
```

```sh
cd /Volumes/PLAYER/Music
jeeves sync
```

```toml
version = 1
kind = "music"
sync_from = "/path/to/music"
convert = "mp3-v0"

[sync]
include = ["Miles Davis", "Radiohead"]
exclude = ["Radiohead/Pablo Honey (1993)"]
cover_size = 500
cover_file = true

[names]
path = [
  "{{ albumartist }}",
  "{{ album }}{% if year %} ({{ year }}){% endif %}",
]
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ number | pad(2) }}. {{ title }}"
```

- `convert` can be left out, and its values depend on the kind. For music they
  are `mp3-v0` to `mp3-v9`, after LAME's `-V` option, and for books `kepub`. Files that it
  doesn't apply to, such as MP3s, are copied.
- `include` and `exclude` list folders of the source library, each with everything
  below it. Without `include`, everything is synced, and `exclude` always wins. A
  folder that isn't there or holds no items gets a warning, since it is probably a
  typo or was renamed. There are no patterns.
- The other `[sync]` settings are declared by the kind. For music they are about
  [covers](#music).
- `[normalize]` is an error here, since field values come from the other library,
  normalized already.
- The library has its own templates, so a device can use another layout.
- `sync --from DIR` uses another path once, for when the library is mounted
  somewhere else.

**A synced library can always be made again.** That is what keeps this simple:
the worst that a mistake here can cost is copying or encoding again. So `sync`
protects the library it reads, and files that it didn't make, but doesn't go to
great lengths to protect its own copies.

- Every `sync` is from one library into another. It never changes the one it reads,
  and doesn't know or check whether that one is up to date with its own source.
- Files that Jeeves didn't make are never changed, replaced, or removed.
- Items have no lockfiles or overrides here. A [manifest](#manifests) records
  what each was made from.
- An item is synced as `fix` would leave it, even if `fix` hasn't run yet. One
  that `fix` would refuse is an error.
- Only the files in the lockfile are synced, and not logs or cue sheets, apart
  from what a `[sync]` setting asks for.

What happens to each file:

| Situation | What happens |
|---|---|
| Its source's audio or `convert` changed, or it is new or missing | copied or converted |
| Its fields or pictures differ | gets new tags, without encoding |
| Only its name differs | renamed |
| It is gone from the source, or no longer chosen by `include` and `exclude` | removed |
| It was edited here, but has its [ID](#file-ids) | copied or converted again, and the review says so |
| Its size or time isn't the recorded one | read, to see which of these it needs |

An item is the same one as before if it is from the same folder of the source. If
that folder is gone, it is the one whose files have the same IDs, or else exactly
the same audio, so renaming an
album in the archive doesn't encode it again. If more than one fits, or its new
folder is taken, it is made again instead.

These are errors for the item, and the others are synced anyway:

- A file can't be converted, such as surround sound to MP3.
- Two items or files need the same name. Names that differ only in letter case or
  Unicode form count as the same everywhere, so that the result doesn't depend
  on the filesystem.
- Something that Jeeves didn't make is in the way.
- `fix` is changing the item, or was interrupted.

An item with an error keeps the copy that is here, also if its source folder was renamed
and the ID of any of its files, or all of its audio, still says which copy that is. An ID is
enough because an item can gain and lose files, as a series does.

**Removals.** The review names every item that is removed, before everything else.
A disk that isn't mounted must not look like an empty library, so:

- `sync` stops if the source has no `library.toml`, holds another kind, or has no
  items.
- Nothing is removed in a run where a folder of the source couldn't be read.
- `--yes` isn't enough to remove more than half of the items. Without it, the usual
  question is.
- Nothing is removed either if the source is a synced library whose last `sync` didn't
  finish, or that has a manifest that can't be read, since albums can be missing there
  for the moment. An item that would lose audio stays as it is. The rest is synced as
  usual, with a warning.

**Writing.** Each item is done in this order, so that no journal is needed:

1. Its new files are made in `.jeeves/staging`, and those that only need new tags are
   copied there and changed. Nothing in the library has changed yet, so a failing encoder
   costs nothing.
2. Its old files that are removed, renamed, replaced, or in another folder move to staging.
3. The manifest is saved, as it will be.
4. The new files are renamed into place, without replacing anything but a file that only
   gets new tags.

So a file at a name in a manifest is always the recorded one, or missing, and none of
Jeeves's files is anywhere else. After a crash, the next `sync` empties staging and makes
what is missing. That can encode an album twice. If an item goes to a folder that another
one is leaving, the files of that other one are moved to staging before anything else, and
taken out of its manifest until its turn.

Items move file by file, so a file that Jeeves didn't make stays in its folder. If one
appears at a name that an item needs after the review, the next `sync` makes that item's
file again. Items in one parent folder spell it the same, and one that is there already
keeps its letter case, as with `fix`, so there a new library can differ from an updated one.

`.jeeves/syncing` is there from the first change until a run gets to its end. Only one
`sync` can run in a library at a time.

#### Devices

SD cards and players mostly have FAT32 or exFAT:

- Times there are in steps of 2 seconds, so one within 2 seconds of the recorded
  one counts as the same.
- `[names]` never makes a name that FAT forbids.
- Without locks, or a way to flush files, `sync` goes on. If a rename can't refuse
  to replace something, that is checked right before.
- The review says about how much space is needed and how much is free, and warns
  if that doesn't fit. It is a guess, since nothing is converted yet.
- A full or unplugged disk stops `sync` with one error. Finished items stay, and
  the next `sync` does the rest.

**Junk** is what systems create by themselves: `.DS_Store`, `Thumbs.db`,
`desktop.ini`, and `._*`. It is only removed along with a folder that is empty
otherwise, also by `fix`.

#### Manifests

There is one for each item, `.jeeves/manifest/N.toml`. `N` only makes the name
unique.

```toml
version = 1
source = "Miles Davis/Kind of Blue (1959)"   # its folder in the other library
path = "Miles Davis/Kind of Blue (1959)"     # its folder here

[item]   # final values, including calculated and measured ones
album = "Kind of Blue"
year = 1959

[names]   # [item.path] of the overrides, for this library's templates
album = "KoB"

[file."1-03"]
name = "03. Blue in Green.mp3"
source = "flac-md5:6030..."   # the audio in the other library that it was made from
hash = "mpeg-md5:91ac..."     # its own audio
source_fingerprint = "flac-md5:6030... 44100/2/16/" # includes playback properties
fingerprint = "mpeg-md5:91ac..."
made = "mp3-v0"               # or "copy"
size = 23817204
modified = 2026-12-26T10:00:00.123456789Z
other = []                    # pictures and such that no field holds, if any

[file."1-03".fields]
title = "Blue in Green"
number = 3

[extra."cover.jpg"]   # a file that a [sync] setting asks for
name = "cover.jpg"
hash = "sha256:7d1f..."
size = 48211
modified = 2026-12-26T10:00:00.123456789Z
```

A manifest that can't be read, or that is of the same item as another, is an error, and
nothing of it is removed.

Sync uses the source fingerprint to decide when to rebuild a file. The
fingerprint includes the content hash and any additional media properties
reported by the kind. Older manifests without fingerprints still open. The next
sync rebuilds copies whose source has additional properties and records the
fingerprints for future runs.

When the source is itself a synced library, its manifests say what its items are, where
an archive has lockfiles and overrides. Values, and those for paths, come from there. Nothing
else is different: `source` is the audio of the file in that library, wherever that one
got it from. A file there that isn't as its manifest says is an error, which `sync` in that
library solves. It is locked while another one syncs from it, also during the review, so
a `sync` there has to wait.

## Metadata sources

MusicBrainz and Hardcover both limit how much they can be asked, so what they say is
cached, and requests go through one shared client. It is in `internal/fetch/`, which any kind
can use.

| Source | Limit |
|---|---|
| MusicBrainz | 1 request per second |
| Hardcover | 60 per minute, up to 10 at once, and 5000 per day, or 50,000 for supporters |

**Limits.** Each source has its own, with a rate and a burst. Two runs at once don't know of each
other, so a response that says to slow down is waited for and tried again, three times at most.
The source can say how long to wait, up to 2 minutes. Beyond that, asking again is no use.

The limit for the day is reached when a source that has one answers 429 and wants a longer wait than
that. Jeeves doesn't count itself: a paid Hardcover account has a higher limit, and the user's other
programs count towards it too. The command stops asking and says so. `update` fetches everything
before its review, so it still offers the changes to the items that it got to, and says how many it
left out.

**Cache.** Successful responses are kept in Jeeves's cache folder, by source and request. The
token isn't part of either. Errors, entries that don't exist or can't be used, and searches without
results aren't kept, since those are what a user goes and fixes at the source. The kind decides
that, since a response can be fine for HTTP and still hold an error. An answer that isn't kept also
removes what was kept before for the same request. Responses older than a day are
removed when a run saves a new one. *(proposed)*

- `import` uses responses that are up to a day old. Going from `--dry-run` to the real import, or
  trying again after an error, then asks for nothing twice.
- `update` always asks again, because that is what it is for, but never twice for the same thing in
  one run. What it gets is kept for `import`.
- `import --refresh` asks again too, for an entry that was just corrected.
- The `fetched` date of a new item is the day of the import, so its values can be a day older.
- `status`, `fix`, and `sync` never ask a metadata source, so they work without the cache.

The Cover Art Archive doesn't use the client or the cache. It has no limit to keep to, and its
images would fill the cache with up to 64 MiB each. So going from `--dry-run` to the real import
does download a cover twice. It shares only what keeps tests on this machine.

Asking for several entries in one request would save more for `update` of a large library. That can
wait until the limits are a problem.

## Music

Turnip is the reference for how music should behave. Match it unless this
document says otherwise. Use it for behavior and test cases, not for structure:
its separate stages, which each build their own screen, are what Jeeves
replaces.

- **Formats:** FLAC, plus MP3 for music only released that way. MP3s are never
  converted. `import` converts WAV and AIFF to FLAC, and refuses other formats.
- **WAV and AIFF:** `import` gives these to `flac`, which refuses floating-point and
  compressed audio, surround AIFFs, and surround WAVs that don't say which speakers
  they are for. Jeeves also refuses a file that is cut, has a wrong size in its header,
  or has something after the audio. `import` tries `flac` on each one before the review,
  so that this is known in time. The bit depth stays the same. Tags are read with TagLib. Other chunks are lost, and the review doesn't list
  them. In a library, they are files that Jeeves doesn't manage. *(proposed)*
- **Compression:** `import` encodes every FLAC again with `flac -8`, and keeps the
  result even if it is larger, so that all files are consistent. There is no option
  for it. `fix` never does this.
  - The input is checked with `flac --test` first. The result has to have the same
    audio MD5, format, and length, and pass the same test.
  - A FLAC whose header has no MD5 is decoded and encoded again from the samples,
    which adds one.
  - `--lax` is always set, for sample rates outside the FLAC Subset. It changes nothing
    for others.
- **Metadata:** MusicBrainz, at no more than one request per second, with a
  User-Agent that identifies Jeeves.
- **Matching:** files map to tracks by the release track ID in their tags, then
  by recording ID if only one track has it, then by disc and number. Without
  tags, the disc and number come from the folder and file name, as in
  `CD1/03. Title.flac`. Lengths that differ by more than 3 seconds are shown as a
  warning in the review. If a FLAC doesn't say how long it is, its samples are
  counted.
- **Tags:** fields in the schema are written, and any other tag is removed. The
  review shows what would be lost, as far as TagLib reports it:
  - APE, ID3v1, and Lyrics3 tags are one line each, without their contents. So are an
    ID3v2 tag in front of a FLAC, any in an MP3 after the first, and one from which
    TagLib reads nothing.
  - Whatever else TagLib doesn't report in an MP3's ID3v2 tags, such as `POPM`,
    `PRIV`, and `GEOB` frames, or a picture that it can't see, is removed without
    being shown when the file is written. A file with nothing else to change is left
    as it is. Empty tags aren't shown either.
  - The number of discs is the release's, or the highest disc number if that is
    more, as after an override of a file's `disc`. An override of `discs` itself is
    used as it is, even if it is lower.
  - Tags that a file needs to play correctly are kept, by every command. They
    aren't shown as a change, and can't be overridden. For now that is only
    `WAVEFORMATEXTENSIBLE_CHANNEL_MASK` in FLACs, which says which speakers the
    channels are for.
- **File IDs:** each file holds its [ID](#file-ids) in a `JEEVES_ID` tag, which is a
  `TXXX` frame in MP3s. Adding one only writes tags. It never encodes audio again, also
  not in a synced library.
  - A file whose audio was edited is measured again. One that can't be decoded is an
    error as always, but an MP3 that was only cut short looks like an edit, so the review
    is what catches it.
- **MP3 tags:** ID3v2.4, named the way TagLib does. ID3v1, APE, and Lyrics3 tags
  are removed like any other tag, and shown first. Pictures that TagLib reports are
  copied as they are. One that it can't copy that way, such as in an
  unsynchronized frame, is an error.
- **ReplayGain:** track and album gain and peak, exactly as `rsgain` prints them:
  ReplayGain 2, at -18 LUFS, with sample peaks, and without lowering a gain to
  prevent clipping. FLACs and MP3s get the same four tags, and any other
  ReplayGain tag is removed.
  - The files of an album are measured together, whatever their disc or format.
    Adding or removing one measures them all again.
  - With `gain = "track"`, for folders of unrelated tracks, files get no album
    values, and lose any they have.
  - A track that is shorter than 400 ms or nearly silent has no loudness. It gets a
    gain of 0.00 dB and a peak of 0. If no track of an item has a loudness, that is
    an error, since it is probably a bad rip.
  - A file that can't be decoded, or a damaged FLAC, is an error for its item, which
    keeps the values it has.
  - Measurements are cached by the files' hashes. So damage to a FLAC isn't noticed
    while they are cached, since its hash is the MD5 in its header.
- **MP3s for synced libraries:** with `convert` set, `sync` makes one MP3 from each
  FLAC, and copies the audio of MP3s.
  - `flac` decodes into `lame`, whose options are `-V N --noreplaygain`, with joint
    stereo, or mono for one channel. `LAMEOPT` is ignored.
  - `lame` doesn't fail when its input is cut. So the exit code of `flac` counts too,
    and the result is decoded to compare its length with the source's.
  - More than 2 channels, and sample rates below 8 or above 192 kHz, are an error for
    the album. `lame` makes nonsense from higher rates without failing.
  - Fields are the archive's final values. That includes ReplayGain, so gains and
    peaks are those of the FLAC.
  - Track and disc numbers hold the total, as in `3/12`, instead of having a tag for
    it, since players look for it there. This goes for every MP3 in a synced library,
    while MP3s in the archive keep separate tags.
- **Cover:** `cover.jpg` or `cover.png` in the item folder is the original, and is
  never changed. Every file embeds one picture, a baseline JPEG of up to 1024
  pixels. An original that already is one is embedded as it is, unless it is over
  16,776,192 bytes, which is about what a FLAC can hold. That goes for MP3s too,
  since all files must hold exactly the same bytes. Other pictures, such as back
  covers, are removed.
  - The cover file is the only record of what is embedded. `fix` makes the copy again
    and compares it, so a new version of Go whose JPEG encoder gives other bytes
    rewrites covers that had to be scaled, once. The archive's audio isn't touched, and
    MP3s made from it only get new tags.
  - A picture that is encoded again is first turned upright, as its EXIF orientation
    says, since the copy has no EXIF data. One that is embedded as it is keeps both.
  - Without a cover file, the largest of these becomes it, unchanged: images in
    the item folder named `cover`, `front`, `art`, `album`, or `folder` (`.jpg`,
    `.jpeg`, or `.png`, in any letter case), the embedded front covers, and the
    Cover Art Archive's. The named image stays where it is.
  - On `import`, the input's `cover.jpg` or `cover.png` is only the first of these,
    so a larger image replaces it. The input's cover file and the image that is
    chosen aren't copied, only written as the new cover file. A folder with that name
    is an error, even with `--cover`. Other images are
    copied like any other file.
  - `import --cover FILE` wins over all of these, so problems with the input's
    cover files are only warnings then. If the file is one of the images above,
    it isn't copied under its own name either.
  - The Cover Art Archive is asked for the release's front cover, in its original
    size, by `import`, and by `update` for items without a cover file. `status` and
    `fix` never ask it, and neither does anything for an item with
    `metadata = "none"` or `art = "track"`.
  - As in turnip, the first approved front cover is used, or else the first one,
    and never one from the release group. Having none is normal. Anything else
    that goes wrong is a warning. The archive currently has no rate limit, so
    requests to it don't count towards MusicBrainz's. A download stops at 64 MiB
    or 2 minutes.
  - The largest has the longest shorter side, so that a wide scan doesn't beat a
    square front. In a tie, the first in that order wins.
  - One of these that can't be read is skipped with a warning. That includes
    images that take over 1 GiB of memory to decode and scale, such as one of
    17000x17000 pixels with transparency.
  - If no cover is left, the pictures in the files stay as they are.
  - A `cover.jpg` or `cover.png` that can't be read is an error, and so is having
    both, also in an input. The exception is a damaged one in an input that has
    readable dimensions and loses to a larger image: it is replaced, with a
    warning.
  - If the archive can't be asked, or its image can't be read or stored until approval,
    `update` leaves the item's pictures alone and makes no cover file, since it
    would never ask again with one. `import` chooses from the rest, and says how to
    retry: rename the cover file to something like `front.jpg`, so that it still
    competes, and run `update`.
  - With `art = "track"`, for folders of unrelated tracks, each file keeps a copy
    of its own front cover, and the cover file isn't used. A file with other
    pictures but no front cover loses them, as in turnip. One whose front cover
    can't be read keeps its pictures, with a warning.
  - Converting a WAV or AIFF is an error if it has to keep a picture over that
    limit, which is found before the review: its front cover with
    `art = "track"`, or any picture if there is no cover to replace it. `flac` also
    refuses a WAV or AIFF whose tags take over 16 MiB in all, whatever is in them.
- **Covers in synced libraries:** without `convert` or any settings, files embed what
  `fix` would embed.
  - `cover_size` is the most pixels that an embedded cover can have on its longer
    side. A larger one becomes a smaller baseline JPEG. Covers are never scaled up.
    With `convert`, it is 500 if it isn't set.
  - `cover_file = true` also writes a `cover.jpg` for simple players, a baseline JPEG
    of at most `cover_size` pixels, or 500 if that isn't set.
- **File names:** use turnip's replacement rules for characters that Windows and
  SMB don't allow, and its length limits. These are in core, since every kind
  needs them. Like turnip's, they leave spaces outside ASCII alone, such as the
  Japanese wide space, unless `ascii` is set.
- **Disc folders:** an input split into `CD1/`, `CD2/` becomes one item. The folder
  has to be named like that, or with `Disc` or `Disk`, so that a folder of several
  albums isn't mistaken for one. Its logs and cue sheets stay in it.

**Differences from turnip.** These are on purpose, and the reasons are above or
under `import`. The first `fix` of an album from turnip makes the first six
changes. After that it stays settled.

- Files get a `JEEVES_ID` tag.
- MP3s lose ID3v1 tags, which turnip writes, and APE tags and frames such as
  `PRIV` and `POPM`, which it leaves. FLACs lose an ID3v2 tag in front.
- Covers that have to be converted or made smaller are embedded again, since
  another encoder gives other bytes.
- Files imported with `--keep-tags` get disc 1 of 1 if nothing says which disc they
  are, like those of a release with one disc. Turnip leaves the disc out. So does
  Jeeves for a file without a track number.
- An MP3 of a hidden track 0 gets track number 0, which turnip can't write.
- MusicBrainz dates with unknown parts keep the known start: `1988-??-02` becomes
  `1988`, and `????-03-05` is left out. Turnip writes them as they are.
- The largest cover has the longest shorter side, not the most pixels, and every front
  cover in a file competes, not only the first. `fix` never
  asks the Cover Art Archive.
- A damaged cover file is an error, even if it could be embedded as it is.
- `import` keeps every recompressed FLAC, even a larger one, and `fix` never
  compresses.
- `import` converts WAV and AIFF, so one beside the same track as a FLAC is an
  error. So are other audio formats, which turnip copies like any other file.
- `import` copies `.m3u` files but not hidden ones, and never removes the input.
- Disc folders need no option, but have to be named like one.
- `WAVEFORMATEXTENSIBLE_CHANNEL_MASK` is kept.

A mirror that turnip made can't be taken over by `sync`, since its files aren't in any
manifest. Use an empty folder, which converts everything once.

## Books

*(later)* An item is a series, and its files are the books in it, much like an album
and its tracks. A book that isn't in a series gets an item of its own. This way a folder
is something to browse, and not a wrapper around one book:

```
Terry Pratchett/
  Discworld/
    .jeeves/
    01 - The Colour of Magic.epub
    02 - The Light Fantastic.epub
    05 - Sourcery.epub
  Nation/
    .jeeves/
    Nation.epub
```

The cost is that what works on items works on whole series: `include` and `exclude` of
`sync` can't pick single books, and a damaged book stops `fix` for its series.

**What works today.** `import` adds books as new items, from Hardcover or with `--keep-tags`, and
to a series that is already in the library. `status`, `fix`, `edit`, and `update` work for them.
`sync` makes plain copies and KEPUBs.

### Having part of a series

This is normal, and nothing treats it as a problem. The lockfile only lists the books
that are there, so `status` reports a book only if it was there and is gone. The review
of an `import` says `3 of 41 books` instead of listing the others. A single book of a
series goes in the series' folder too, so nothing moves when the next one is added.

### Fields

Everything outside the schema is removed, as for music, and shown first. When a whole element
is removed, such as an illustrator, what EPUB 3 says about it goes too, and isn't listed.

| Field | Describes | Notes |
|---|---|---|
| `series` | item | Empty for a book that isn't in one. Nothing is made up for the file |
| `series_author` | item | Names the folder, and isn't in files. Required, but is the book's first author if there is no series |
| `title`, `subtitle` | book | |
| `author`, `author_sort` | book | All authors, in the same order. Editors if there are none, as for an anthology. They are written as authors |
| `translator` | book | |
| `series_index` | book | Can be a fraction, such as `2.5`, or missing. Dropped if there is no series |
| `isbn` | book | Read from `dc:source` if no identifier has it, as in Kobo's files |
| `date` | book | When the work was first published |
| `publisher`, `language` | book | |
| `description` | book | Only from the metadata source, since those in EPUBs are often marketing, or `None`. One in a file is read, to compare it, but `import` won't take it |

`series_author` has a role of its own in core: it is in the lockfile, and can be
overridden and used in templates, but files don't hold it.

The [ID](#file-ids) of a book is another `dc:identifier`, `jeeves:ID`. calibre keeps it when it
edits a book. In EPUB 2 it writes just the ID, with the scheme `JEEVES`, so that is read too.

The modified date stays, since EPUB requires it. So does what changes
how a book is shown: which image is the cover, and the `rendition` properties of books
with a fixed layout. The `media` properties stay too, since EPUB requires them in books that
are read aloud. The identifier marked as unique is never changed, since other parts of the
book refer to it. The ISBN is written as another one.

An ISBN that is the unique identifier isn't read as `isbn`. It couldn't be removed, so clearing the
field would be a change that never settles. `import` looks there itself.

EPUB requires a language too. A book without one in its lockfile gets `und`, the standard code for
one that isn't known, and `und` is read as no language. So clearing the field settles, and the file
stays valid.

`author_sort` has to be as long as `author`. One from the metadata source that isn't is dropped,
since it is usually that of other authors after an override of `author`. If the override has as many
authors, Jeeves can't tell, so it needs an `author_sort` of its own. An `author_sort` in the
overrides with the wrong length is an error.

**Writing** replaces the elements inside `<metadata>` that don't stay. The rest of the package
document is kept as it is, apart from its encoding, which becomes UTF-8 if it was another. All other
files are copied without decompressing them. Only EPUB 3 can be written, and the error for an
EPUB 2 says to import the book again. The result is read back before the review, and a
value that an EPUB can't hold is an error, such as an override with two spaces in a row.

**Tidy-up rules:**

- White space becomes single spaces, as in EPUB, except in descriptions.
- ISBNs become ISBN-13, and one with a wrong check digit is dropped with a warning, until
  an override replaces it.
- `2.0` becomes `2` as a series index.
- A title loses a series that it repeats, as in `Sourcery (Discworld, #5)`, if that is
  the book's series.
- Descriptions become plain text.

Covers are left as they are for now.

### Names

```toml
path = ["{{ series_author }}", "{{ series_or_title }}"]
file = "{% if series and position %}{{ position }} - {% endif %}{{ title }}"
```

`series_or_title`, `position`, and `year` are calculated, and only for templates. `position`
is the series index with its whole part padded, so that `02.5` sorts between `02` and `03`.

A book in several series goes in the one that the metadata source features. Anything that
these rules get wrong, such as an omnibus, takes an override. Two books that get the same
name are an error, as for any item.

### Importing books

The archive format is plain EPUB 3, and there is one copy of each book. KEPUBs are made from
it by `sync`, as MP3s are from FLACs, so there is never a question of which file is the
original. `import` accepts `.epub`, `.kepub`, and `.kepub.epub`, and does this to each book:

1. Refuse it if it is protected or a preview.
2. Restore obfuscated fonts, while the book's identifiers are still as they were.
3. Undo Kobo's markup, if it is a KEPUB.
4. Make it an EPUB 3, if it is an EPUB 2.
5. Write the metadata.
6. Check the result.

The input's content says which steps it needs, and not its name. The review names them.

Steps 3 and 4 are left to [calibre](https://calibre-ebook.com), as encoding is to `flac`. It is
only needed for books that take one of them, and the error says so before the review if it is
missing. Each run
gets a configuration folder of its own, so that the user's settings don't matter.

`ebook-convert` is never used. It rebuilds the whole book, with other styles and files, and in a
test it changed the text of one book in four.

Like other format conversion, this never happens in `fix`. It runs in staging, and the
input is left alone. If any step fails, nothing is imported.

Several books can be imported at once if they are all of one series.

With `--keep-tags`, the values in the files go through the tidy-up rules before they become
overrides, since those don't apply to overrides. `series_author` is the first author of the first
book. Only `series` and `series_author` are overrides for the whole item. The others are always under
their file, even if all files agree, so that they don't apply to books that are added later.

**Protected books.** Jeeves doesn't remove DRM, and says plainly that a book has it. These
are signs of it:

- A `rights.xml`. Kobo's has a `kdrm` element.
- An entry in `META-INF/encryption.xml` for anything but a font obfuscated with one of the
  two methods below.
- A chapter that isn't readable as text, whatever else the book says.

A book with `kobo-locked.html` is a preview from Kobo's store, and is refused too.

**Obfuscated fonts.** Some publishers scramble the start of embedded fonts with one of two
standard methods, IDPF's or Adobe's. This isn't DRM, but the key comes from the book's
identifiers, so changing those breaks the fonts for good. Jeeves restores them itself, since
calibre only tries the key that the standard names, doesn't check what comes out, and scrambles
the fonts again when it saves.

- For IDPF's method, it is the identifier marked as unique, without white space. For
  Adobe's, it is the UUID, which may be a different identifier: one with the scheme
  `UUID`, or starting with `urn:uuid:`.
- Kobo seems to replace identifiers in the books that it sells. So if that one doesn't work,
  the others in the book are tried, including an ISBN in `dc:source`.
- A font is restored if it then starts with a valid font signature. If no identifier does
  that, the import fails and says so.
- The font's entry is removed from `encryption.xml`, and so is the file once it has no
  entries left.

**KEPUB.** Kobo's version of EPUB adds markup for its own reader. It is detected by the
book's contents, not the file name. `calibre-debug --un-kepubify` removes Kobo's spans, its two
`div` elements around each chapter, its styles, and `kobo.js`. If any of them are left, the import fails. A style sheet that
another program added for Kobo's reader can stay, since it does nothing without the markup.

**EPUB 2.** `ebook-polish --upgrade-book` makes a navigation document, and updates the package
document and chapters. It also removes `toc.ncx`, the table of contents that older e-readers use,
so Jeeves puts that back. The same goes for the unique identifier, which calibre writes in another
way although `toc.ncx` refers to it, as `uuid:` instead of `urn:uuid:`.

**Checks.** The text and links of every chapter must be the same before and after, and every link
that had a target must still have it. This is needed: calibre loses text in a Kobo span that also
holds an element. The books from Kobo's store that were tried have none of those.

### Hardcover

[Hardcover](https://hardcover.app) is the metadata source, because it has what the files
lack. Kobo's store files don't name a series. Hardcover has the series that a book is mainly
in, positions that can be fractions, and the roles of contributors. Open Library has series
too, and needs no account, so it could be added for books that Hardcover doesn't have.

- It needs the user's own token, from `HARDCOVER_TOKEN`, with the scope `read:catalog`. The token is
  never in `library.toml`, the cache, or an error.
- A book is looked up by its ISBN, and otherwise searched for by title and author. What is found is
  always offered as a choice, even if it is only one. Hardcover's page for a book in a series means
  that series, so its URL gives the series.
- **Editions are never matched, or asked about.** Kobo often gives the ISBN of the printed book, so a
  match says which book it is, but not which edition. What depends on the edition is the ISBN,
  publisher, language, and translator. Hardcover isn't asked for those, and `import` keeps the file's
  own values as overrides. They are always under the file, so they don't apply to books that are
  added later. Everything else is the book's, so a translation is offered the title that Hardcover
  has, which the review shows and an override can change.
- Each file is found in the series by its ISBN, then by its title, and then by its place in the
  series, with a warning. A file whose ISBN is known to be another book is never matched by its place.
- A series lists duplicates, omnibuses, and parts of books too. A file can be one of those, but they
  don't count in `3 of 41 books`. Of several books in one place, the one that most people have counts.
- Entries that were merged into others are followed, and so are the books of a series.
- A book that left its series at Hardcover stays as it is in `update`, with a warning, so that it
  doesn't stop the others. It isn't taken for the book that now has its place. `update --metadata`
  matches such files again.
- Hardcover has no sort names, so files get no `author_sort` without an override.
- Each question has one field at the top, since Hardcover counts those and not requests. It plans to
  limit how deep questions can go, so they are no deeper than the examples in its documentation.
- An entry is a series, `hardcover:series/ID`, whose parts are its books. For a book without
  one it is the book, `hardcover:book/ID`. A file's `metadata_id` is the book's ID in both
  cases, so books are still found when a series is renumbered, or when `update --metadata`
  moves a book to a series that it has become part of.

### Adding books

`import` adds to an item that exists if its `metadata` is the entry that the new books
belong to, or if `--to` names it. Otherwise a folder that exists is an error, as before. Comics and
seasons will need the same.

- **Keys:** `b01`, `b02`, and so on, in the order that books are added. A new book gets the
  one after the highest. They don't come from the series index, which can be corrected,
  missing, or the same for two books.
- **The rest of the item stays as it is.** The item has to be up to date first, and otherwise
  the error says to run `fix`. Only entries for the new books are added to the lockfile. If
  the series itself has changed at the metadata source, the review mentions `update`. Answering `e`
  opens the overrides of the whole item, but an edit that changes more than the new books is refused.
- **Other files of the input aren't copied**, and the review says so. calibre puts a `cover.jpg` and
  `metadata.opf` beside every book, which would clash.
- **A book of the series that is an item of its own** is mentioned in the review, if the series has no
  item yet. `update --metadata` makes it the series' item, and then the others can be added to it.
- **A book that is already there is an error**, by its [ID](#file-ids), `metadata_id`, or content
  hash.
- **Order:** the item's guard is held. New books are finished and checked in the item's
  staging folder, then moved to their names, which never replaces a file. Then the lockfile
  is saved, then the overrides. The new overrides wait in `.jeeves/overrides.next.toml` meanwhile,
  since the old lockfile doesn't have the files that they are for. After a crash, `fix` puts them in
  place if the lockfile was saved, and removes them if not.
- **A book that Hardcover doesn't have** is added with `--keep-tags --to ITEM`, as an album
  without a release is, but only that file goes without an entry. It gets no `metadata_id`, and its values are
  overrides, while the series keeps its entry. `update` leaves such a file alone.
- **After a crash** before the lockfile is saved, the new books are unmanaged files beside the
  old lockfile, and the item is still valid. Running the same `import` again takes a file at
  the right name if it has the right hash and metadata.

### Syncing books

Plain copies need nothing from the kind but a content hash and `Writer`. `convert = "kepub"`
makes KEPUBs with `kepubify`, named `.kepub.epub`, which is how a Kobo knows them. That whole
extension is kept when they are copied to another synced library. As with music, a book is only
converted again if its content changed, and metadata is written to the KEPUB that is there.

What a reader keeps for itself isn't synced:

- KOReader has reading progress in a `.sdr` folder beside a book by default, named after the file.
  `sync` never changes, moves, or removes it, so a book that is renamed loses its progress.
- A Kobo takes a book whose file was replaced for a new one, as calibre's driver says, and can lose
  the position and highlights. That can also happen if only the metadata changed.

So metadata is best settled, and books converted, before they are read.

### Still to decide

- **Joining items:** how do two items become one, if a book and its sequel were both imported before
  the first was made the series' item?

## Code

One Go binary, built without CGO.

```
cmd/jeeves/         command line
internal/core/      items, diff, review screen, names, safe writes, sync
internal/picture/   reading and scaling covers, for any kind
internal/fetch/     requests to metadata sources, with limits and a cache
internal/kinds/
  music/
  books/
```

Core never imports a kind, and kinds never import each other. `cmd/jeeves` hands
the kinds to core. The compiler enforces most of that, and a test the rest.

### Items

Core works with one plain type for every kind. Each item holds exactly one
kind.

```go
type Item struct {
	Path   string // the folder, relative to the library
	Fields Fields // name -> value
	Files  []File
}

type File struct {
	Key    FileKey
	Name   string
	Fields Fields // win over the item's
	Extra  []Extra
}
```

A value can also be `Data`, for content such as an image. It holds a hash to
compare, a label such as `600x600 JPEG, 81234 bytes` to show, and the content
itself only when it is about to be written.

Files are read one at a time, and each holds its own copy of the album's name, so
what is read goes in the file's `Fields`. Core compares the value that applies to
each file, and shows a change once when it is the same for all of them. `Extra`
holds what a file has outside the schema. Writing removes it, except for what the
desired item has in `Extra` too.

A field that has no value in the lockfile or overrides is removed from the files,
for every kind, so that unwanted metadata doesn't linger. An item with
`metadata = "none"` is no different: a value to keep has to be an override.

Core needs fields by name to apply overrides, compare, display, and save them.
Inside a kind, real types such as `Album` can be used for matching and
normalizing, then converted at the edge.

### Kinds

A kind has to do little, and can do more. Core asks with a type assertion whether
it implements each of the optional interfaces, and says "books can't be imported
yet" if one that a command needs is missing. So a new kind can start by only being
read, and nothing has to be stubbed.

```go
// Every kind.
type Kind interface {
	Schema() *Schema
	DefaultConfig() string // for `init`
	IsMedia(name string) bool
	Read(path string) (FileData, error)
	Hash(path string) (ContentHash, error)
}
```

| Optional interface | What it adds | Needed by |
|---|---|---|
| `Writer` | writes fields to a copy of a file | `fix`, `import`, `sync` |
| `Checker` | says before the review why a file can't be written | nothing, if missing |
| `Normalizer` | tidy-up rules, with warnings about what they drop, and calculated fields | nothing, if missing |
| `Completer` | what depends on the files themselves, such as covers and loudness | nothing, if missing |
| `Importer` | checks input files and describes their local metadata | `import` |
| `Source` | finding, fetching, and matching external metadata | metadata lookup during `import` and `update` |
| `Collector` | for a `Source` whose entries grow, such as series: keys for files, and that having only some parts is normal | nothing, if missing |
| `ArchiveConverter` | plans and makes archive-format copies, by what an input file holds | nothing, if missing |
| `Syncer` | converting, and adapting items to `[sync]` settings | `convert`, `[sync]` |

These are a starting point. The methods get settled in the step that first needs
them, and a method that only music would ever need is a sign that something is in
the wrong place.

- `Read` takes one file rather than the folder, because only the lockfile knows
  which files are managed and what their keys are.
- Core gives `Writer` a copy, and reads it back before using it.
- `Checker` is only asked about files that would be written. Without it, `fix` could stop after
  writing some of an item's files, at one that it can't write. `import` asks it too, so that an
  override can still solve it. For a file that gets converted, the conversion has a check of its own.
- `Completer` runs last, sees the folder as it is, and never uses the network. It
  returns files to add to the folder, such as a cover, and warnings. Kinds can
  cache the work that fills in their fields and decide when it applies to an
  archive copy.
- Copy-only sync uses the usual writer and requires a stable content hash.
- `Source.Fetch` returns an entry rather than an item, because an entry has parts,
  such as tracks, before anything says which files they are.

The schema lists a kind's fields and their types, which ones describe the whole
item, which are required, which are calculated or measured, and the settings
`[normalize]` accepts. Core rejects fields that aren't in it, which catches typos
in overrides and templates.

### Changes

A change is one of these. All of them are data that could be serialized, and never
display text. One renderer draws them for every command.

- **Set:** a field of the item or of one file, with its value before and after.
- **Drop:** a tag or picture outside the schema, which has no field to set.
- **Add:** a file added to the item's folder. It never replaces one that is there.
- **Rename:** a file, or the item's folder.
- **Edited:** a file that has its [ID](#file-ids), but other content. Only the lockfile changes.

Match quality, such as track lengths against the release, is evidence. It is shown
beside the changes but isn't one. So are the covers that weren't chosen.

The screen shows shared changes once, then per-file exceptions, then a count of what
is hidden. IDs, sort names, totals, and ReplayGain are hidden unless a value would be
lost. `--all` shows them.

### Safe writes

Copy to staging, write, verify, then rename over the original. A crash leaves
the old file or the new one, never a mix. Refuse files that changed since they
were read. Hold a per-item guard while writing. If another run is only reading the
item, wait for it for a few seconds. If it holds the item alone, fail right away.

The order is: add new files, save a changed lockfile, then changed overrides,
write the files, save their new hashes, then rename them. New files come first
because a cover file can hold what writing the others removes from them, or a
download that `fix` couldn't get again. After a crash, `fix` carries on from the
new lockfile if that was saved. If only the new files were added, they sit beside
the old lockfile, and running the same command again finishes the job. If that was
`update` and the metadata is the same, `fix` does, since the item has its cover file
now. After
`update --metadata`, `fix` would embed the new release's cover in the old one's
files instead. Writing music tags doesn't change the hashes, so there is nothing
to save for music. `rm` deletes the files first and changes the lockfile last, so
that it can be run again.

Renames are written to the item's `.jeeves/pending.toml` first and removed from
it once the lockfile is updated. They must handle files swapping names, and
changes of letter case on macOS, so every file first moves to a folder in
`.jeeves` and then to its new name. `pending.toml` says which of the two steps is
under way, which is enough to tell where each file is. If Jeeves is interrupted,
the next `fix` finishes them. Until then, `status` and `--dry-run` report the item
as interrupted.

Synced libraries are written in a simpler way, since they can be made again. See
[sync](#sync).

Copying a large video just to change its tags is slow, so Jeeves doesn't write
tags to video files. Their metadata lives in the file name and lockfile.
*(proposed)*

### Libraries and external programs

Use established programs for audio, and Go for the rest. Each program sits behind
one function, so it can be replaced.

| Job | Use |
|---|---|
| Reading tags, and writing MP3 tags and pictures | `go.senan.xyz/taglib`, which is TagLib as WebAssembly |
| Writing FLAC tags | `metaflac` |
| A FLAC's header and raw comments | `mewkiz/flac` |
| Decoding, checking, and encoding FLAC | `flac` |
| MP3 encoding, and decoding to check it | `lame` |
| Loudness | `rsgain` |
| Images | `image/jpeg`, `image/png`, and `golang.org/x/image/draw` |
| EXIF orientation of a JPEG | the `exif` package of `kovidgoyal/imaging` |
| Reading and writing TOML | `pelletier/go-toml/v2` |
| Editing overrides, keeping comments | `creachadair/tomledit` |
| Templates | `nikolalohinski/gonja/v2` |
| Renames that never replace a file, locks, filesystem types | `golang.org/x/sys/unix` |
| File names | `anyascii/go`, `golang.org/x/text` |
| Commands, flags, and their help | `peterbourgon/ff/v4` |
| Telling whether there is a terminal | `golang.org/x/term` |
| HTTP, JSON, EPUB | the standard library |
| EPUB to KEPUB | `kepubify` |
| KEPUB to EPUB, and EPUB 2 to 3 *(later)* | calibre |
| Video *(later)* | `mkvtoolnix`, `ffmpeg` |

Some of these fail quietly, so Jeeves checks for it:

- TagLib leaves frames it doesn't know, ID3v1, and APE tags, and doesn't report
  them, so those frames are removed without being shown. It also adds an ID3v1 tag to
  MP3s. So an MP3 is cut down to its audio before tags are written, and only the ID3v2
  tag is kept afterwards.
- TagLib ends a value at a NUL, so a FLAC with one is refused. It also changes the
  bytes of a picture in a tag that wrongly says it is unsynchronized, so a picture
  has to be in the MP3's tag exactly as TagLib reads it.
- `metaflac` keeps an ID3v2 tag in front, so that is cut off first. It converts text
  from the locale's charset unless told not to.
- `rsgain` leaves out files that it can't read, and still succeeds. Every file needs a
  line in its output. It doesn't notice damage either, so FLACs are checked with
  `flac --test`.
- `flac` makes a shorter file from a WAV that is cut, with only a warning. So any
  warning is an error, except the one about 24-bit and 32-bit WAVs with an old header,
  which are fine. It also warns about chunks that it doesn't know, unless it keeps them
  with `--keep-foreign-metadata`. `metaflac` removes them afterwards.
- `flac` can't show the MD5 of a FLAC whose header has none. To hash one, it
  is decoded and encoded to a temporary file, since it can't fill in the MD5 of
  what goes to a pipe. The file loses its name before `flac` gets it, so a
  stopped run leaves nothing behind.
- `kepubify` is only trusted with a book whose text and links come out the same. It can add a blank
  page in front, for a Kobo that gets the layout of the first page wrong. It also removes
  `U+FFFD`, which stands for text that was lost before, and repairs links that led nowhere.
- `tomledit` accepts keys that are there twice, so `go-toml` reads the text first.
- `ff` takes the `0` of `--dry-run 0` for the flag's value, and the word after
  `--metadata=`. So flags are put before the paths, with `--` between them, and an empty
  value is refused. Environment variables don't set flags, since a forgotten one could
  skip every review.

### Output

Follow what `diff`, `git`, and compilers already do:

- `-` for old values and `+` for new ones, each on its own line.
- `error:`, `warning:`, and `help:` prefixes. Help text is fixed; details go in
  the lines above it.
- Indent to show structure, never to line up columns. Don't truncate.
- Results go to stdout, and errors to stderr. Color is optional.
- Each step that reads or writes a file is a line on stderr, such as
  `compressing 03. Blue in Green.flac`. Measuring is one line for the whole item, since
  `rsgain` doesn't say which file it is at.
- Where covers compete, the review lists those that lost, largest first, with
  their sizes and where they are from. The same image in several places is listed
  once. After five, the rest are only counted, unless `--all` is set.
  Above them is the one that was used, unless it is among the changes.
- New covers are drawn below the changes, with the Kitty graphics protocol. This
  only happens if stdout is a terminal whose `TERM` is `xterm-ghostty` or
  `xterm-kitty`, and not inside tmux, screen, or Zellij. Everything else gets only
  the text, which says all that is needed.
  - An image is drawn once, however many files get it, in up to 12 rows. A command
    draws up to 6 and counts the rest.
  - What is sent is a PNG of up to 480 pixels that Jeeves made, in base64, so an
    image can't hold escape sequences. One that can't be drawn is left out.

```
Miles Davis/Kind of Blue (1959)
  album:
    - Kind Of Blue
    + Kind of Blue
  genre:
    + Jazz
  1-03 filename:
    - 3 blue in green.flac
    + 03. Blue in Green.flac

3 changes
```

This is a starting point, not a specification.

### JSON

*(later)* Until then, keep changes and errors as data that could be serialized.

`--json` has to be complete enough to build a web app on.

```sh
jeeves status --json                    # items that need attention
jeeves fix --json --dry-run ALBUM       # changes and their hash
jeeves fix --json --expect HASH ALBUM   # apply only if they still match
```

- Never prompts. When a choice is needed, it returns the options.
- Reports progress as one JSON object per line.
- Includes a format version.

## Testing

- **Settled:** running `fix` twice changes nothing the second time.
- **No hidden state:** deleting the cache and running `fix` changes nothing.
- **Portable:** a copied or moved item folder keeps its overrides.
- **No guessing:** renaming a file outside Jeeves gives an error and changes
  nothing. Restoring the name or running `jeeves rm` fixes it.
- **Offline:** the subprocess tests are built with the `testhooks` tag. Go links
  the CLI into the test executable, and each child runs its command entry point.
  The tag directs requests to MusicBrainz, the Cover Art Archive, and Hardcover to test servers. In
  any test, connecting to another machine is an error, also after a redirect.
- **Crashes:** killing Jeeves mid-write never damages a file, and the next `fix` or
  `sync` finishes the job.
- **Sync:** a library that was updated is the same as a new one, also from another synced
  library and after random changes. Changes to metadata, names, and covers never run an encoder. The
  source stays exactly as it was, and so do files that Jeeves didn't make.
- **Removals:** nothing is removed from a synced library unless the review named it, and
  a source that isn't mounted never removes anything.
- **Programs:** a `flac`, `kepubify`, `lame`, or `rsgain` that is missing, fails, or makes the wrong
  thing leaves nothing in the library.
- **Boundaries:** core doesn't depend on any kind, and an EPUB goes through the same code
  as an album.
- **Turnip:** dry-run Jeeves on albums turnip has settled. Each difference is
  either a bug or a deliberate choice.
- **KEPUB and EPUB 2:** importing either, made from a known EPUB, gives back the same
  text and links. Generate the books. Tests that need calibre are skipped without it, and the
  others use a program that stands in for it.
- **Obfuscated fonts:** a book that had them keeps working fonts after
  its metadata changes. Generate the books.

## Build order

Each milestone is usable or testable by itself. Stop after each one for review.

The first seven are done.

1. **Compare, without writing**, for one album and one EPUB.
2. **`init`, `status`, and `fix` for music**, with safe writes.
3. **`import`, `edit`, `update`, and `rm` for music**, with MusicBrainz.
4. **Cover art, ReplayGain, compression, and conversion** on import.
5. **`sync`**, converting to MP3, and filling a player with a part of the result.
   This completes the MVP.
6. **File IDs**, as described under [File IDs](#file-ids), in core and for music.
7. **Books**, as described under [Books](#books):
   1. Read and hash: a series as the item, the new fields, and the tidy-up rules. *(done)*
   2. Write: `fix` and `edit`, for EPUB 3 only. An EPUB 2 is an error that says to import it.
      *(done)*
   3. Import of new items with `--keep-tags`: refusing protected books, restoring obfuscated
      fonts, and turning KEPUBs and EPUB 2 into plain EPUB 3 with calibre. *(done)*
   4. Hardcover, and `update`. The shared client and its cache come first, and MusicBrainz moves
      to them. *(done)*
   5. Adding books to a series. *(done)*
   6. `sync`, with plain copies and then KEPUBs. *(done)*

   Done when a book can go from a download to a settled item, and on to a device.
8. **Later:** `--json`, comics, video, and a web app.

## Working on this

- Build one milestone at a time, and nothing marked *(later)*.
- If the right behavior isn't clear from this document or turnip, ask.
- If the code shows that the design is wrong, say so and update this document
  in the same change.
- Generate test media during tests. Never read or write a real library.
- Tests never contact real services. Use a local fake server. Every client that makes
  requests has to refuse to connect to anything but this machine in a test, as the one in
  `internal/fetch/transport.go` does. Another client can use its
  `Transport`.
- Every tool needed to build, test, or run Jeeves comes from the flake's dev
  shell. Don't rely on anything installed globally. The one exception is calibre on macOS,
  where nixpkgs marks it as broken, so it has to be on the `PATH` already.

### Dev shell

`flake.nix` is a minimal flake with flake-parts. Add a dependency only in the change
that needs it. It has Go with its linter and formatters, the programs that Jeeves runs
(`flac`, `kepubify`, `lame`, and `rsgain`), and Python with TagLib, to check written tags in tests.
`just` lists the recipes to build, test, lint, and format.

## Decisions

| Decision | Why | Instead of |
|---|---|---|
| New repo | Turnip's plans and screens are intertwined, and it keeps working meanwhile | Changing turnip in place |
| Go | Builds quickly, and the hard parts of audio are left to established programs | Rust, which the first version used |
| Programs for audio | They read every valid file, and are what results are compared with anyway | Go libraries, which can't read 32-bit FLACs, or CGO |
| Synced libraries can lose their copies | Making them again is cheap, and guarding them was a quarter of the first version | Journals and lists of what went missing |
| One binary | Same commands for every kind | A tool per kind |
| Metadata in each item folder | Folders can be copied and moved freely, with no IDs to track | One `.jeeves` per library, a database |
| Library found from the current folder | Nothing to configure, and familiar from Git | A config file listing libraries |
| Synced libraries point to their original | The archive needs no list of devices, and `sync` works from the current folder | The archive listing its destinations |
| Lockfile plus overrides | Separates what was fetched from what was chosen | Overrides alone, one combined file |
| Files found by name only | Predictable, and no hashing in everyday use | Falling back to hashes or embedded IDs |
| Fixed key per file | Readable, and works for every format | Overrides keyed by hash, name, or metadata ID |
| One plain item type | Core only needs named fields | Generics throughout core |
| One comparison | Less to learn and maintain | Separate tag, art, gain, and rename stages |
| Plain EPUB as the archive format for books | Works in any reader, and a KEPUB can be made from it again | Archiving KEPUBs as they are |
| EPUB 3 as the only version of EPUB in the archive | Every book is alike, and there is one format to write | Keeping the version that each book came in |
| calibre for KEPUBs and EPUB 2 | It is well tested on real books, and its text is checked anyway | Rewriting chapters ourselves |
| `sync` leaves reading progress behind | It builds a library, and books are converted before they are read | Moving KOReader's folders, or changing Kobo's database |
| IDs in files confirm a file, but don't find it | A name is predictable, and an edited file is still known | Searching a folder for an ID |
| A series of books is an item | Folders are natural to browse, and it works like an album | A folder for each book |
| Responses are cached for `import`, but not for `update` | Limits are low, but `update` is how corrections arrive | Caching everything for a fixed time |
| Jinja | Widely known, and easy to read in a path | `text/template`, expr, a custom format |

## Open questions

None of these affect the MVP.

- **Books.** The questions are listed under [Still to decide](#still-to-decide).
- **Comics.** Deferred. A series can be a folder of several files, and a
  collected edition a folder with one.
- **Adding files.** Does [adding books](#adding-books) work as it is for a new comic volume or
  episode?
- **Replacing files.** How does a better rip or a new edition take the place of a file, and keep
  its key and overrides?
- **Shared values.** Seasons of one show would each repeat its overrides.
