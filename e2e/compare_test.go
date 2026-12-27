package e2e

import (
	"archive/zip"
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const (
	lockPath      = album + "/.jeeves/lock.toml"
	overridesPath = album + "/.jeeves/overrides.toml"
	configPath    = ".jeeves/library.toml"
)

func TestSettledAlbumHasNoChanges(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "no changes\n", settled(t).ok(album))
}

func TestAlbumShowsSharedChangesOnce(t *testing.T) {
	t.Parallel()
	first := albumTags("1/2", "So What")
	first[0].value = "Kind Of Blue"
	second := albumTags("2", "blue in green")
	second[0].value = "Kind Of Blue"
	second[1].value = "Miles Davis Sextet"
	second = append(second, tag{"ENCODER", "Some Ripper"})
	// A measured field that a file lacks is no change yet.
	for i, tag := range second {
		if tag.name == "REPLAYGAIN_TRACK_GAIN" {
			second = append(second[:i], second[i+1:]...)
			break
		}
	}
	second = append(second, tag{"REPLAYGAIN_REFERENCE_LOUDNESS", "89.0 dB"})
	l := kindOfBlue(t, "Miles Davis/kob", [2]track{
		{"01. So What.flac", first},
		{"3 blue in green.FLAC", second},
	})
	l.write("Miles Davis/kob/.jeeves/overrides.toml",
		"[item]\ngenre = \"Jazz\"\n\n[file.\"1-02\"]\ncomposer = \"Bill Evans\"\n")

	want := `Miles Davis/kob
  album:
    - Kind Of Blue
    + Kind of Blue
  genre:
    + Jazz
  folder:
    - Miles Davis/kob
    + Miles Davis/Kind of Blue (1959)
  1-02 albumartist:
    - Miles Davis Sextet
    + Miles Davis
  1-02 title:
    - blue in green
    + Blue in Green
  1-02 composer:
    + Bill Evans
  1-02 ENCODER:
    - Some Ripper
  1-02 REPLAYGAIN_REFERENCE_LOUDNESS:
    - 89.0 dB
  1-02 filename:
    - 3 blue in green.FLAC
    + 02. Blue in Green.flac

9 changes

`
	assert.Equal(t, want, l.ok("Miles Davis/kob"))
}

func TestOverridesTakePrecedence(t *testing.T) {
	t.Parallel()
	l := settled(t)
	// An item override beats the lockfile's value for each file, clearing
	// hides a value, and the year follows an overridden date.
	l.write(overridesPath, `
[item]
artist = "Miles Davis Sextet"
date = "1997"

[file."1-02"]
artist = "Bill Evans"
albumartist_sort = "Evans, Bill"
disc = ""

[names]
album = "KoB"
`)
	want := `Miles Davis/Kind of Blue (1959)
  date:
    - 1959-08-17
    + 1997
  folder:
    - Miles Davis/Kind of Blue (1959)
    + Miles Davis/KoB (1997)
  1-01 artist:
    - Miles Davis
    + Miles Davis Sextet
  1-02 artist:
    - Miles Davis
    + Bill Evans
  1-02 disc:
    - 1

7 changes, 2 not shown (use --all)

`
	assert.Equal(t, want, l.ok(album))

	all := l.jeeves("fix", "--dry-run", album, "--all")
	assert.Equal(t, 0, all.code, "%s", all.stderr)
	assert.Contains(t, all.stdout, "  1-02 albumartist_sort:\n    + Evans, Bill\n")
	assert.Contains(t, all.stdout, "  disc_tracks:\n    - 2\n    + 1\n")
	assert.Contains(t, all.stdout, "\n7 changes\n")
}

func TestItemSettingsReplaceTheLibrarySettings(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.edit(lockPath, `["Miles Davis"]`, `["Miles Davis", " feat. ", "Bill Evans"]`, 1)
	l.write(configPath, music+"\n[normalize]\nfeatured_artists = \"title\"\n")

	assert.Contains(t, l.ok(album), "+ So What (feat. Bill Evans)")
	l.write(overridesPath, "[normalize]\nfeatured_artists = \"none\"\n")
	assert.HasSuffix(t, l.ok(album), "no changes\n")
}

