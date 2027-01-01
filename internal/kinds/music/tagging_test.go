//go:build testhooks

package music_test

// What fixing does to the tags of files that other programs wrote. The audio
// always stays as it is.

import (
	"encoding/binary"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/audiotest"
)

// split takes a file apart into its metadata and its audio: an ID3v2 tag in
// front of an MP3, or the blocks of a FLAC.
func split(content string) (metadata, audio string) {
	at := 0
	if strings.HasPrefix(content, "fLaC") {
		at = 4
		for last := false; !last; {
			head := binary.BigEndian.Uint32([]byte(content[at:]))
			last = head>>31 == 1
			at += 4 + int(head&0xffffff)
		}
	} else if strings.HasPrefix(content, "ID3") {
		for _, b := range []byte(content[6:10]) {
			at = at<<7 | int(b)
		}
		at += 10
	}
	return content[:at], content[at:]
}

const jazz = "[item]\ngenre = \"Jazz\"\ndate = \"1959-08-17\"\n" +
	"artist = \"Miles Davis\"\ncomposer = \"Bill Evans\"\n" +
	"comment = \"hi\"\n"

// jazzDuo is duo with more values.
func jazzDuo(t *testing.T) library {
	t.Helper()
	l := duo(t)
	l.override(jazz)
	l.fix()
	return l
}

func TestEveryValueIsWritten(t *testing.T) {
	t.Parallel()
	l := duo(t)
	l.override("[item]\ngenre = \"Jàzz = ❤\"\ndate = \"1959-08-17\"\n" +
		"mb_albumid = \"album\"\n" +
		"[file.\"1-01\"]\ntitle = \"Bönus\"\nnumber = 0\n" +
		"artist = \"Miles Davis\"\n" +
		"mb_artistid = [\"one\", \"two\"]\n" +
		"[file.\"1-02\"]\ntitle = \"Bönus\"\nnumber = 0\ndisc = 2\n" +
		"artist = \"Miles Davis\"\n" +
		"mb_artistid = [\"one\", \"two\"]\n")
	l.fix()
	paths := []string{}
	for name := range l.files(item) {
		if filepath.Ext(name) == ".flac" || filepath.Ext(name) == ".mp3" {
			paths = append(paths, item+"/"+name)
		}
	}
	assert.Equal(t, 2, len(paths))
	for _, path := range paths {
		tags := l.tags(path)
		maps.DeleteFunc(tags, func(name string, _ []string) bool {
			return strings.HasPrefix(name, "REPLAYGAIN_")
		})
		disc := "1"
		if filepath.Ext(path) == ".mp3" {
			disc = "2"
		}
		assert.Equal(t, map[string][]string{
			"ALBUM": {"Album"}, "ALBUMARTIST": {"A"},
			"ARTIST": {"Miles Davis"}, "DATE": {"1959-08-17"},
			"GENRE": {"Jàzz = ❤"}, "TITLE": {"Bönus"},
			"DISCNUMBER": {disc}, "DISCTOTAL": {"2"},
			"TRACKNUMBER":          {"0"},
			"JEEVES_ID":            {l.id(path)},
			"MUSICBRAINZ_ALBUMID":  {"album"},
			"MUSICBRAINZ_ARTISTID": {"one", "two"},
		}, tags)
	}
}

