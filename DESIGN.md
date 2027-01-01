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
| Item | One folder with one metadata entry: an album, book, movie, or season |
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
fetched = 2026-12-24   # when these values were new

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

Books will use `epub-sha256` *(later)*. It covers every file in the EPUB, but leaves
out the `<metadata>` element of the package document. A book whose metadata was
edited in another tool is then a change to review, not a possible swap, and `sync`
doesn't convert it again.

Other hashes, and that of a FLAC without an MD5, need the whole file, which is
slow over a network, so they are only computed:

- during import, from the input, to find or cache its measurements, and again
  from the copy
- after Jeeves writes to the file
- for files whose size or modified time differs from the cache: by `sync`, and
  for MP3s and FLACs without an MD5 by `status` and `fix`

An item with no entry in any metadata source uses `metadata = "none"` and gets
its values from overrides. `import --keep-tags` makes one, and fills in its
overrides from the files' tags. *(proposed)*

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
- `--yes` never picks a match. Without an ID, it stops with an error.
- Every file has to match a part of the entry. Parts without a file are a
  warning.
- Other files in the input, such as logs and cue sheets, are copied too, except
  hidden ones such as `.DS_Store`.
- An item's folder that already exists is an error, which an override can solve as
  described above. Input that has a `.jeeves` folder is always refused, since
  copying it by hand keeps its overrides.
- Input that is in a synced library, or that holds one, is refused, so that a
  converted file never replaces an original. So is a `--cover` file in one. A file
  copied out of one can't be recognized.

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
  are `mp3-v0` to `mp3-v9`, after LAME's `-V` option. Files that it doesn't
  apply to, such as MP3s, are copied.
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
| Its size or time isn't the recorded one | read, to see which of these it needs |

An item is the same one as before if it is from the same folder of the source. If
that folder is gone, it is the one with exactly the same audio, so renaming an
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
and its audio still says which copy that is.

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
under `import`. The first `fix` of an album from turnip makes the first five
changes. After that it stays settled.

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

*(later)* The archive format is plain EPUB. `import` makes two changes to a book
to get there. Like other format conversion, they never happen in `fix`. They run in
staging, and the input is left alone.

**KEPUB.** Kobo's version of EPUB adds markup for its own reader. `import` accepts
`.epub`, `.kepub`, and `.kepub.epub`, and always saves a book as `.epub`. It detects
a KEPUB by the book's contents, not the file name, and undoes only this:

- `<span class="koboSpan" id="kobo.N.N">` is unwrapped. If the span has other
  classes or attributes, it stays and only Kobo's are removed.
- `div#book-columns` and `div#book-inner` are unwrapped.
- `<style>` elements with the ID or class `kobostylehacks` are removed.

The text of every chapter must be the same before and after, and every link must
still have its target. Otherwise the import fails.

This list is what `kepubify` adds to match Kobo's own files. It still needs a
check against real Kobo books, which may contain more.

**Obfuscated fonts.** Some books scramble their embedded fonts with one of two
standard methods, IDPF's or Adobe's. `import` restores them:

- The key comes from the book's identifiers, so this happens before any metadata
  changes. Changing an identifier first would break the fonts for good.
- For IDPF's method, it is the identifier marked as unique, without white space.
  For Adobe's, it is the UUID, which may be a different identifier: one with the
  scheme `UUID`, or starting with `urn:uuid:`. If the one needed is missing or
  isn't valid, the import fails and says so.
- Each restored font must start with a valid font signature. Otherwise the import
  fails.
- The font's entry is removed from `META-INF/encryption.xml`, and so is the file
  once it has no entries left.
- Any other kind of entry means that the book is protected. The import fails and
  says so plainly, since Jeeves doesn't remove DRM.

**Metadata.** Whatever is outside the schema is removed, except what the EPUB format
requires.

**What works today.** Jeeves reads an EPUB's metadata, hashes its content, and shows
what `fix --dry-run` would change. The schema has the title, author, series, series
index, date, publisher, language, and description. Nothing is written yet, and books
can't be imported or updated.

**To decide before building the rest:**

- **Source.** Import starts with the metadata in the EPUB. Which online source comes
  next, if any?
- **Fields.** Are subtitles, ISBNs and other identifiers, translators and other
  contributors, or more than one series needed? Are there names for sorting, and are
  they written to the file?
- **Tidy-up rules.** What does `fix` correct, and how do EPUB 2 and EPUB 3 differ in
  what they require and what readers use?
- **Names.** The default is `Author/Title/Title.epub`. Is the series part of the
  path? How are two editions of one title kept apart?
