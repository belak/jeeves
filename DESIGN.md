# Jeeves design

Jeeves is a command-line tool that keeps folders of media matching their
metadata. It imports music, books, and eventually video into a tidy archive,
and builds smaller converted copies for players and e-readers.

Status: the first five milestones are built. Anything marked *(proposed)* fills
a gap and hasn't been discussed in detail.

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
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ '%02d' | format(number) }}. {{ title }}{% if compilation and artist %} ({{ artist }}){% endif %}"
ascii = false   # true spells names without accents or other scripts
```

A synced library also has `sync_from`, and can have `convert` and `[sync]`. See
[sync](#sync).

As in turnip, `ascii` changes names but not tags: `Ágætis` becomes `Agaetis`.

Templates use Jinja syntax through MiniJinja. Each level is rendered and made
safe separately, so a `/` in a title can't create a folder. Field names not in
the schema are errors, even in a branch that isn't taken. Folder templates can
only use fields that describe the whole item, and none can use what is measured,
such as ReplayGain. A field the item doesn't have is
empty, and a name that comes out empty is an error. So is a missing field that
the kind requires, such as a title, since `03. ` isn't empty but is still wrong.
Two files with the same name are an error too. Templates should stick to values,
`if`, and simple filters. The file extension is added automatically.

### lock.toml

Written only by Jeeves, never by hand. It holds the metadata source's values
*before* normalizing, so a change to the tidy-up rules can be applied without
fetching anything.

```toml
version = 1
metadata = "musicbrainz:7e2d1c3a-..."
fetched = 2026-12-24   # when these values were new