func TestOneFileCanBeNamedDifferently(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath, "[file.\"1-02\".names]\ntitle = \"Blue\"\n")
	want := `Miles Davis/Kind of Blue (1959)
  1-02 filename:
    - 02. Blue in Green.flac
    + 02. Blue.flac

1 change

`
	assert.Equal(t, want, l.ok(album))

	l.write(overridesPath, "[file.\"1-02\".names]\ntitel = \"Blue\"\n")
	assert.Contains(t, l.fails(album), `[file."1-02".names] unknown field: titel`)
}

// The rules of the library turnip manages, which have to give the same names.
func TestNamesCanMatchTurnip(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(configPath, `
version = 1
kind = "music"

[normalize]
featured_artists = "title"

[names]
ascii = true
path = [
  """
{%- if genre in ["Musical", "Soundtrack"] -%} Soundtracks
{%- elif genre == "Video Game Music" -%} Game Soundtracks
{%- else -%} {{ albumartist }}
{%- endif -%}
""",
  """
{{- album }}
{%- if album != "[Non-Album Tracks]" %}
{%- if original_year %} ({{ original_year }})
{%- elif year %} ({{ year }}){% endif %}
{%- endif -%}
""",
]
file = """
{%- if discs > 1 %}{{ disc }}.{% endif %}
{%- if number != "" %}{{ number | pad(2) }}. {% endif %}
{{- title }}
{%- if artist %}{% if artist not in [albumartist, "[unknown]"] %} ({{ artist }}){% endif %}{% endif -%}
"""
`)
	assert.Equal(t, "no changes\n", l.ok(album))

	for _, c := range []struct{ item, track, folder, name string }{
		{
			"date = \"1997\"\noriginal_date = \"1959-08-17\"",
			`artist = "Bill Evans"`,
			"Miles Davis/Kind of Blue (1959)",
			"02. Blue in Green (Bill Evans)",
		},
		{
			`genre = "Musical"`,
			`artist = "[unknown]"`,
			"Soundtracks/Kind of Blue (1959)",
			"02. Blue in Green",
		},
		{
			"genre = \"Video Game Music\"\nalbum = \"Ágætis\"",
			"disc = 2",
			"Game Soundtracks/Agaetis (1959)",
			"2.02. Blue in Green",
		},
		{
			`album = "[Non-Album Tracks]"`,
			`number = ""`,
			"Miles Davis/[Non-Album Tracks]",
			"Blue in Green",
		},
	} {
		l.write(overridesPath,
			"[item]\n"+c.item+"\n[file.\"1-02\"]\n"+c.track+"\n")
		screen := l.ok(album)
		for _, part := range []struct{ label, old, want string }{
			{"  folder:\n", album, c.folder},
			{"  1-02 filename:\n", "02. Blue in Green.flac", c.name + ".flac"},
		} {
			if part.old == part.want {
				assert.NotContains(t, screen, part.label)
				continue
			}
			change := part.label + "    - " + part.old + "\n    + " + part.want
			assert.Contains(t, screen, change+"\n")
		}
	}
}

func TestRenamedFileIsAnError(t *testing.T) {
	t.Parallel()
	l := settled(t)
	assert.NoError(t, os.Rename(
		l.path(album+"/02. Blue in Green.flac"),
		l.path(album+"/blue in green.flac"),
	))
	want := `error: files don't match the lockfile: Miles Davis/Kind of Blue (1959)
  missing: 02. Blue in Green.flac (1-02)
  unmanaged: blue in green.flac
help: restore missing files, or remove them with ` + "`jeeves rm`\n"
	assert.Equal(t, want, l.fails(album))
}

func TestSwappedFilesAreAnError(t *testing.T) {
	t.Parallel()
	l := settled(t)
	one := l.path(album + "/01. So What.flac")
	two := l.path(album + "/02. Blue in Green.flac")
	aside := l.path(album + "/aside")
	assert.NoError(t, os.Rename(one, aside))
	assert.NoError(t, os.Rename(two, one))
	assert.NoError(t, os.Rename(aside, two))
	assert.Contains(t, l.fails(album), "content doesn't match the lockfile")
}

func TestUnreadableTagIsAnError(t *testing.T) {
	t.Parallel()
	l := settled(t)
	path := album + "/01. So What.flac"
	flac := []byte(l.read(path))
	title := []byte("TITLE=So What")
	at := bytes.Index(flac, title)
	assert.True(t, at >= 0)
	flac[at+len(title)-1] = 0xff
	l.write(path, string(flac))
	assert.Contains(t, l.fails(album), "01. So What.flac: ")
}