func TestTagsOfOtherPrograms(t *testing.T) {
	t.Parallel()
	id3, frame := audiotest.ID3, audiotest.Frame
	raw, id3v1 := audiotest.RawTag, audiotest.ID3v1
	image := "\xff\xd8\xff\xe0 a picture"
	const data = ":\n    - (data)\n"
	ape, lyrics := audiotest.APE("MOOD", "calm"), audiotest.Lyrics3("LYR00002la")
	// Its size, which leaves itself out, flags, and the size of the padding.
	const extended = "\x00\x00\x00\x06\x00\x00\x00\x00\x00\x00"
	for name, c := range map[string]struct {
		path          string
		front, behind string // of the audio
		shown, hidden []string
		pictures      []string // that stay
	}{
		"ID3v2.2": {path: twoMP3, front: id3(2,
			[2]string{"TT2", "\x00Old"}, [2]string{"TYE", "\x001959"},
			[2]string{"TDA", "\x001708"}, [2]string{"COM", "\x00engx\x00note"},
			[2]string{"POP", "me\x00\x05"},
			[2]string{"PIC", "\x00JPG\x04back\x00" + image}),
			shown:    []string{"title:\n    - Old\n", "COMMENT:X:\n    - note\n"},
			pictures: []string{shown("Back Cover", "image/jpeg", "back", image)}},
		// A date before 2.4 is complete without its day.
		"ID3v2.3": {path: twoMP3, front: id3(3,
			[2]string{"TIT2", "\x00Old"}, [2]string{"TYER", "\x001959"},
			[2]string{"TDAT", "\x001708"}, [2]string{"TCON", "\x00(8)"},
			[2]string{"PRIV", "me\x00data"}, [2]string{"GEOB", "\x00data"},
			[2]string{"APIC", "\x00image/jpeg\x00\x04back\x00" + image}),
			shown: []string{"title:\n    - Old\n"},
			// It is Jazz already.
			hidden:   []string{"  1-02 date:", "TDAT", "TYER", "  1-02 genre:"},
			pictures: []string{shown("Back Cover", "image/jpeg", "back", image)}},
		"a year": {path: twoMP3, front: id3(3, [2]string{"TYER", "\x001959"}),
			shown: []string{"date:\n    - 1959\n    +"}},
		"ID3v2.4": {path: twoMP3, front: id3(4,
			[2]string{"TIT2", "\x03Old"}, [2]string{"TCON", "\x03Jazz\x00Modal"},
			[2]string{"TPE1", "\x03A\x00B"}, [2]string{"TCOM", "\x03C"},
			[2]string{"TCOM", "\x03D"}, [2]string{"COMM", "\x03eng\x00hi\x00there"},
			[2]string{"XYZW", "?"}, [2]string{"TXXX", "\x03MOOD\x00"},
			[2]string{"APIC", "\x00image/jpeg\x00\x04back\x00" + image}),
			shown: []string{"genre:\n    - Jazz\n    - Modal\n    + Jazz\n",
				"artist:\n    - A\n    - B\n", "composer:\n    - C\n    - D\n",
				"MOOD:\n    - \n"},
			pictures: []string{shown("Back Cover", "image/jpeg", "back", image)}},
		"several comments": {path: twoMP3, front: id3(4,
			[2]string{"COMM", "\x03eng\x00hello"},
			[2]string{"COMM", "\x03deu\x00hallo"},
			[2]string{"COMM", "\x03franame\x00salut"},
			[2]string{"USLT", "\x03eng\x00la"},
			[2]string{"TPUB", "\x03Columbia"}),
			shown: []string{"comment:\n    - hello\n    - hallo\n",
				"COMMENT:NAME:\n    - salut\n", "lyrics:\n    - la\n",
				"- Columbia\n"}},
		// The ID of a picture's frame.
		"text like a picture": {path: twoMP3, front: raw(4, 0,
			frame("TPE1", 4, 5, "\x00\x00", "\x03APIC")+strings.Repeat("\x00", 16)),
			shown: []string{"artist:\n    - APIC\n"}},
		// TagLib can't read past it.
		"an extended header": {path: twoMP3, front: raw(3, 0x40,
			extended+frame("TIT2", 3, 4, "\x00\x00", "\x00Old")),
			shown: []string{"ID3v2 tag" + data}},
		// TagLib only reads the first.
		"two ID3v2 tags": {path: twoMP3,
			front: id3(4, [2]string{"TIT2", "\x03one"}) +
				id3(3, [2]string{"TIT2", "\x00two"}),
			shown: []string{"ID3v2 tag" + data}},
		"two ID3v1 tags": {path: twoMP3, behind: id3v1("one") + id3v1("two"),
			shown: []string{"ID3v1 tag" + data}},
		"tags behind the audio": {path: twoMP3,
			behind: ape + lyrics + "TAG+" + strings.Repeat("\x00", 223) + id3v1(""),
			shown: []string{"APE tag" + data, "Lyrics3 tag" + data,
				"TAG+ tag" + data, "ID3v1 tag" + data}},

		"ID3 tags around a FLAC": {path: oneFLAC,
			front: id3(4, [2]string{"TIT2", "\x03Other"},
				[2]string{"PRIV", "me\x00data"},
				[2]string{"APIC", "\x00image/jpeg\x00\x03\x00jpg"}),
			behind: id3v1("A title"),
			shown: []string{"1-01 ID3v2 tag" + data, "1-01 ID3v1 tag" + data,
				"\n2 changes\n"}},
		"two of each around a FLAC": {path: oneFLAC,
			front: id3(4, [2]string{"TIT2", "\x03one"}) +
				id3(3, [2]string{"TIT2", "\x00two"}),
			behind: id3v1("three") + id3v1("four"),
			shown:  []string{"ID3v2 tag" + data, "ID3v1 tag" + data}},
		"a damaged tag in front of a FLAC": {path: oneFLAC,
			front: raw(4, 0, "TIT2\x00\x00\x00\x7f\x00\x00x"),
			shown: []string{"1-01 ID3v2 tag" + data}},
		"other tags behind a FLAC": {path: oneFLAC, behind: lyrics + ape,
			shown: []string{"1-01 APE tag" + data, "1-01 Lyrics3 tag" + data,
				"\n2 changes\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := jazzDuo(t)
			tags := l.tags(c.path)
			metadata, audio := split(l.read(c.path))
			front := c.front
			// A FLAC keeps its own tags, and so does an MP3 with others behind.
			if c.path == oneFLAC || front == "" {
				front += metadata
			}
			l.write(c.path, front+audio+c.behind)
			screen := l.review()
			for _, want := range c.shown {
				assert.Contains(t, screen, want)
			}
			for _, not := range c.hidden {
				assert.NotContains(t, screen, not)
			}
			l.fix()
			assert.Equal(t, tags, l.tags(c.path))
			assert.Equal(t, c.pictures, l.covers(c.path))
			after, rest := split(l.read(c.path))
			assert.True(t, rest == audio, "the audio changed")
			if c.path == oneFLAC {
				program(t, "flac", "--test", "--silent", l.path(c.path))
			} else {
				assert.HasPrefix(t, after, "ID3\x04\x00\x00")
			}
		})
	}
}