[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"

[file."1-03"]
name = "03. Blue in Green.flac"
hash = "flac-md5:60303ae22b998861bce3b28f33eec1be"
metadata_id = "..."
title = "Blue in Green"
artist_credit = ["Miles Davis"]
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
overrides use to refer to the file.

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
`update` for overrides that are no longer needed. It keeps comments and formatting
when it does.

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

[names]                 # what templates see; tags keep the real value
album = "Cross"

[file."1-03".names]     # the same for one file, such as an overlong title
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
symlinks. `[names]` is copied along with its comments, rather than set to the
defaults, so that a layout or `ascii` carries over. `convert` and `[sync]` aren't
set, but commented lines offer what the kind has of them. These lines aren't copied
from a synced library, even with another value or beside the names, so they are there
only once.

Comments after the last key of `[names]` are copied too, except those directly
above the next table with a blank line before them.

A synced library can't be inside the library it syncs from, hold it, or be the same
folder. The same goes for every library further up, when that one is a synced
library itself, as far as they can be reached. A `sync_from` that leads in a circle
is an error. This is checked again whenever the synced library is used, since
`sync_from` can be edited. `init --from` also refuses a folder that has any other
library below it, but only then, since it has to look through every folder. It
skips folders that it isn't allowed to read.

Symlinks and letter case don't matter, and neither does mounting a whole library in
a second place. A subfolder of a library that is bind-mounted elsewhere isn't
noticed here, so `sync` compares the folders of both libraries.

### status

Changes nothing and uses no network. It gives one summary per item; `fix`
shows the details. An item with an error doesn't stop the others, here or in
`fix`, but the exit code is 1. A folder below the given one that the user isn't
allowed to read is left out with a warning, and so is one with a `.jeeves` folder but
no lockfile, here and in `fix`. An item inside another one stops the command.

In a synced library, it says what `sync` would do:

- There is one line for each item that `sync` would change, in the words of its
  review, which shows more with `sync --dry-run`. Errors and warnings are those of
  `sync` too, including what an interrupted run left and [lost items](#lost-items). It doesn't
  look for the encoder.
- A path narrows this to the items in it, or the one that it is in. Errors of items that
  aren't here yet are always shown.
- If there is no library at `sync_from`, as when a disk isn't mounted, only the files
  here are compared with their manifests. A warning says so, and the names of files that
  were edited or deleted are listed. The exit code is only 1 if there is an error.
  If the source is there but `sync` would refuse it, that is an error, and the files here
  are checked in the same way.
- It never keeps `sync` waiting for long, since it only locks the library while it reads the
  manifests. If a `sync` is running then, or changed something by the end, it says that and
  stops.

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
#= album = "Kind of Blue"   # from musicbrainz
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
  have, and says how many files it is for, so `--dry-run` doesn't need to do it.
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
items that disagree would otherwise rename it back and forth.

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
from that library, much like a Git clone pulls from its origin:

```sh
cd /Volumes/IPOD/Music
jeeves sync
```

```toml
version = 1
kind = "music"
sync_from = "/path/to/music"
convert = "mp3-v0"

[sync]
cover_size = 500
cover_file = true

[names]
path = [
  "{{ albumartist }}",
  "{{ album }}{% if year %} ({{ year }}){% endif %}",
]
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ '%02d' | format(number) }}. {{ title }}"
```

`convert` can be left out, and its values depend on the kind. For music they are
`mp3-v0` to `mp3-v9`, which are the qualities of LAME's `-V` option, from the best to
the smallest. See [MP3s for synced libraries](#music). `[normalize]` is an error here, since field values come from the
other library, normalized already.

`[sync]` can be left out too, and holds settings that the kind declares. They apply to
every item, whether its files are converted or copied. For music they are about
[covers](#music). It is an error in a library without `sync_from`.

Everything in the library is synced. It has its own templates, so a device can
use a different layout. `jeeves sync --from DIR` uses another path once, for
when the library is mounted somewhere else.

| | Library | Synced library |
|---|---|---|
| Holds | The archive | Converted copies |
| Metadata comes from | Lockfiles and overrides | The library it syncs from |
| If lost | Real loss | Run `sync` again |
| Commands | All except `sync` | `sync` and `status` only |

- `sync` only writes to a synced library, and never changes the one it reads.
- `import` refuses files from a synced library. See [import](#import).
- A [manifest](#manifests) in `.jeeves/` records each item's final field values and
  what each file was built from. Items have no lockfiles or overrides of their own.
- A file is rebuilt when its source content or conversion settings change.
  A metadata change only rewrites tags. Converted files are never compared
  with a fresh conversion.
- A converted file is tracked by its source's hash and the conversion settings, so
  its own hash may change when it is rebuilt.
- Files that `convert` doesn't apply to, such as lossy music, and all files when it
  isn't set, are copied. An item can have both kinds. Setting `convert` doesn't change
  files that are copied anyway, except for defaults that depend on it, such as the size of
  [covers](#music).
- The encoder version is recorded, but a new version doesn't trigger a rebuild. The
  encoder is only needed if something has to be converted. If it can't be run then,
  `sync` stops before the review.
- Files the manifest doesn't list are left alone.
- Copies that were edited, replaced, or deleted are put back as they should be, and
  the review says so, since someone may have done that on purpose.
- An item is synced as `fix` would leave it, even if `fix` hasn't run yet. One that
  `fix` would refuse is an error.
- Only the files in the lockfile are synced, and not logs or cue sheets. The one
  exception is what a `[sync]` setting asks for, such as `cover_file`.
- A copy holds the same fields and pictures as `fix` would write, although a kind can
  store them in another form, and `[sync]` can change them.
- Another library below either of the two is left out, with a warning if it is in the
  source.
- A synced library for a Kobo could convert EPUB to KEPUB by running `kepubify`.
  *(later)* *(proposed)*

The review has one line per item with how many files get each kind of change, such as
"convert 2 files to mp3-v0", and the names of others that are added, such as a cover
file. What loses something comes first: changes made to the copies that are undone, and
files that are removed. Items with any of these are listed before all others, with the
names of those files below. [Items that are removed](#items-that-move-or-are-gone) are at
the very top. After the items come the totals and the size of the files
that are read from the source, which says "before converting" if any are converted, and
the `[sync]` settings if there are any. `--all` also shows the changes to items that were
synced before field by field, which a line at the end mentions if there are any. One
question covers everything. Warnings about the source's own items, such as files that aren't in a
lockfile, are left to `status` there.

These are errors for the item, or for all of the items involved, and the others are
synced anyway:

- A file can't be converted, such as surround sound to MP3.
- Two items need the same folder, an item needs that of one that stays, or two files need
  the same name, as `01.flac` and `01.mp3`
  do when both become MP3s. Names that differ only
  in letter case or Unicode form count as the same everywhere, so that the result
  doesn't depend on the filesystem and can be copied to any other.
- Something that isn't in a manifest has the name of the item's folder, or the new name
  of one of its files. It is never replaced or added to. A folder with nothing but
  [junk](#devices) is removed instead.
- A copy was replaced by something that isn't a regular file.
- A folder above it is a link, a file, or in another library.
- `fix` is changing the item, or was interrupted.
- It holds another item. The inner one is synced as usual.

These stop `sync` before it copies anything:

- The source is missing, isn't the root of a library, holds another kind, or has no
  items that can be read.
- A folder is in both libraries, which happens if it is mounted in a second place.
- A manifest can't be read, or two have the same source.
- Nothing in the source has any content of the items here, and some of these would be
  removed or replaced. It is probably the wrong library, whatever its folders are called,
  so nothing is copied from it either. To sync from it anyway, use a new synced library.
  If an item with an error is in the folder of one here, and nobody knows what it holds,
  `sync` goes on, but nothing here is removed or replaced then.
- A folder in the source can't be read because of anything but its permissions, such
  as a failing disk.

A folder in the source that the user isn't allowed to read, such as `lost+found`, is
left out with a warning. Items that were synced from it before are kept, and it can keep
others from being [removed](#items-that-move-or-are-gone).

What is done first frees space and folders for the rest: items are removed, then folders
move, and then files are written.

Nothing is written to the source. Jeeves's cache is only read, by `status` too, if it is in
any library, such as the one here or one further up a chain.
An item is locked while it is read, and while each of its files is copied to staging or
converted, in a way that lets others read it too. A command that changes the item, such
as `fix`, waits up to five seconds for that lock, and then fails for this item. That can
happen with a slow device, or while an album is converted. If the item does change in
between, it is an error for the item.

The files of all items are spread over the cores, in order, so that an item gets
finished before many others are begun. If one file fails, the rest of its item is
skipped, and the other items go on. Files such as a cover come before the item's own.
Each item is put together in `.jeeves/staging`, its files are read back and checked, its
manifest is saved, and then its folder is moved into place in one step. After a crash, a
manifest whose files are still in staging is dropped by the next `sync`, along with the
rest of staging, and the item is made again. The same goes for an item that was synced
before, as long as nothing in its folder has changed. See [updates](#updates). Empty
folders above it stay, since they could be someone else's. If the move fails without a
crash, only the folders made for it are removed. Finished items are left as they are.
Only one `sync` can run in a synced library at a time, including a dry run and the time
spent at the question.

`.jeeves/syncing` is there from the first change until a run gets to its end, also if some
items failed. A run that had to [stop](#devices) didn't get there. The next `sync` that does
removes it. Before that, it writes `.jeeves/failed.toml`, unless nothing in there changed. That
lists the items of the source that have an error, with their content if that is known, and
folders there that could hold an item without being one. It also lists the items here, to
notice [lost ones](#lost-items). Both files are also for libraries that
[sync from this one](#manifests).

#### Updates

An item that was synced before is compared with its manifest, file by file:

| Situation | What happens |
|---|---|
| Its source's content or how it is made differs | copied or converted again |
| Its fields or pictures differ | a copy of the file here gets new tags |
| Only its name differs | renamed |
| It is new, or was deleted here | copied or converted |
| It is gone from the source's item | removed |
| Its size or time isn't the recorded one | read, to see which of these it needs |

- A file is found by its key, or else by the content it was made from. So files that
  only got another key aren't made again.
- A copy whose size or time changed has all of its content checked: a FLAC is decoded
  and compared with the MD5 in it, and an MP3's audio is hashed. One that is damaged or
  has other content is made again. Without `flac`, a touched FLAC is an error for the
  item. A copy with the recorded size and time isn't read, so damage there isn't noticed.
- If only the manifest is out of date, such as a time in it, `sync` saves it without
  asking. The files are the same.
- Both sides are checked again before writing. If the source or one of the copies changed
  since the review, or something is in the way by now, it is an error for the item.

An item goes from its old state to the new one as a whole. Everything that has to be
written is finished and checked in staging, together with the new manifest and a list of
what happens to the old files. Until then nothing in its folder changes. Then its part of
staging moves to `.jeeves/pending/N` in one step, and only renames are left:

1. Old files that lose their name move to a folder in there, as for
   [renames](#safe-writes).
2. Those that stay get their new names.
3. The new files get theirs. One that replaces a file of the same name does so in one
   step, so most updates never leave a gap.
4. The new manifest is saved, and the folder is deleted, with the old files in it.

After a crash, the next `sync` finishes this before anything else. It doesn't need the
source for that, and nothing is converted again. While `.jeeves/pending/N` holds a
manifest, the one that it replaces doesn't count, and a dry run reports the item as
interrupted. These are errors that only the one item has to wait for:

- An old file isn't what it was when the update began, so someone changed it since the
  crash. The list has the size and time of each to tell, and times are compared as for
  [devices](#devices). Nothing is changed until the file is moved or deleted. Old files that are already out of the way or replaced don't matter.
- Something new is in the way of a file, until it is moved or deleted.
- The folder in `.jeeves/pending` is damaged. The error says to move it and the item's
  folder out of the library, and then the item is made again from the source. Without
  moving the item's folder, new files that already got their places could be in the way.
  A removal that got as far as deleting the item's manifest is finished anyway, since its
  files are out of the way by then.

Items are updated at the same time, since each only touches its own folder. Only making
folders that are missing is done for one at a time.

An update needs free space for all files of the item that are written, also if only their
tags change. The old ones are deleted once the new ones are in place. That can be several
items at once, one for each core at most, or fewer if there isn't enough
[space](#devices).

#### Items that move or are gone

An item's folder here changes with its metadata, the templates, and `ascii`. Its folder in
the source changes when `fix` or the user renames it. Neither makes a file again: the
folder here moves with everything in it, also the user's own files, as in `fix`. If more
than that has changed, the item is updated in its new folder afterwards. If that fails, it
has moved anyway.

Which item of the source is which one here is decided in this order:

1. The one with exactly the same content, whatever its folder is. If several items on
   either side have that, as duplicates do, those that are still in the same folder belong
   together. If more than one is left on a side after that, nothing is guessed.
2. The one in the same folder of the source, whose letter case and Unicode form don't
   matter. If it has none of the same content, it replaces the item here, and the files
   that the user put beside it stay. But if an item with an error took the folder of the
   one with exactly the same content, neither changes until that error is fixed.

The others here are gone, and the others in the source are new. So an item that got other
content and moved at the same time is removed and made again. An item in the source with an
error takes no part in this. The one here that was made from its folder is kept, unless it
is found somewhere else.

An item that is gone from the source is removed: the files in its manifest, whether they
were edited or not, and the manifest. Folders are removed only if nothing is left in them
apart from [junk](#devices): the item's own, and those above it, as in `fix`. Files that Jeeves didn't make stay, and so
does the folder, with a warning. After that it is like any other folder from someone else.

The review has a line for each item that is removed, before everything else, and names the
files in it that were edited here. The question says how many there are. To not lose items
by mistake:

- An item is only gone if its folder in the source is, or if that holds another item. If
  the folder is there without being an item, the item is kept, with a warning. The folder
  doesn't count if all that is in it are folders, and items below those.
- If the nearest folder above it that is still there is empty apart from hidden files, or
  isn't a folder but a link, the item is kept, with a warning. That is how a disk looks
  that isn't mounted. Deleting that folder in the source confirms that the item is gone.
- An item in the source that has an error, for whatever reason, keeps all items here that
  it has any content in common with, with a warning. Its content is all that its lockfile
  names and all media in its folder. If either can't be read, or a file is missing, it could
  be any item, so none are removed in that run. It doesn't matter which folder it is in, or
  whether it was synced before.
- A folder in the source that has a `.jeeves` folder without a lockfile is an item with an
  error here, and nobody knows what it holds. That doesn't change anything for other
  commands, or for an item that this folder is in or that is in it.
- If a folder in the source can't be read, no items are removed in that run, with a warning
  that names it, since a missing one could have moved there. The only exception is
  `lost+found` at the top of the source.
- An item that is replaced, so that none of its content stays, counts as removed in all of
  this. The review says so before the others, and if it has to be kept, that is an error
  for the item that would replace it. If only some of its content goes, an item with an
  error that could hold that has the same effect, but a folder that can't be read doesn't.
- `--yes` isn't enough to remove or replace more than half of the items. Without it, the
  usual question is.
- After the question, everything that this depends on is read again: the folders of the
  source, and what every item in it holds. If any of that is different, nothing is done. That
  is so whenever items are removed or moved in the source, or lose any content, even if
  that is only one file. If only a copy has
  changed, or something is in the way, it is an error for the item, and for those that need
  its folder. New errors keep items from being removed like those before.
- If the folder of an item here is a link, or below one, that is an error before the review,
  and the item isn't removed.

Items can need folders that others leave, as when two of them swap. So all folders that
move first go to `.jeeves/pending/moves`, and then to their new places. `moves.toml` in
there lists them, with their folders in the source, and which of the two steps is under
way. After a crash, the next `sync` finishes this before it needs the source. If something
new is in the way by then, the folder goes back to where it was. If that is taken too, it
stays in `.jeeves/pending/moves`, and each `sync` tries again and says so. If the item's
manifest was damaged or deleted in between, its folder still gets to its place, but is like
one from someone else then. The error says to move or delete it, so that the item is made
again. A damaged `moves.toml` stops `sync`, and says what to do. An item is
removed like files in an [update](#updates), so its files move out of the way first, and
one that was changed since a crash isn't deleted.

A parent folder that differs only in letter case is renamed if all items in it agree on the
new spelling, and nothing else is in it. Otherwise it keeps the one it has, on a filesystem
that ignores case.

#### Lost items

A failing disk can leave out files of a folder without an error, and a manifest that is gone
looks like an item that was removed. So `failed.toml` lists every item that should be here:
the number of its manifest, its folders here and in the source, and the content that it was
made from. An item whose manifest is gone although it is in that list is lost.

- `sync` and `status` name each lost item in a warning. As long as there is one, no other
  library can [sync from this one](#manifests), so nothing is removed there because of it.
- An item isn't lost any more when its manifest is back, or when `sync` made it again. That is a
  new item with the same content, or one from the same folder of the source with some of it.
  Each new item only counts for one lost item.
- If a run can't do that, as when a disk of the archive isn't mounted or the item is gone from
  there, `sync` asks whether to forget the lost items, before the review. The
  default is no. A yes counts at once, whatever happens to the other changes. `--yes` never
  answers this, and only the warning is shown then, or without a terminal.
- An item that is removed leaves the list before the first file is touched, so an interrupted
  removal is no loss. Other changes are only listed at the end of a run. A new item never gets
  the number of a lost one.
- If the list itself is damaged or missing, nobody knows whether something was lost. That is
  the same as a loss: there is a warning, no library can sync from this one, and `sync` asks
  whether to go on as if nothing was lost. Until then the list isn't written. The first run
  writes it before it makes any item, so only a library without manifests can lack it.

#### Devices

SD cards, USB sticks, and players mostly have FAT32 or exFAT, which can do less than other
filesystems:

- **Times** are in steps of 2 seconds on FAT and of 10 milliseconds or 2 seconds on exFAT,
  but Linux can show finer ones until the disk is mounted again. So a file there whose time is
  within 2 seconds of the recorded one counts as the same. Everywhere else, the time has to
  be exactly that. If all times shift, as with another time zone or daylight saving, the files
  are read once, and the new times are recorded.
- **Inodes** are made up by Linux there, and so is the time of the last change. To find out
  whether a file changed since it was read, only its size and its time in steps of 2
  seconds count on FAT and exFAT. Everywhere else, all of it does.
- **FUSE** mounts count as everywhere else in both, whatever is on the disk, since the system
  doesn't say what that is.
- **Names** that differ only in letter case or Unicode form are the same file, whatever
  form the disk stores. `[names]` never makes one that FAT forbids. A disk that is mounted
  without UTF-8 names can refuse some, which is an error for the item.
- **Missing abilities**: without locks, or a way to flush files, `sync` goes on. If a rename
  can't refuse to replace something, that is checked right before. FAT32 can't hold files of
  4 GB or more, which is an error for the item.

**Space.** The review says about how much space is needed and how much is free. What counts
is the worst moment with one item at a time: removals come first, then items that get
smaller, and an item's old files only go after the new ones are there. The size of files
that are converted, or that get other tags or pictures, is an estimate. If that doesn't fit,
there is a warning. What is certain is only the content of copies, such as their audio, without
tags and pictures, a quarter of the size of converted files, and all of those that are put
beside them. If not even that fits, `sync` stops before the question. If a filesystem doesn't
say how much is free, or says that it has no blocks at all, none of this is checked. An item is only begun if there is room for it beside those under way, or if it is
the only one.

**A full disk** stops `sync` with one error, and so does one that can't be written to any
more, or a source that isn't there any more or can't be read. That is found out after any
error, by writing a small file here, and by reading the source's `library.toml` and one of its
media files from the disk, since the system remembers folders and files for a while after a
disk was unplugged. If that file can't be read, up to four others are tried, from all over the
library. One that can is enough, so a single bad file is only an error of its item, and only
if it has to be read. The source is also read like that before the review, and after the question
before anything is removed. Finished items stay, and the others are as they were or get finished by the next
`sync`. The library still counts as interrupted then. No folder above `.jeeves` is made, so
that nothing ends up in the folder where an unplugged disk was mounted.

**Junk** is what systems create by themselves: `.DS_Store`, `Thumbs.db`, `desktop.ini`, and
`._*`, in which macOS keeps what FAT can't store. It doesn't count as the user's, and is only
removed along with a folder that is empty otherwise, also by `fix`. In a folder with other
files of the user, or of an item, it stays.

#### Manifests

There is one for each item, `.jeeves/manifest/N.toml`. `N` only makes the name unique. A
new item gets one that is neither here nor in `.jeeves/pending`.

```toml
version = 1
source = "Miles Davis/Kind of Blue (1959)"   # its folder in the other library
path = "Miles Davis/Kind of Blue (1959)"     # its folder here

[item]   # final values, including calculated and measured ones
album = "Kind of Blue"
year = 1959
cover = { hash = "md5:0cc1...", label = "600x600 JPEG, 81234 bytes" }

[names]   # from the overrides, for this library's templates
album = "KoB"

[file."1-03"]
name = "03. Blue in Green.flac"
source = "flac-md5:6030..."   # content it was made from
hash = "flac-md5:6030..."     # its own content
made = "copy"                 # or the value of `convert` it was made for
size = 23817204
modified = [1798229824, 123456789]   # seconds and nanoseconds

[file."1-03".fields]   # these win over the item's, and an empty one hides it
title = "Blue in Green"
number = 3

[added."cover.jpg"]   # a file beside the item's own, as a [sync] setting asks for
hash = "md5:77ab..."
size = 912345
modified = [1798229824, 123456789]
```

A converted file also has `encoder = "LAME 4.0"`, which is only information. Its `hash`
is that of the MP3, and its `source` that of the FLAC.

A file's `extra` lists pictures that it holds outside the schema, and
`[file."KEY".names]` holds its own overrides for names.

A manifest is refused if a name in `[added]` is that of another file in it, also if
only letter case or Unicode form differ.

- **The source or the settings changed** if the values, names, `source` hashes,
  `made`, or added files worked out now aren't those in the manifest. The `[sync]`
  settings themselves aren't recorded, so changing one only matters to items that it
  makes a difference to.
- **A file has to be made again** only if its `source` or `made` differs. For
  anything else, such as another `cover_size`, writing its tags is enough.
- **A copy was edited** if its fields or its own hash differ, or the hash of an added
  file. It is only read when its
  size or time isn't the one recorded. What was read is recorded then.
- **An item moved** in the source if the one with the same content is in another folder
  than its `source`, and here if `path` isn't the one worked out now.
- **Another library can sync from this one** with the values and `[names]` here, and the
  files themselves.

**Syncing from a synced library** works the same way, so albums can be encoded
once and then copied to each device:

```
music (FLAC) -> music-mp3 (MP3) -> iPod
                                -> DAP
```

- `sync` only looks at the library named in `sync_from`. It never follows that
  library's own `sync_from`, so update `music-mp3` first, then the devices.
- Field values, `[names]` overrides, covers, and ReplayGain come from the manifests of the
  library being read, so the archive doesn't have to be available. Names come from the
  templates here. Only what is in a manifest there is an item.
- MP3s are copied, and only get other tags if `[sync]` asks for that, or if `convert` is
  set, which makes covers over 500 pixels smaller by default. FLACs can be converted here.
  A file that was converted there is never converted again, so if `convert` names
  something else here, a warning says that it has no effect on those.
- The manifest here has the `source`, `made`, and `encoder` of the one there. So a file has
  the same identity as if it was made from the archive, and `source` isn't the content of
  the file that it was copied from. An item is still the same one when the archive renames
  it, when the library between is made again from nothing, and when `sync_from` is changed
  from one of them to the other. If an MP3 there was made again from the same FLAC with the
  same `convert`, it isn't copied again, although its own hash can be another one. With
  another `convert`, it is.
- `cover_size` makes covers smaller from those embedded there, which can be small already.
  They never get larger. `cover_file` uses the cover file that `sync` made there, and
  copies it as it is if it is small enough. So a picture isn't compressed again if both
  libraries have the same size. If the library there has a larger one, pictures that are
  too large here are compressed twice, first there and then here. If it has a smaller one,
  the device gets the smaller pictures. If `cover_file` isn't set there, a warning says
  that there is nothing to copy.
- All rules about items that [move or are gone](#items-that-move-or-are-gone) are the same.
  What an item with an error could hold is what its manifest says. The one difference is an
  item that has no manifest there, but whose folder is still there. If the folder has no media
  at any depth, only files of the user were left in it, so the item is gone. If there is any,
  or a link or something that can't be read, the item is kept with a warning, since a lost
  manifest looks the same.
- An item that the library there couldn't get itself isn't gone, so `failed.toml` there
  counts like an item with an error. It is passed on to the next library.
- A library that was made again from nothing doesn't know what was in the archive before. So
  `failed.toml` also lists these folders of an archive, with `folder = true`. They only keep
  whole items from being removed, not single files:
  - One that can't be read, except `lost+found` at the top. Nobody knows what it holds, so no
    items are removed.
  - One with media that isn't an item or in one, since it can have lost its `.jeeves` folder.
    It keeps the items that have any content in common with its files. Files that are damaged
    are left out, and if one can't be read, no items are removed.
- Some of what keeps an item when syncing from the archive itself is lost if the library
  between was made again from nothing in the meantime. It can't be told apart from ordinary
  leftovers, which would keep items from being removed for good:
  - A folder that is empty, or a link, as when a disk isn't mounted. Mount all disks of the
    archive before making a library again.
  - A folder that lost its `.jeeves` folder, and has none of the item's media any more, or
    only damaged files.
  - A folder that lost its manifest in a synced library, for the ones after the next. A `sync`
    in the library that lost it finds the folder in the way, and lists the item.
- The size and time of each file there must be those in the manifest, apart from
  [rounding](#devices). If one isn't, or is missing, that is an error for the item, which says to run `sync` there first. An MP3
  that is damaged although its size and time are right is noticed when it is copied.
- A library whose own last `sync` was interrupted is refused, since it looks like one that
  lost items. So is one that is being synced. It is locked while it is read, and from the
  answer to the question until the end, but not at the question itself. A `sync` there waits
  up to five seconds for that.
- So is one with [lost items](#lost-items), or whose `failed.toml` is damaged or missing. A
  `sync` there makes them again, or asks whether to forget them. If someone deleted a manifest on
  purpose, that is the same. If the item's folder is still there, it is in the way, and has to be
  moved or deleted first.


## Music

Turnip is the reference for how music should behave. Match it unless this
document says otherwise. Use it for behavior and test cases, not for structure:
its separate stages, which each build their own screen, are what Jeeves
replaces.

- **Formats:** FLAC, plus MP3 for music only released that way. MP3s are never
  converted. `import` converts WAV and AIFF to FLAC, and refuses other formats.
- **WAV and AIFF:** `.wav`, `.wave`, `.bwf`, `.rf64`, `.aif`, `.aiff`, and
  `.aifc`, with integer samples of 4 to 32 bits. In a library, they are files that Jeeves doesn't
  manage.
  - Jeeves reads these formats itself and gives `flac` only the samples, since
    `flac` makes a shorter file from one that is cut, without failing. The result
    is decoded, and has to have the same samples, sample rate, bit depth,
    channels, speakers, and length. The hash and ReplayGain of the input are
    those of the FLAC, so they are known before it is made.
  - The bit depth stays the same, even an odd one such as 12 or 20 bits. If
    samples take more room than they need, only the bits that the header says
    count. It is an error if any others are set. 8-bit samples in a WAV are
    unsigned, and become signed ones as FLAC needs.
  - Files with floating-point or compressed audio are an error, and so are those
    with fewer samples than the header says. AIFF-C is only read if it is
    uncompressed (`NONE`, `twos`, or `sowt`). All of this is found before the
    review.
  - A header can leave out the size of the audio, with 0 or 0xFFFFFFFF, if the
    program that wrote it couldn't go back. The audio is then everything that
    follows. As with a FLAC like that, the review warns if the track is over 3
    seconds longer, or if there is no length to compare with. If the file ends in
    known chunks, such as tags, that is an error: they would be encoded as noise.
  - If the header says that the audio ends before other data that isn't in chunks,
    the audio is cut there, and the review warns that there may be more.
  - Some programs count the padding byte after the audio as part of it. It is left
    out if the number of samples, from an AIFF or the 64-bit sizes, shows that.
    Any other difference from that number is an error.
  - Files over 4 GB need the 64-bit sizes of RF64 or BW64. Others that large are
    an error, since their header can't be right. So is Wave64.
  - `WAVEFORMATEXTENSIBLE_CHANNEL_MASK` is set to the speakers that a WAV says,
    except for ordinary mono and stereo. An AIFF or an older WAV doesn't say, so
    it gets no tag. Players then use FLAC's usual order for that many channels.
  - Tags are read from an ID3v2 tag, and then from RIFF INFO or the text chunks
    of an AIFF. A value that differs from one before it is shown as lost.
    Pictures are used like those in other files. A text ends at its first NUL.
    An ID3v2 tag or text chunk over 64 MiB is an error.
  - Everything else that isn't audio or padding is shown as lost by its name,
    such as `WAV bext` or `WAV cue`, and so are bytes at the end that belong to
    nothing.
- **Compression:** `import` encodes every FLAC again with `flac -8`, and keeps the
  result even if it is larger, so that all files are consistent. There is no option
  for it. `fix` never does this.
  - The result is decoded, without relying on `flac` to say that it worked. Its
    samples, sample rate, bit depth, channels, and length have to be the same, and
    so do its tags and pictures. Anything else stops the import.
  - Other metadata, such as cue sheets and the parts of a WAV that `flac` saved,
    stays in the file as it is, and the review doesn't mention it. Seek tables and
    padding are only there for players and editors, and are made again.
  - A FLAC whose header has no audio MD5 is compared by its samples. `flac`
    refuses one that doesn't say how long it is, so its samples are counted and
    the copy's header is completed first.
  - A FLAC with neither an MD5 nor a length is an error if a frame is cut, or if
    the frame numbers show that one is missing or that another stream follows. If
    whole frames are missing at the end, nothing in the file shows it. The review
    then only warns if the track is more than 3 seconds longer. Without a track
    length to compare with, as with `--keep-tags`, it warns that it can't tell
    whether the file is complete.
  - `--lax` is set for sample rates outside the FLAC Subset. Everything else that
    `-8` does is inside it.
  - 32-bit FLACs are encoded with `--no-mid-side`, since `symphonia` decodes
    joined channels wrongly at that depth.
  - Some valid FLACs can't be imported: 32-bit ones that already join their
    channels, those above 655,350 Hz, which `symphonia` doesn't take, and those
    that `flac` won't encode again, such as one with two icon pictures. The error
    says why.
- **Metadata:** MusicBrainz, at no more than one request per second, with a
  User-Agent that identifies Jeeves.
- **Matching:** files map to tracks by the release track ID in their tags, then
  by recording ID if only one track has it, then by disc and number. Without
  tags, the disc and number come from the folder and file name, as in
  `CD1/03. Title.flac`. Lengths that differ by more than 3 seconds are shown as a
  warning in the review. If a FLAC doesn't say how long it is, its samples are
  counted.
- **Tags:** fields in the schema are written, and any other tag is removed. The
  review shows every value that would be lost. That includes an ID3v2 tag in front
  of a FLAC.
  - The number of discs is the release's, or the highest disc number if that is
    more, as after an override of a file's `disc`. An override of `discs` itself is
    used as it is, even if it is lower.
  - Tags that a file needs to play correctly are kept, by every command. They
    aren't shown as a change, and can't be overridden. For now that is only
    `WAVEFORMATEXTENSIBLE_CHANNEL_MASK` in FLACs, which says which speakers the
    channels are for.
- **MP3 tags:** ID3v2.4, named the way TagLib does. ID3v1 and APE tags are removed
  like any other tag, and shown first.
- **ReplayGain:** track and album gain and peak, the same as those of `rsgain`:
  ReplayGain 2, at -18 LUFS, with sample peaks, and without lowering a gain to
  prevent clipping. FLACs and MP3s get the same four tags, and any other
  ReplayGain tag is removed.
  - The files of an album are measured together, whatever their disc or format.
    Adding or removing one measures them all again. The values depend only on the
    audio, not on the order or names of the files.
  - With `gain = "track"`, for folders of unrelated tracks, files get no album
    values, and lose any they have.
  - A track that is shorter than 400 ms or nearly silent has no loudness. It gets a
    gain of 0.00 dB and a peak of 0, and doesn't count for the album. If no
    track of an item has a loudness, that is an error, since it is probably a bad
    rip. That is so with `gain = "track"` too.
  - Samples are cut to 16 bits first, as `rsgain` does. For MP3s, peaks can still
    differ from its by one step of 16 bits, since FFmpeg's rounding depends on the
    processor.
  - Sample rates below 3364 Hz are an error, since the filters that measure
    loudness don't work there.
  - Channels count as in 5.1 surround: the back ones for more, and the bass not at
    all. The side channels of 6.1 and 7.1 aren't counted either, as in `rsgain`.
  - A file that can't be decoded, or has no audio, is an error for its item, which
    keeps the values it has. For FLAC, that includes any damage. In MP3s, frames
    that can't be decoded are skipped, as players do, and it is only an error if
    none can.
  - Files are only decoded if a measurement that needs them isn't cached.
    Measurements are cached by the file's hash and, for FLAC, its sample rate,
    channels, and bit depth. So damage to a FLAC isn't noticed while its
    measurements are cached, since its hash is the MD5 in its header.
  - MP3s that were joined into one file are measured as a whole, although the
    header only describes the first. Parts with other channels or another sample
    rate than the first aren't counted. `rsgain` does count another sample rate,
    and with tags between the parts, its values can differ slightly.
- **MP3s for synced libraries:** with `convert` set, `sync` makes one MP3 from each
  FLAC, as turnip's `mirror` does, and copies the audio of MP3s.
  - `lame` gets the samples as Jeeves decodes them, with 32 bits, and its options are
    `-V N --noreplaygain`, with joint stereo, or mono for one channel. Those in the
    `LAMEOPT` environment variable are left out. The FLAC's MD5 is checked on the way.
  - `lame` doesn't fail when its input is cut. So the result is decoded, without
    skipping any frame. It must have the size in its header, the source's channels,
    a sample rate that fits, and the source's length without the encoder's delay
    and padding, to within a millisecond or 2 samples. MP3s are never compared
    with a fresh conversion.
  - MP3s have at most 48 kHz, and `lame` picks a lower rate for `mp3-v7` to `mp3-v9`.
  - More than 2 channels, and sample rates below 8 or above 192 kHz, are an error for
    the album. `lame` makes nonsense from higher rates without failing.
  - Fields are the archive's final values. That includes ReplayGain, so gains and
    peaks are those of the FLAC, not measured again, and nothing is done about a
    peak that is a little higher in the MP3. Covers are made
    smaller, as described below.
  - Track and disc numbers hold the total, as in `3/12`, instead of having a tag for
    it. Players look for it there. This goes for every MP3 in a synced library, also
    without `convert`, while MP3s in the archive keep separate tags.
- **Cover:** `cover.jpg` or `cover.png` in the item folder is the original, and is
  never changed. Every file embeds one picture, a baseline JPEG of up to 1024
  pixels. An original that already is one is embedded as it is, unless it is over
  16,776,192 bytes, which is about what a FLAC can hold. That goes for MP3s too,
  since all files must hold exactly the same bytes. Other pictures, such as back
  covers, are removed.
  - A picture that is encoded again is first turned upright, as its EXIF orientation
    says, since the copy has no EXIF data. One that is embedded as it is keeps both.
  - Without a cover file, the largest of these becomes it, unchanged: images in
    the item folder named `cover`, `front`, `art`, `album`, or `folder` (`.jpg`,
    `.jpeg`, or `.png`, in any letter case), the embedded front covers, and the
    Cover Art Archive's. The named image stays where it is.
  - On `import`, the input's `cover.jpg` or `cover.png` is only the first of these,
    so a larger image replaces it. The input's cover file and the image that is
    chosen aren't copied, only written as the new cover file. Other images are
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
    images that take over 1 GiB of memory to decode, such as one of 17000x17000
    pixels with transparency.
  - If no cover is left, the pictures in the files stay as they are.
  - A `cover.jpg` or `cover.png` that can't be read is an error, and so is having
    both, also in an input. The exception is a damaged one in an input that has
    readable dimensions and loses to a larger image: it is replaced, with a
    warning.
  - If the archive can't be asked, or its image can't be stored until approval,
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
    `art = "track"`, or any picture if there is no cover to replace it.
- **Covers in synced libraries:** without `convert` or any settings, files embed what
  `fix` would embed, byte for byte, and there is no cover file.
  - `cover_size`, from 64 to 65535, is the most pixels that a cover can have on its longer
    side. A larger embedded one is scaled down and becomes a baseline JPEG. Any other stays
    as it is. With `art = "track"`, this goes for each file's own cover.
  - With `convert`, it is 500 if it isn't set, also for files that are only copied. Without
    `convert`, embedded covers only change if it is set.
  - Covers are never scaled up, so a large value keeps their size. That is up to 1024
    pixels for embedded ones, since `fix` embeds no larger ones.
  - An embedded cover is made from the one that `fix` would embed, not from the cover file,
    so the result is the same before and after `fix` has run. Which cover it gives is cached.
  - One that can't be read, which `fix` leaves alone, is left alone here too.
  - `cover_file = true` also writes a `cover.jpg`, made from the item's cover file. It is
    a baseline JPEG, which simple players can show, of at most `cover_size` pixels, or 500
    if that isn't set, with or without `convert`. A cover file that already is one is
    copied byte for byte, if it has 8 bits, is gray or in color but not CMYK, and has no
    EXIF orientation that turns it. The original isn't copied as well. If `fix` would add
    a cover file first, it is made from that. One that can't be read is an error, as for
    `fix`. An item without one gets none, and neither does one with `art = "track"`, since
    it doesn't use its cover file.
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
  another encoder gives other bytes. MP3 peaks can differ by one step of 16 bits.
- Files imported with `--keep-tags` get disc 1 of 1 if nothing says which disc they
  are, like those of a release with one disc. Turnip leaves the disc out.
- An MP3 of a hidden track 0 gets track number 0, which turnip can't write.
- MusicBrainz dates with unknown parts keep the known start: `1988-??-02` becomes
  `1988`, and `????-03-05` is left out. Turnip writes them as they are.
- The largest cover has the longest shorter side, not the most pixels. `fix` never
  asks the Cover Art Archive.
- A damaged cover file is an error, even if it could be embedded as it is.
- `import` keeps every recompressed FLAC, even a larger one, and `fix` never
  compresses.
- `import` converts WAV and AIFF, so one beside the same track as a FLAC is an
  error. So are other audio formats, which turnip copies like any other file.
- `import` copies `.m3u` files but not hidden ones, and never removes the input.
- Disc folders need no option, but have to be named like one.
- `WAVEFORMATEXTENSIBLE_CHANNEL_MASK` is kept.

`sync` differs from turnip's `mirror` in these ways. The MP3 audio is the same, byte
for byte, with the same `lame` and quality.

- A mirror that turnip made can't be taken over, since its files aren't in any
  manifest. Use an empty folder, which converts everything once.
- MP3s have no ID3v1 tag, and none of turnip's own tags. What they were made from is in
  the manifests.
- Without `convert`, embedded covers have up to 1024 pixels unless `cover_size` is set.
  Turnip's have up to 500.
- Pictures are those that `fix` would leave. So an album without any cover keeps its
  other pictures, which turnip drops. With `art = "track"`, a file without its own cover gets
  none, where turnip uses the cover file.
- Fields are the archive's, also if an override clears one. Turnip marks everything by
  Various Artists as a compilation, and leaves out a disc total without a disc number.
- FLACs with any bit depth are converted. Turnip only takes 16, 24, and 32 bits.
- Names come from the templates here, and their length limits are checked. Turnip uses
  the names in its library, and only checks what FAT allows.
- Two albums that swap folders are moved. Turnip converts both again.
- Each run reads the tags of the whole archive. Turnip skips albums whose files have the
  same size and times as before.
- There is no way to give `lame` other options, leave out covers, set the number of
  jobs, or convert everything again. For the last, delete the copies.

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

One Rust binary, with no async runtime. Start as a single crate:

```
src/
  main.rs       command line
  core/         items, diff, review screen, templates, safe writes, sync
  kinds/
    music/
    books/
```

Split it into several crates once builds slow down or the boundaries need
enforcing.

### Items

Core works with one plain type for every kind. Each item holds exactly one
kind.

```rust
pub struct Item {
    pub path: PathBuf,      // the folder, relative to the library
    pub fields: Fields,     // name -> value
    pub files: Vec<File>,
}

pub struct File {
    pub key: FileKey,
    pub name: String,
    pub fields: Fields,     // win over the item's
    pub extra: Vec<(String, Value)>,
}
```

A value can also be `Data`, for content such as an image. It holds a hash to
compare, a label such as `600x600 JPEG, 81234 bytes` to show, and the content
itself only when it is about to be written.

Files are read one at a time, and each holds its own copy of the album's name, so
what is read goes in the file's `fields`. Core compares the value that applies to
each file, and shows a change once when it is the same for all of them. `extra`
holds what a file has outside the schema. Writing removes it, except for what the
desired item has in `extra` too.

A field that has no value in the lockfile or overrides is removed from the files,
for every kind, so that unwanted metadata doesn't linger. An item with
`metadata = "none"` is no different: a value to keep has to be an override.

Core needs fields by name to apply overrides, compare, display, and save them.
Inside a kind, real types such as `Album` and `Book` are used for matching and
normalizing, then converted at the edge.

### Kinds

```rust
pub trait Kind {
    fn schema(&self) -> &'static Schema;
    fn default_config(&self) -> &'static str;       // for `init`
    fn sync_formats(&self) -> &'static [&'static str];
    fn target(&self, name: &str) -> Option<&'static dyn Target>;
    fn is_media(&self, name: &str) -> bool;
    fn read(&self, path: &Path) -> Result<FileData>;
    fn hash(&self, path: &Path) -> Result<ContentHash>;
    fn can_write(&self) -> bool;
    fn write(&self, path: &Path, fields: &Fields, keep: &[(String, Value)])
        -> Result<()>;
    fn content_size(&self, path: &Path) -> Result<u64>;
    fn sync_settings(&self) -> &'static [SyncSetting];
    fn adapt(&self, from: &Origin, settings: &SyncSettings, converts: bool,
        item: &mut Item) -> Result<Vec<NewFile>>;
    fn read_synced(&self, path: &Path) -> Result<FileData>;
    fn write_synced(&self, from: &Path, path: &Path, fields: &Fields,
        keep: &[(String, Value)]) -> Result<()>;
    fn normalize(&self, item: Item, settings: &Settings) -> Result<Item>;
    fn derive(&self, item: Item) -> Item;
    fn complete(&self, folder: &Folder, settings: &Settings, item: &mut Item)
        -> Result<Additions>;
    fn wants_offers(&self, others: &[String], importing: bool,
        settings: &Settings) -> bool;
    fn check_cover(&self, bytes: Vec<u8>) -> Result<Data>;
    fn allows_cover(&self, settings: &Settings) -> Result<()>;
    fn thumbnail(&self, bytes: &[u8]) -> Option<Thumbnail>;
    fn conversion(&self, name: &Path) -> Option<Conversion>;
    fn convert(&self, from: &Path, to: &Path) -> Result<()>;
    fn check_converted(&self, from: &Path, hash: &ContentHash, to: &Path)
        -> Result<()>;
    fn source(&self) -> Option<&'static dyn Source>;
}

pub struct Conversion { what: &'static str, extension: &'static str }

pub trait Target {
    fn extension(&self, name: &Path) -> Option<&'static str>;
    fn check_source(&self, path: &Path) -> Result<u64>;
    fn encoder(&self) -> Result<String>;
    fn convert(&self, from: &Path, hash: &ContentHash, to: &Path)
        -> Result<()>;
}

pub trait Source {
    fn check_input(&self, media: &[PathBuf], others: &[PathBuf]) -> Result<()>;
    fn verify(&self, path: &Path) -> Result<()>;
    fn parse_id(&self, text: &str) -> Option<String>;
    fn identify(&self, files: &[InputFile]) -> Option<String>;
    fn search_help(&self) -> &'static str;
    fn search(&self, files: &[InputFile], text: Option<&str>)
        -> Result<Vec<Candidate>>;
    fn fetch(&self, id: &str) -> Result<Entry>;
    fn offers(&self, id: &str) -> Result<Vec<Offer>>;
    fn assign(&self, files: &[InputFile], parts: &[Part]) -> Vec<Option<usize>>;
    fn describe(&self, files: &[InputFile]) -> Result<Vec<(FileKey, Fields)>>;
}
```

A kind without a `Source`, such as books for now, can't be imported or updated.

`fetch` returns an `Entry` rather than an `Item`, because an entry has parts, such
as tracks, before anything says which files they are. `assign` matches the two,
and core makes the item. `describe` does without an entry, for
`metadata = "none"`.

`read` takes one file rather than the folder, because only the lockfile knows
which files are managed and what their keys are. It returns the file's fields, and
its hash only if that is quick to read. It can also return warnings about the file,
which the review of an import shows. `write` is given a copy, and core reads it
back before using it.

`complete` fills in what depends on the files themselves, such as covers and
measurements. It runs last, sees the folder as it is, and never uses the network.
It gets each file's hash, which it caches slow results by, after checking that the
file hasn't changed since it was hashed. `in_parallel` in core runs a job for each
file on all cores and shows the progress. It returns files to
add to the folder, such as a cover, and warnings. For an import, it also returns
files of the input to leave out. What it chose from but didn't use, such as smaller
covers, is returned for the review. A kind that needs nothing from the files leaves
it out.

`check_cover` accepts or refuses the file given to `import --cover`, which `complete`
then has to use. `allows_cover` does the same for the settings, once the overrides
are known. `thumbnail` makes the small PNG of an image that the review draws.
Kinds without covers leave all three out.

`conversion` says what an import does to a file besides copying it, in words for
the review, such as "recompressed", and the extension of the result. `convert`
then does it, from one file in staging to another, on several files at once.
`check_converted` reads the result to make sure that it has the same content. It
then always replaces the copy. The converted file can have another hash, which
goes in the lockfile. It can lack fields that the input had, since they are
written later, but it is an error if it has others, which nobody approved. Kinds
that convert nothing leave all three out.

`sync_formats` lists the values of `convert` in a synced library, starting with the
one that `init --from` offers. `target` returns what makes the files for one of them.
Core only compares the values as text. Kinds that can only be copied leave both out.

- `extension` says which files are converted, by the extension that they get. The
  others are copied.
- `check_source` refuses a file that can't be converted, from its header.
- `encoder` returns the name and version of the program that is needed. It is asked
  once, before the review, and only if there is something to convert.
- `convert` makes a file, and reads it to make sure that it is whole.

`sync_settings` lists what `[sync]` can hold, each a flag or a number in a range, with
the line that `init --from` offers. `needs_source` marks one that copies what a synced
library only has with the same setting. `adapt` then changes the item as `complete` left it
to what these settings ask for, and returns files to put beside its own. It is told
whether `convert` is set, since defaults can depend on that, and isn't called if neither
that nor any setting is. It runs once for the review, where the hash of new content is
enough and can be cached, and again to write it. Kinds without settings leave both out.

`write_synced` and `read_synced` are `write` and `read` for the files of any synced
library, converted or copied, since a player can need fields in another form than the
archive has. By default they are the same. `write_synced` also gets the file that the
pictures are in, because core only knows the hash of a cover that the archive's files
hold already. That is the file in the archive, or the copy itself while it is new. So
an older copy can get a cover that it doesn't hold yet. A copy is
only written if `read_synced` finds a difference, so what isn't in that form has to
be one.

`offers` downloads files that the metadata source has for an entry, such as a
cover. Core only calls it for `import` and `update`, and only if `wants_offers` says
that the kind could use them. `complete` is given the result, or told that getting
it failed, and decides. For `update`, the downloads are kept in an unnamed temporary
file until approval, so that applying the changes doesn't repeat them.

The schema lists a kind's fields and their types, which ones describe the whole
item, which are required, which are calculated or measured, and the settings
`[normalize]` accepts. Core rejects fields that
aren't in it, which catches typos in overrides and templates.

### Changes

```rust
pub enum Change {
    Set { file: Option<FileKey>, field: &'static str,
          before: Option<Value>, after: Option<Value> },
    Drop { file: FileKey, name: String, value: Value },
    File { name: String, before: Option<Data>, after: Option<Data> },
    Rename { file: Option<FileKey>, from: PathBuf, to: PathBuf },
}
```

- A change without a file is to the whole item, and renaming the item moves its
  folder.
- `Drop` is a tag or picture outside the schema, which has no field to set.
- `File` adds a file to the item's folder. It never replaces one that is there.
  Only an import has a `before`, which is a file of the input that isn't copied.
- Changes hold data, never display text. One renderer draws them for every
  command.
- Match quality, such as track lengths against the release, is evidence. It is
  shown beside the changes but isn't one. So are the covers that weren't chosen.
- The screen shows shared changes once, then per-file exceptions, then a count
  of what is hidden. IDs, sort names, totals, and ReplayGain are hidden unless a
  value would be lost. `--all` shows them.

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
the old lockfile, and running the same command again finishes the job. After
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

A new item in a synced library is moved into place as a whole folder instead, and one
that was synced before is changed as a whole. Folders that move there have a list of their
own. See [sync](#sync), [updates](#updates), and
[items that move](#items-that-move-or-are-gone).

Copying a large video just to change its tags is slow, so Jeeves doesn't write
tags to video files. Their metadata lives in the file name and lockfile.
*(proposed)*

### Libraries and external programs

Use Rust where the result can be checked. Use the established program where
quality is a judgment. Each format's encoder sits behind one function, so it
can be replaced.

| Job | Use |
|---|---|
| Tags | `lofty`, tested against TagLib |
| FLAC and MP3 decoding | `symphonia` |
| WAV and AIFF | Our own reader, tested against `flac`, with `lofty` for ID3v2 |
| Images | `image`, with only JPEG and PNG |
| Loudness | `ebur128` |
| HTTP | `ureq` |
| Temporary files | `tempfile` |
| JSON | `serde_json` |
| Config | `toml_edit` |
| Audio hashes | `md-5` |
| Renames that never replace a file | `rustix` |
| Templates | `minijinja` |
| File names | `any_ascii`, `regex`, `unicode-normalization` |
| EPUB | `zip`, `quick-xml` |
| Command line | `clap` |
| FLAC encoding | `flac`, then decode the result and compare |
| MP3 encoding | `lame`, then decode the result and check its length |
| EPUB to KEPUB *(later)* *(proposed)* | `kepubify` |
| Video *(later)* | `mkvtoolnix`, `ffmpeg` |

An encoder that takes no input for 2 minutes is killed, and so is one that doesn't end
within 5 seconds after it stopped reading.

The crates are candidates. Check each one is maintained before adopting it.

### Output

Follow what `diff`, `git`, and Cargo already do:

- `-` for old values and `+` for new ones, each on its own line.
- `error:`, `warning:`, and `help:` prefixes. Help text is fixed; details go in
  the lines above it.
- Indent to show structure, never to line up columns. Don't truncate.
- Results go to stdout, and errors to stderr. Color is optional.
- Slow work, such as measuring and compressing, shows its progress on one line of stderr, which is
  removed at the end. This only happens in a terminal.
- Where covers compete, the review lists those that lost, largest first, with
  their sizes and where they are from. The same image in several places is listed
  once. After five, the rest are only counted, unless `--all` is set.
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
- **Offline:** the fake servers are only used by debug builds, so the tests don't
  build with `--release`.
- **Crashes:** killing Jeeves mid-write never damages a file, and a killed `sync`
  leaves each item complete, absent, or for the next one to finish.
- **Updates:** a synced library that was updated is the same as a new one. Changes to
  metadata, names, folders, and covers never run an encoder.
- **Chains:** a device that is synced from a synced library is the same as one synced from
  the archive, which isn't needed for that. Nothing is lost while the library between is
  half done, or if it was made again while a folder of the archive couldn't be read. The
  [exceptions](#manifests) are folders that look like ordinary leftovers.
- **Removals:** nothing is removed here unless the review named it and the source is
  surely the right one. Files that Jeeves didn't make always stay. Random changes,
  errors, and crashes end in the same library as a new sync.
- **Devices:** a disk that is full or gone at any moment gives one error, and the next
  `sync` finishes the job. Debug builds can pretend that a folder is on FAT
  (`JEEVES_FAT=DIR`), that so many bytes are free (`JEEVES_FREE=BYTES`, or `unknown`), and that writing
  fails from the nth file on (`JEEVES_FAIL_AT=N:ERRNO`), or that files can't be read
  (`JEEVES_BAD=PATHS`, the ends of their paths, with colons between them).
- **Losses:** a manifest that goes missing in a synced library never removes anything from a
  device, wherever a run was killed before, unless the user said that the item is gone.
- **Source:** `sync` leaves the library it reads exactly as it was.
- **FLAC:** decoded audio must match exactly. A `flac` that is missing, fails, is
  killed, or makes the wrong thing leaves nothing in the library.
- **WAV and AIFF:** the FLAC must have the MD5 of the generated samples, at every
  bit depth.
- **MP3:** check length, tags, and that it decodes. Don't compare hashes with a fresh
  conversion. A `lame` that is missing, fails, hangs, is killed, or makes the wrong
  thing leaves nothing in the library.
- **ReplayGain:** compare with `rsgain` on generated audio. FLACs must be exactly
  the same. MP3s may differ by 0.01 dB, and one step of 16 bits in the peak.
- **Turnip:** dry-run Jeeves on albums turnip has settled. Each difference is
  either a bug or a deliberate choice.
- **KEPUB** *(later)*: importing a KEPUB made from a known EPUB gives back the same
  text and links. Generate the books.
- **Obfuscated fonts** *(later)*: a book that had them keeps working fonts after
  its metadata changes. Generate the books.

## Build order

Each milestone is usable or testable by itself. Stop after each one for review.

1. **Compare, without writing.** Read, normalize, and diff one album and one
   EPUB, from hand-written lockfiles. Done when both convert to and from `Item`
   without special cases in core. `fix --dry-run ITEM` shows the result, for
   FLAC only. Keep the EPUB as a permanent test, so core
   doesn't drift towards music.
2. **`init`, `status`, and `fix` for music**, including MP3, with safe writes
   and the review screen. Done when the settled, crash, and no-guessing
   tests pass.
3. **`import`, `edit`, `update`, and `rm` for music**, with MusicBrainz.
   Done when an album can go from a rip to a settled item.
4. **Cover art, ReplayGain, compression, and conversion** of other lossless
   formats on import, and editing overrides from its review. Done when every
   difference from turnip is explained.
5. **`sync`**, converting to MP3 and copying from another synced library. Done
   when it can replace turnip's `mirror` and then fill a device from the result.
   This completes the MVP.
6. **Books**, once the questions under [Books](#books) are settled: safe writes and
   `fix`, then `import` of plain EPUBs, restoring obfuscated fonts, turning KEPUBs
   into plain EPUBs, and `sync`. An online source comes last. Done when a book can go
   from a download to a settled item, and on to a device.
7. **Later:** `--json`, choosing what to sync, comics, video, and a web app.

## Working on this

- Build one milestone at a time, and nothing marked *(later)*.
- If the right behavior isn't clear from this document or turnip, ask.
- If the code shows that the design is wrong, say so and update this document
  in the same change.
- Generate test media during tests. Never read or write a real library.
- Tests never contact real services. Use a local fake server.
- Every tool needed to build, test, or run Jeeves comes from the flake's dev
  shell. Don't rely on anything installed globally.

### Dev shell

Use a minimal flake with flake-parts. Start with this, and add a dependency
only in the change that needs it. No overlays, extra Rust toolchain inputs, or
flake packages for now.

```nix
{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixpkgs-unstable";

    flake-parts = {
      url = "github:hercules-ci/flake-parts";
      inputs.nixpkgs-lib.follows = "nixpkgs";
    };
  };

  outputs =
    inputs@{ flake-parts, ... }:
    flake-parts.lib.mkFlake { inherit inputs; } {
      systems = [
        "aarch64-darwin"
        "aarch64-linux"
        "x86_64-linux"
      ];

      perSystem =
        { pkgs, ... }:
        {
          devShells.default = pkgs.mkShell {
            packages = with pkgs; [
              cargo
              clippy
              rust-analyzer
              rustc
              rustfmt

              # Programs Jeeves runs
              flac
              lame

              # Checks ReplayGain values in tests
              rsgain

              # Checks written tags against TagLib in tests
              (python3.withPackages (ps: [
                # One of its tests, of a feature Jeeves doesn't use, fails
                # with the current TagLib.
                (ps.pytaglib.overridePythonAttrs {
                  disabledTests = [ "test_read_mp3_picture_compressed" ];
                })
              ]))
            ];
          };
        };
    };
}
```

## Decisions

| Decision | Why | Instead of |
|---|---|---|
| New repo | Turnip's plans and screens are intertwined, and it keeps working meanwhile | Changing turnip in place |
| Rust | Good fit for the data model, and `toml_edit` keeps comments | Go, Zig, Python |
| One binary | Same commands for every kind | A tool per kind |
| Metadata in each item folder | Folders can be copied and moved freely, with no IDs to track | One `.jeeves` per library, a database |
| Library found from the current folder | Nothing to configure, and familiar from Git | A config file listing libraries |
| Synced libraries point to their original | The archive needs no list of devices, and `sync` works from the current folder | The archive listing its destinations |
| Lockfile plus overrides | Separates what was fetched from what was chosen | Overrides alone, one combined file |
| Files found by name only | Predictable, and no hashing in everyday use | Falling back to hashes or embedded IDs |
| Fixed key per file | Readable, and works for every format | Overrides keyed by hash, name, or metadata ID |
| One plain item type | Core only needs named fields | Generics throughout core |
| One comparison | Less to learn and maintain | Separate tag, art, gain, and rename stages |
| Blocking HTTP | Simpler, and MusicBrainz is rate limited anyway | tokio |
| Plain EPUB as the archive format for books | Works in any reader, and a KEPUB can be made from it again | Archiving KEPUBs as they are |
| Jinja | Widely known, and could handle filters later | CEL, a custom format |

## Open questions

None of these affect the MVP.

- **Books.** The questions are listed under [Books](#books).
- **Comics.** Deferred. A series can be a folder of several files, and a
  collected edition a folder with one.
- **Adding files.** How does an existing item gain a new comic volume or
  episode?
- **Shared values.** Seasons of one show would each repeat its overrides.