// TagLib leaves out empty comments, which mustn't look like damage.
func TestEmptyComments(t *testing.T) {
	t.Parallel()
	l := settled(t)
	set := func(file string, tags ...string) {
		args := []string{}
		for _, tag := range tags {
			args = append(args, "--set-tag="+tag)
		}
		run(t, "metaflac", append(args, l.path(album+"/"+file))...)
	}
	set("01. So What.flac", "MOOD=", "GENRE=", "TITLE=")
	set("02. Blue in Green.flac", "MOOD=", "MOOD=y", "COMMENT=")
	assert.Equal(t, album+`
  1-01 MOOD:
    - 
  1-02 MOOD:
    - y

2 changes

`, l.ok(album))
}

// TagLib ends a value at a NUL, so what it reads isn't what the file holds.
func TestTagThatTagLibCutsShortIsAnError(t *testing.T) {
	t.Parallel()
	l := settled(t)
	path := album + "/01. So What.flac"
	flac := l.read(path)
	assert.Contains(t, flac, "TITLE=So What")
	l.write(path,
		strings.Replace(flac, "TITLE=So What", "TITLE=So\x00What", 1))
	assert.Contains(t, l.fails(album), "the tag TITLE can't be read as it is")
}

// id3v2 is an ID3v2.3 tag that holds a title.
func id3v2() string {
	text := "\x00Other"
	frame := "TIT2\x00\x00\x00" + string(rune(len(text))) + "\x00\x00" + text
	return "ID3\x03\x00\x00\x00\x00\x00" + string(rune(len(frame))) + frame
}

func TestID3v2TagInFrontOfAFlac(t *testing.T) {
	t.Parallel()
	l := settled(t)
	path := album + "/01. So What.flac"
	l.write(path, id3v2()+l.read(path))
	screen := l.ok(album)
	assert.Contains(t, screen, "  1-01 ID3v2 tag:\n    - ")
	assert.Contains(t, screen, "\n1 change\n")
	assert.NotContains(t, screen, "title")
}

func TestChannelMaskIsNotReported(t *testing.T) {
	t.Parallel()
	l := settled(t)
	path := l.path(album + "/01. So What.flac")
	run(t, "metaflac", "--set-tag=WaveFormatExtensible_Channel_Mask=0x4", path)
	assert.Equal(t, "no changes\n", l.ok(album))
}

func TestFlacWithoutAnMD5IsAnError(t *testing.T) {
	t.Parallel()
	l := settled(t)
	path := album + "/01. So What.flac"
	flac := []byte(l.read(path))
	// STREAMINFO's MD5 follows the marker, the block header, and 18 bytes.
	copy(flac[4+4+18:], make([]byte, 16))
	l.write(path, string(flac))
	assert.Contains(t, l.fails(album), "no audio MD5")
}

func TestMP3IsNotSupportedYet(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/03.mp3", "x")
	l.write(lockPath, l.read(lockPath)+`
[file."1-03"]
name = "03.mp3"
hash = "mpeg-md5:00"
title = "X"
number = 3
`)
	assert.Contains(t, l.fails(album), "MP3s aren't supported yet")
}

func TestTemplatesSeeMissingFieldsAsEmpty(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.edit(lockPath, "disc = 1\n", "", -1)
	l.write(configPath, strings.Replace(music, "{{ title }}",
		`{{ title }}{{ genre }}{{ composer | pad(2) }}{{ genre | join(', ') }}`, 1))
	assert.NotContains(t, l.ok(album), "filename")
}

func TestUnmanagedFilesAreLeftAlone(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/rip.log", "log")
	l.write(album+"/Scans/back.jpg", "jpg")
	assert.HasSuffix(t, l.ok(album), "no changes\n")
}

func TestUnmanagedMediaGetsAWarning(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/bonus\x1b.flac", "x")
	out := l.dryRun(album)
	assert.Equal(t, 0, out.code)
	assert.Equal(t,
		"warning: not in the lockfile: "+album+`/bonus\u{1b}.flac`+"\n",
		out.stderr)
}