func TestFilesThatCannotBeTagged(t *testing.T) {
	t.Parallel()
	frame, raw := audiotest.Frame, audiotest.RawTag
	// A JPEG with the stuffing and markers that an unsynchronized tag has,
	// which TagLib would change.
	image := "\xff\xd8\xff\xe0 a\xff\x00b\xff\x00\x00c\xff\xd9"
	apic := "\x00image/jpeg\x00\x04back\x00" + image
	old := "\x00JPG\x04back\x00" + image
	old = "PIC" + string([]byte{0, 0, byte(len(old))}) + old
	three := frame("APIC", 3, len(apic), "\x00\x00", apic)
	stuffed := unsynchronize(apic)
	length := audiotest.Syncsafe(len(apic))
	front := func(tag string) func(string, string) string {
		return func(_, audio string) string { return tag + audio }
	}
	ape := audiotest.APE("MOOD", "calm")
	announced := []byte(ape)
	announced[len(ape)-32+23] = 0x80 // the flag for a header
	const kept = "a picture that can't be kept"
	for name, c := range map[string]struct {
		path   string
		change func(metadata, audio string) string
		want   string
	}{
		"2.2": {twoMP3, front(raw(2, 0x80, unsynchronize(old))), kept},
		"2.3": {twoMP3, front(raw(3, 0x80, unsynchronize(three))), kept},
		"2.4 by frame": {twoMP3, front(raw(4, 0,
			frame("APIC", 4, len(stuffed), "\x00\x02", stuffed))), kept},
		"2.4 by tag": {twoMP3, front(raw(4, 0x80,
			frame("APIC", 4, len(stuffed), "\x00\x00", stuffed))), kept},
		"2.4 and length": {twoMP3, front(raw(4, 0, frame("APIC", 4,
			len(stuffed)+4, "\x00\x03", length+stuffed))), kept},
		"2.2 falsely": {twoMP3, front(raw(2, 0x80, old)), kept},
		"2.3 falsely": {twoMP3, front(raw(3, 0x80,
			three+strings.Repeat("\x00", 20))), kept},
		"a frame falsely": {twoMP3, front(raw(4, 0,
			frame("APIC", 4, len(apic), "\x00\x02", apic))), kept},
		"a tag falsely": {twoMP3, front(raw(4, 0x80,
			frame("APIC", 4, len(apic), "\x00\x00", apic))), kept},
		"falsely with length": {twoMP3, front(raw(4, 0, frame("APIC", 4,
			len(apic)+4, "\x00\x03", length+apic))), kept},

		"a cut tag": {twoMP3, func(string, string) string {
			return audiotest.ID3(4, [2]string{"TIT2", "\x03Title"})[:15]
		}, "its ID3v2 tag is cut off"},
		"a cut APE tag": {twoMP3, func(string, string) string {
			return "\xff\xfb" + ape[len(ape)-32:]
		}, "its APE tag is damaged"},
		"an APE tag without the header it announces": {twoMP3,
			func(tag, audio string) string {
				return tag + audio + string(announced)
			}, "its APE tag is damaged"},
		"a damaged Lyrics3 tag": {twoMP3, func(tag, audio string) string {
			return tag + audio + "000099LYRICS200"
		}, "its Lyrics3 tag is damaged"},
		"something before the audio": {twoMP3,
			front(audiotest.ID3(4) + strings.Repeat("\x00", 100)),
			"100 bytes between its tags and the first MPEG frame"},
		"not an MP3": {twoMP3, func(string, string) string {
			return "not audio"
		}, "there is no MPEG frame"},
		"other audio without an ID": {twoMP3, func(_, audio string) string {
			return audio[:len(audio)-1]
		}, "content doesn't match the lockfile"},

		"a FLAC with a damaged picture": {oneFLAC, func(m, audio string) string {
			return m[:42] + "\x06\x00\x00\x02no" + m[42:] + audio
		}, kept},
		"a damaged FLAC without an MD5": {oneFLAC, func(m, audio string) string {
			content := []byte(withoutMD5(m + audio))
			for i := range 64 {
				content[len(content)-len(audio)/2+i] ^= 0x55
			}
			return string(content)
		}, "flac failed"},
		"a FLAC that is shorter than it says": {oneFLAC,
			func(m, audio string) string { return saying(30_000, m+audio) },
			"the audio is damaged"},
		"a FLAC without an ID that is longer than it says": {oneFLAC,
			func(string, string) string { return saying(10_000, flac(t, 1)) },
			"content doesn't match the lockfile"},
		"another FLAC without an MD5": {oneFLAC, func(string, string) string {
			return withoutMD5(flac(t, 9))
		}, "content doesn't match the lockfile"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := duo(t)
			l.write(c.path, c.change(split(l.read(c.path))))
			l.assertRefused(c.want)
		})
	}

	// TagLib takes this genre for the number of one.
	l := newLibrary(t)
	l.album(mp3(t, 2))
	l.fix()
	l.override("[item]\ngenre = \"17\"\n")
	l.assertRefused("genre didn't read back")
}