- **Covers.** Are they replaced, resized, and shown in the review, as for music?
- **Matching.** What makes an imported book the same as one in the library?
- **`sync`.** Plain copies come first. Is converting to KEPUB for a Kobo needed soon?
- **Real Kobo books.** The list under KEPUB needs a check against a few without DRM.
  Tests still use generated books only.

## Code

One Go binary, built without CGO.

```
cmd/jeeves/         command line
internal/core/      items, diff, review screen, names, safe writes, sync
internal/picture/   reading and scaling covers, for any kind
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
Inside a kind, real types such as `Album` and `Book` are used for matching and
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
| `Normalizer` | tidy-up rules and calculated fields | nothing, if missing |
| `Completer` | what depends on the files themselves, such as covers and loudness | nothing, if missing |
| `Importer` | checks input files and describes their local metadata | `import` |
| `Source` | finding, fetching, and matching external metadata | metadata lookup during `import` and `update` |
| `ArchiveConverter` | plans and makes archive-format copies | nothing, if missing |
| `Syncer` | converting, and adapting items to `[sync]` settings | `convert`, `[sync]` |

These are a starting point. The methods get settled in the step that first needs
them, and a method that only music would ever need is a sign that something is in
the wrong place.

- `Read` takes one file rather than the folder, because only the lockfile knows
  which files are managed and what their keys are.
- Core gives `Writer` a copy, and reads it back before using it.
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
| EPUB to KEPUB *(later)* *(proposed)* | `kepubify` |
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
  The tag directs MusicBrainz and Cover Art Archive requests to test servers. In any test,
  connecting to another machine is an error, also after a redirect.
- **Crashes:** killing Jeeves mid-write never damages a file, and the next `fix` or
  `sync` finishes the job.
- **Sync:** a library that was updated is the same as a new one, also from another synced
  library and after random changes. Changes to metadata, names, and covers never run an encoder. The
  source stays exactly as it was, and so do files that Jeeves didn't make.
- **Removals:** nothing is removed from a synced library unless the review named it, and
  a source that isn't mounted never removes anything.
- **Programs:** a `flac`, `lame`, or `rsgain` that is missing, fails, or makes the wrong
  thing leaves nothing in the library.
- **Boundaries:** core doesn't depend on any kind, and an EPUB goes through the same code
  as an album.
- **Turnip:** dry-run Jeeves on albums turnip has settled. Each difference is
  either a bug or a deliberate choice.
- **KEPUB** *(later)*: importing a KEPUB made from a known EPUB gives back the same
  text and links. Generate the books.
- **Obfuscated fonts** *(later)*: a book that had them keeps working fonts after
  its metadata changes. Generate the books.

## Build order

Each milestone is usable or testable by itself. Stop after each one for review.

The first five are done.

1. **Compare, without writing**, for one album and one EPUB.
2. **`init`, `status`, and `fix` for music**, with safe writes.
3. **`import`, `edit`, `update`, and `rm` for music**, with MusicBrainz.
4. **Cover art, ReplayGain, compression, and conversion** on import.
5. **`sync`**, converting to MP3, and filling a player with a part of the result.
   This completes the MVP.
6. **Books**, once the questions under [Books](#books) are settled: safe writes and
   `fix`, then `import` of plain EPUBs, restoring obfuscated fonts, turning KEPUBs
   into plain EPUBs, and `sync`. An online source comes last. Done when a book can go
   from a download to a settled item, and on to a device.
7. **Later:** `--json`, comics, video, and a web app.

## Working on this

- Build one milestone at a time, and nothing marked *(later)*.
- If the right behavior isn't clear from this document or turnip, ask.
- If the code shows that the design is wrong, say so and update this document
  in the same change.
- Generate test media during tests. Never read or write a real library.
- Tests never contact real services. Use a local fake server. Every client that makes
  requests has to refuse to connect to anything but this machine in a test, as the one in
  `internal/kinds/music/transport.go` does.
- Every tool needed to build, test, or run Jeeves comes from the flake's dev
  shell. Don't rely on anything installed globally.

### Dev shell

`flake.nix` is a minimal flake with flake-parts. Add a dependency only in the change
that needs it. It has Go with its linter and formatters, the programs that Jeeves runs
(`flac`, `lame`, and `rsgain`), and Python with TagLib, to check written tags in tests.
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
| Jinja | Widely known, and easy to read in a path | `text/template`, expr, a custom format |

## Open questions

None of these affect the MVP.

- **Books.** The questions are listed under [Books](#books).
- **Comics.** Deferred. A series can be a folder of several files, and a
  collected edition a folder with one.
- **Adding files.** How does an existing item gain a new comic volume or
  episode?
- **Shared values.** Seasons of one show would each repeat its overrides.