func TestWorksFromInsideAnItem(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/Scans/back.jpg", "jpg")
	assert.Equal(t, "no changes\n", l.ok(album+"/Scans"))
	assert.Equal(t, "no changes\n", l.ok("Miles Davis"))

	for _, args := range [][]string{
		{"-C", album, "fix", "--dry-run"},
		{"fix", "-C", l.root, "Miles Davis", "--dry-run"},
	} {
		out := l.jeeves(args...)
		assert.Equal(t, 0, out.code, "%s", out.stderr)
		assert.Equal(t, "no changes\n", out.stdout)
	}
}

func TestOneBadItemDoesNotStopTheOthers(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write("Bad/.jeeves/lock.toml", "version = 2\n")
	l.write("Miles Davis/.other/x", "")
	out := l.dryRun(".")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "unsupported version: 2")
	assert.Equal(t, "no changes\n", out.stdout)
}

func TestPathsIgnoreLetterCaseWhereTheFilesystemDoes(t *testing.T) {
	t.Parallel()
	l := settled(t)
	lower := strings.ToLower(album)
	if _, err := os.Stat(l.path(lower)); err != nil {
		t.Skip("this filesystem tells letter case apart")
	}
	assert.Equal(t, "no changes\n", l.ok(lower))
}

func TestSeveralItemsAreSummed(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath, "[item]\ngenre = \"Jazz\"\n")
	l.write("B/.jeeves/lock.toml", strings.Replace(
		l.read(lockPath), "Kind of Blue", "Other", 1))
	for _, name := range []string{"01. So What.flac", "02. Blue in Green.flac"} {
		l.write("B/"+name, l.read(album+"/"+name))
	}
	screen := l.ok(".")
	assert.Contains(t, screen, "changes to 2 items\n")
}

func TestUnreadableFolderIsLeftOut(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write("Closed/x", "")
	assert.NoError(t, os.Chmod(l.path("Closed"), 0))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(l.path("Closed"), 0o755)) })
	if _, err := os.ReadDir(l.path("Closed")); err == nil {
		t.Skip("this user can read everything")
	}
	// No snapshot, which couldn't read the folder either.
	out := l.jeeves("fix", "--dry-run")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Equal(t, "no changes\n", out.stdout)
	assert.Equal(t,
		"warning: left out, since it can't be read: Closed\n", out.stderr)
}

func TestAnItemInAnotherStopsTheCommand(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/inner/.jeeves/lock.toml", "version = 1\n")
	assert.Contains(t, l.fails("."), "is an item inside another one, "+album)
}

func TestFolderWithoutALockfileIsLeftOut(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write("Other/.jeeves/x", "")
	out := l.dryRun(".")
	assert.Equal(t, 0, out.code)
	assert.Equal(t, "warning: left out, since its .jeeves folder has no "+
		"lock.toml: Other\n", out.stderr)
}

func TestInterruptedItemIsAnError(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/.jeeves/pending.toml", "")
	assert.Contains(t, l.fails(album), "an earlier run was interrupted")
}

func TestTakenNamesAreErrors(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath, "[names]\nalbum = \"Other\"\n")
	l.write("Miles Davis/other (1959)/x", "")
	err := l.fails(album)
	// Only a filesystem that ignores letter case sees these as one.
	if _, statErr := os.Stat(l.path("Miles Davis/Other (1959)")); statErr == nil {
		assert.Contains(t, err, "the folder it needs already exists")
	}
	l.write("Miles Davis/Other (1959)/x", "")
	assert.Contains(t, l.fails(album), "the folder it needs already exists")

	l.write(overridesPath, "[names]\nalbum = \"Kind of Blue (1959)\"\n")
	l.write(configPath, strings.Replace(music, `"{{ albumartist }}",`,
		`"{{ albumartist }}", "Kind of Blue (1959)",`, 1))
	assert.Contains(t, l.fails(album), "its folder can't move inside itself")

	l.write(configPath, music)
	l.write(overridesPath,
		"[file.\"1-02\".names]\ntitle = \"Taken\"\n")
	l.write(album+"/02. TAKEN.flac", "")
	assert.Contains(t, l.fails(album),
		"1-02 needs a name that is taken: 02. TAKEN.flac")
}

func TestTargetInsideAnotherItem(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write("Other/.jeeves/lock.toml", "version = 1\n")
	l.write(configPath, strings.Replace(music, "{{ albumartist }}", "Other", 1))
	assert.Contains(t, l.fails(album), "the folder it needs is inside another item")
}