// unsynchronize puts a 0 after each 0xff that could look like audio or like
// this.
func unsynchronize(s string) string {
	var out []byte
	for i := range len(s) {
		out = append(out, s[i])
		if s[i] == 0xff && (i+1 == len(s) || s[i+1] == 0 || s[i+1] >= 0xe0) {
			out = append(out, 0)
		}
	}
	return string(out)
}

// withoutMD5 removes the audio's MD5 from a FLAC's header, as some encoders
// leave it out.
func withoutMD5(flac string) string {
	return flac[:26] + strings.Repeat("\x00", 16) + flac[42:]
}

// saying is a FLAC without an MD5 whose header has this number of samples.
func saying(samples uint32, flac string) string {
	content := []byte(withoutMD5(flac))
	binary.BigEndian.PutUint32(content[22:], samples)
	return string(content)
}

func TestAFLACWithoutAnMD5(t *testing.T) {
	t.Parallel()
	l := duo(t)
	l.write(oneFLAC, withoutMD5(l.read(oneFLAC)))
	l.assertSettled()
	l.override(jazz)
	l.fix()
	assert.Equal(t, []string{"Jazz"}, l.tags(oneFLAC)["GENRE"])
	assert.Equal(t, strings.Repeat("0", 32), strings.TrimSpace(
		program(t, "metaflac", "--show-md5sum", l.path(oneFLAC))),
		"none is added")
}

// A total in the number's tag is never lost unseen.
func TestFoldedTotals(t *testing.T) {
	t.Parallel()
	l := duo(t)
	set := func(tags ...string) {
		t.Helper()
		var args []string
		for _, tag := range tags {
			name, value, _ := strings.Cut(tag, "=")
			args = append(args, "--remove-tag="+name)
			if value != "" {
				args = append(args, "--set-tag="+tag)
			}
		}
		program(t, "metaflac", append(args, l.path(oneFLAC))...)
	}
	// The right total settles, with or without a tag of its own.
	set("TRACKNUMBER=1/2", "DISCNUMBER=1/1")
	l.assertSettled()
	set("TRACKTOTAL=", "DISCTOTAL=")
	l.assertSettled()
	// Without one, it is the total.
	set("TRACKNUMBER=1/12")
	assert.NotEqual(t, "", l.review())
	// Beside one that differs, it is shown as it is.
	set("TRACKTOTAL=2", "DISCNUMBER=1/3", "DISCTOTAL=1")
	screen := l.review()
	assert.Contains(t, screen, "1-01 TRACKNUMBER:\n    - 1/12\n")
	assert.Contains(t, screen, "1-01 DISCNUMBER:\n    - 1/3\n")
	set("TRACKNUMBER=1/x")
	assert.Contains(t, l.review(), "number:\n    - 1/x\n    + 1\n")
	l.fix()
	assert.Equal(t, []string{"1"}, l.tags(oneFLAC)["TRACKNUMBER"])
}

// hashes are the files that the cache keeps hashes in.
func hashes(t *testing.T, cache string) []string {
	t.Helper()
	found, err := filepath.Glob(cache + "/jeeves/hashes/*")
	assert.NoError(t, err)
	return found
}

// On FAT, a file that changed can look as it did. These can't be parallel,
// since they have caches of their own.
func TestTheHashOfAnMP3IsCached(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	l := duo(t)
	t.Setenv("JEEVES_FAT", l.root)
	l.assertSettled()
	assert.Equal(t, 1, len(hashes(t, cache)))
	file := hashes(t, cache)[0]
	content, err := os.ReadFile(file)
	assert.NoError(t, err)
	before, _, ok := strings.Cut(string(content), "mpeg-md5:")
	assert.True(t, ok, "%s", content)
	// A wrong hash is calculated again, and one that can't be read is none.
	for _, wrong := range []string{before + `mpeg-md5:00"}}`, "nonsense"} {
		assert.NoError(t, os.WriteFile(file, []byte(wrong), 0o600))
		l.assertSettled()
		again, err := os.ReadFile(file)
		assert.NoError(t, err)
		assert.Equal(t, string(content), string(again))
	}

	// Other audio of the same size and time is only noticed by a change.
	info, err := os.Stat(l.path(twoMP3))
	assert.NoError(t, err)
	audio := []byte(l.read(twoMP3))
	audio[len(audio)-1] ^= 1
	l.write(twoMP3, string(audio))
	assert.NoError(t,
		os.Chtimes(l.path(twoMP3), time.Time{}, info.ModTime()))
	l.assertSettled()
	l.override("[file.\"1-02\"]\ncomment = \"hi\"\n")
	l.assertRefused("content doesn't match the lockfile")
	assert.Zero(t, hashes(t, cache), "the entry is dropped")
}

func TestHashesAreKeptWhenAnotherFileIsWrong(t *testing.T) {
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	l := duo(t)
	l.write(oneFLAC, withoutMD5(l.read(oneFLAC)))
	l.write(twoMP3, mp3(t, 2)+"more")
	l.assertRefused("content doesn't match the lockfile")
	assert.Equal(t, 1, len(hashes(t, cache)))
	content, err := os.ReadFile(hashes(t, cache)[0])
	assert.NoError(t, err)
	assert.Contains(t, string(content), filepath.Base(oneFLAC))
}

func TestACacheThatCannotBeWritten(t *testing.T) {
	skipRoot(t)
	cache := t.TempDir()
	assert.NoError(t, os.Chmod(cache, 0o555))
	t.Setenv("XDG_CACHE_HOME", cache)
	l := duo(t)
	l.override(jazz)
	l.fix()

	// One in a library isn't written to.
	l = duo(t)
	t.Setenv("XDG_CACHE_HOME", l.path("cache"))
	l.override(jazz)
	l.fix()
	assert.False(t, slices.ContainsFunc(slices.Collect(maps.Keys(l.files("."))),
		func(name string) bool { return strings.HasPrefix(name, "cache") }))
}