func TestBadOverridesAreErrors(t *testing.T) {
	t.Parallel()
	l := settled(t)
	for _, c := range []struct{ overrides, want string }{
		{"[item]\ngerne = \"Jazz\"", "[item] unknown field: gerne"},
		{"[file.\"1-09\"]\ntitle = \"X\"", "no such file in the lockfile"},
		{"[item]\ntitle = \"X\"", "title must be set for each file"},
		{"[item]\nyear = 1959", "year can't be set here"},
		{"[item]\ndate = 1959", "date must be a quoted date"},
		{"[item]\ndate = 1959-08-17", "date must be a quoted date"},
		{"[item]\ndate = \"59\"", "date must be a quoted date"},
		{"[item]\ndiscs = -1", "discs must be a whole number, 0 or more"},
		{"[item]\ncompilation = 1", "compilation must be true or false"},
		{"[item]\ngenre = [\"a\"]", "genre must be a string"},
		{"[item]\nalbum = \"\"", "1-01: album is missing"},
		{"[names]\ntitle = \"X\"", "title must be set for each file"},
		{"[normalize]\nfeatured_artists = \"x\"", "must be one of: artist"},
		{"[normalize]\nfoo = \"x\"", "unknown setting: foo"},
		{"[file.\"1-02\"]\nnumber = 1\ntitle = \"SO WHAT\"", "1-01 and 1-02"},
		{"[itme]\n", "unknown key: itme"},
		{"file = 1", "file must be a table"},
		{"[file]\n\"1-02\" = 1", "1-02 must be a table"},
		{"[item]\ngenre = \"a\"\ngenre = \"b\"", "overrides.toml: "},
		{"[names]\nalbumartist = \"\"", "name is empty"},
	} {
		l.write(overridesPath, c.overrides)
		assert.Contains(t, l.fails(album), c.want, "%s", c.overrides)
	}
}

func TestBadLockfilesAreErrors(t *testing.T) {
	t.Parallel()
	l := settled(t)
	lock := l.read(lockPath)
	for _, c := range []struct{ old, new, want string }{
		{"version = 1\n", "", "version is missing"},
		{"version = 1", "version = \"1\"", "version is missing"},
		{"version = 1", "version = 1\nextra = 1", "unknown key: extra"},
		{"fetched = 2026-12-24", "fetched = 1", "fetched must be a date"},
		{`hash = "flac-md5:`, `hash = "flac-md5:zz`, "hash isn't valid"},
		{"01. So What.flac", "../x.flac", "name must be a plain file name"},
		{"02. Blue in Green.flac", "01. So What.flac",
			"another file has the same name"},
		{"number = 1", "number = 1\nfoo = 1", "unknown field: foo"},
		{"[item]", "[item]\ntitle = \"x\"", "title must be set for each file"},
	} {
		assert.Contains(t, lock, c.old)
		l.write(lockPath, strings.Replace(lock, c.old, c.new, 1))
		assert.Contains(t, l.fails(album), c.want, "%s", c.new)
	}
}

func TestBadConfigsAreErrors(t *testing.T) {
	t.Parallel()
	l := settled(t)
	for _, c := range []struct{ old, new, want string }{
		{"version = 1", "version = 2", "unsupported version: 2"},
		{`kind = "music"`, `kind = "video"`, "unknown kind: video"},
		{"[names]", "extra = 1\n[names]", "unknown key: extra"},
		{"[names]", "[names]\nextra = 1", "unknown key: extra"},
		{"[names]", "[names]\nascii = 1", "ascii must be true or false"},
		{"[names]", "convert = \"mp3-v0\"\n[names]", "convert needs sync_from"},
		{"[names]", "sync_from = \"/x\"\n[names]",
			"synced libraries don't work yet"},
		{"[names]", "[other]", "unknown key: other"},
	} {
		l.write(configPath, strings.Replace(music, c.old, c.new, 1))
		assert.Contains(t, l.fails(album), c.want, "%s", c.new)
	}
}

func TestBadTemplatesAreErrors(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ from, to, want string }{
		{"{{ album }}", "{{ albun }}", "unknown field: albun"},
		{"{{ album }}", "{{ title }}", "can't name a folder"},
		{"{{ album }}", "{{ album", "template: "},
		// Found even in a branch that isn't taken.
		{"({{ year }})", "{% if genre %}{{ x }}{% endif %}", "field: x"},
		{"({{ year }})", "{% if genre %}{% elif x %}{% endif %}", "field: x"},
		{"({{ year }})", "{% if genre in [x] %}{% endif %}", "field: x"},
		{"({{ year }})", "{{ genre | join(x) }}", "field: x"},
		{"({{ year }})", "{% set a = 1 %}", "'set' not found"},
		{"({{ year }})", "{% for a in genre %}{% endfor %}", "'for' not found"},
		{"({{ year }})", "{{ genre | upper }}", "unknown filter: upper"},
		{"({{ year }})", "{% if genre is defined %}{% endif %}", "defined"},
	} {
		l := settled(t)
		l.write(configPath, strings.Replace(music, c.from, c.to, 1))
		assert.Contains(t, l.fails(album), c.want, "%s", c.to)
	}
}

func TestUsage(t *testing.T) {
	t.Parallel()
	l := settled(t)
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"status"}, 0},
		{[]string{"fix", "--yes"}, 0},
		{[]string{"fix", "--yes", "--dry-run"}, 2},
		{[]string{"init"}, 2},
		{[]string{"init", "music", "books"}, 2},
		{[]string{"-x", "fix"}, 2},
		{[]string{"fix"}, 0}, // Nothing to approve.
		{[]string{"fix", "-h"}, 0},
		{[]string{"-C", "nowhere", "fix", "--dry-run"}, 1},
		{[]string{"fix", "--dry-run", "--", "-x"}, 1},
		{[]string{"fix", "--dry-run", ""}, 2},
		{[]string{"fix", "--dry-run", album, ""}, 2},
		{[]string{"fix", "--dry-run", "--", ""}, 2},
		{[]string{"-C", "", "fix", "--dry-run"}, 2},
	} {
		out := l.jeeves(c.args...)
		assert.Equal(t, c.code, out.code, "%v: %s", c.args, out.stderr)
	}
}

func TestOutsideALibrary(t *testing.T) {
	t.Parallel()
	l := settled(t)
	out := l.jeeves("-C", "..", "fix", "--dry-run")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "not inside a library")
}

const books = `
version = 1
kind = "books"

[names]
path = ["{{ author | join(', ') }}", "{{ title }}"]
file = "{{ title }}"
`

// Keeps core from drifting towards music: everything but the kind's own
// reader is shared with the album tests.
func TestEPUB(t *testing.T) {
	t.Parallel()
	l := newLibrary(t, books)
	item := "Austen/P&P"

	var buffer bytes.Buffer
	archive := zip.NewWriter(&buffer)
	for _, entry := range []struct{ name, content string }{
		{"mimetype", "application/epub+zip"},
		{"META-INF/container.xml", `<?xml version="1.0"?>
<container xmlns="urn:oasis:names:tc:opendocument:xmlns:container">
  <rootfiles><rootfile full-path="OEBPS/book.opf"/></rootfiles>
</container>`},
		{"OEBPS/book.opf", `<?xml version="1.0"?>
<package xmlns="http://www.idpf.org/2007/opf" version="3.0">
  <metadata xmlns:dc="http://purl.org/dc/elements/1.1/">
    <dc:title>Pride &amp; prejudice</dc:title>
    <dc:creator>Jane Austen</dc:creator>
    <dc:language>en</dc:language>
    <dc:publisher>Penguin</dc:publisher>
  </metadata>
</package>`},
	} {
		w, err := archive.Create(entry.name)
		assert.NoError(t, err)
		_, err = w.Write([]byte(entry.content))
		assert.NoError(t, err)
	}
	assert.NoError(t, archive.Close())
	l.write(item+"/pp.epub", buffer.String())
	l.write(item+"/.jeeves/lock.toml", `
version = 1
metadata = "none"

[item]
title = "Pride & Prejudice"
author = ["Jane Austen"]
language = "en"
date = "1813-01-28"

[file."1"]
name = "pp.epub"
hash = "sha256:00"
`)
	l.write(item+"/.jeeves/overrides.toml", "[item]\nseries = \"Classics\"\n")

	want := `Austen/P&P
  title:
    - Pride & prejudice
    + Pride & Prejudice
  series:
    + Classics
  date:
    + 1813-01-28
  publisher:
    - Penguin
  folder:
    - Austen/P&P
    + Jane Austen/Pride & Prejudice
  1 filename:
    - pp.epub
    + Pride & Prejudice.epub

6 changes

`
	assert.Equal(t, want, l.ok(item))
}
