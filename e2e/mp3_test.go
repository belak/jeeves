//go:build testhooks

package e2e

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// mp3 writes an untagged MP3, and returns the hash of its frames.
func (l library) mp3(path string, tone int) string {
	l.t.Helper()
	return l.generate(path, fmt.Sprintf("mp3 %d", tone),
		func() string { return l.encodeMP3(path, tone) })
}

func (l library) encodeMP3(path string, tone int) string {
	l.t.Helper()
	l.write(path, "")
	full := l.path(path)
	pcm := full + ".pcm"
	assert.NoError(l.t, os.WriteFile(pcm, samples(tone), 0o644))
	run(l.t, "lame", "--silent", "-r", "-s", "44.1", "-m", "m", pcm, full)
	assert.NoError(l.t, os.Remove(pcm))
	return fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(l.read(path))))
}

// taglib runs Python's TagLib on a file.
func (l library) taglib(command, path string, args ...string) []string {
	l.t.Helper()
	script := []string{"-I", filepath.Join(scripts, "taglib.py"), command, l.path(path)}
	out := run(l.t, "python3", append(script, args...)...)
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

func (l library) setTags(path string, tags []tag) {
	l.t.Helper()
	var pairs []string
	for _, tag := range tags {
		pairs = append(pairs, tag.name+"="+tag.value)
	}
	l.taglib("set", path, pairs...)
}

const bonusPath = "in/bonus.MP3"

// bonus is a library whose album in "in" is one untagged MP3, which the
// lockfile has much to say about.
func bonus(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	hash := l.mp3(bonusPath, 3)
	l.write("in/.jeeves/lock.toml", `
version = 1
metadata = "musicbrainz:7e2d1c3a"
[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"
genre = "Jazz"
mb_albumid = "album"
[file."1-01"]
name = "bonus.MP3"
hash = "`+hash+`"
title = "Bönus"
artist_credit = ["Miles Davis"]
composer = "Bill Evans"
comment = "hi"
number = 1
disc = 1
mb_trackid = "recording"
mb_artistid = ["one", "two"]
`)
	return l
}

const fixedBonus = album + "/01. Bönus.mp3"

// bonusTags are what the fixed file holds, without ReplayGain.
func bonusTags() []string {
	return []string{
		"ALBUM=Kind of Blue",
		"ALBUMARTIST=Miles Davis",
		"ARTIST=Miles Davis",
		"COMMENT=hi",
		"COMPOSER=Bill Evans",
		"DATE=1959-08-17",
		"DISCNUMBER=1",
		"DISCTOTAL=1",
		"GENRE=Jazz",
		"MUSICBRAINZ_ALBUMID=album",
		"MUSICBRAINZ_ARTISTID=one",
		"MUSICBRAINZ_ARTISTID=two",
		"MUSICBRAINZ_TRACKID=recording",
		"TITLE=Bönus",
		"TRACKNUMBER=1",
		"TRACKTOTAL=1",
	}
}

// measuredBonusTags is what bonusTags become once the audio is measured.
func measuredBonusTags() []string {
	tags := bonusTags()
	at := slices.Index(tags, "TITLE=Bönus")
	return slices.Insert(tags, at,
		"REPLAYGAIN_ALBUM_GAIN=3.23 dB",
		"REPLAYGAIN_ALBUM_PEAK=0.329437",
		"REPLAYGAIN_TRACK_GAIN=3.23 dB",
		"REPLAYGAIN_TRACK_PEAK=0.329437",
	)
}

// assertBare checks that an MP3 is an ID3v2.4 tag and then these frames, with
// nothing after them.
func assertBare(t *testing.T, l library, path, hash string) {
	t.Helper()
	data := l.read(path)
	assert.HasPrefix(t, data, "ID3\x04\x00\x00")
	size := 0
	for _, b := range []byte(data[6:10]) {
		size = size<<7 | int(b)
	}
	assert.Equal(t, hash, fmt.Sprintf("mpeg-md5:%x",
		md5.Sum([]byte(data[10+size:]))), "the audio changed")
}

func TestMP3(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	hash := fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(l.read(bonusPath))))
	// Measuring replaces the values that it has.
	gains := albumTags("", "")[9:]
	l.setTags(bonusPath, append(append(albumTags("1/2", "Bonus")[:9], gains...),
		tag{"MUSICBRAINZ_TRACKID", "old"},
		tag{"LYRICS", "la la"},
		tag{"PUBLISHER", "Columbia"},
		tag{"CUSTOM", "x"},
		tag{"REPLAYGAIN_REFERENCE_LOUDNESS", "89.0 dB"},
	))
	l.write("../c.jpg", "\xff\xd8\xff\xe0 a picture")
	l.taglib("pictures", bonusPath, "Front Cover=mine="+l.path("../c.jpg"))
	covers := l.taglib("covers", bonusPath)
	assert.Equal(t, 1, len(covers))

	screen := l.ok("in")
	for _, lost := range []string{
		"PUBLISHER:\n    - Columbia",
		"CUSTOM:\n    - x",
		"- la la",
		"- 89.0",
		// TagLib adds an ID3v1 tag, which only repeats the values.
		"ID3v1 tag:\n    - (data)",
	} {
		assert.Contains(t, screen, lost)
	}
	l.fix(".")

	want := measuredBonusTags()
	assert.Equal(t, want, l.taglib("get", fixedBonus))
	assert.Equal(t, covers, l.taglib("covers", fixedBonus))
	assertBare(t, l, fixedBonus, hash)
}

// Lame writes ID3v2.3, which keeps the year apart from the rest of the date,
// and ID3v1.
func TestOldMP3Tags(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	plain := l.path(bonusPath + ".plain")
	assert.NoError(t, os.Rename(l.path(bonusPath), plain))
	run(t, "lame", "--silent", "--mp3input", "--add-id3v2", "--tt", "Old",
		"--ty", "1959", "--tg", "8", "--tn", "1/2", plain, l.path(bonusPath))
	assert.NoError(t, os.Remove(plain))
	l.correctHash("in")

	screen := l.ok("in")
	for _, change := range []string{
		"date:\n    - 1959\n    +", "title:\n    - Old\n",
	} {
		assert.Contains(t, screen, change)
	}
	assert.NotContains(t, screen, "  genre:", "it is Jazz already")
	assert.NotContains(t, screen, "TYER")
	l.fix(".")
}

// correctHash puts the hash that the only file of an item has in its lockfile,
// which the error about a wrong one says.
func (l library) correctHash(item string) {
	l.t.Helper()
	message := l.fails(item)
	line := func(label string) string {
		_, rest, ok := strings.Cut(message, label)
		assert.True(l.t, ok, "%s", message)
		first, _, _ := strings.Cut(rest, "\n")
		return first
	}
	l.edit(item+"/.jeeves/lock.toml", line("expected: "), line("found: "), 1)
}

func syncsafe(n int) string {
	return string([]byte{byte(n >> 21 & 127), byte(n >> 14 & 127),
		byte(n >> 7 & 127), byte(n & 127)})
}

// id3Tag is an ID3v2 tag of a version, with these frames' IDs and bodies.
func id3Tag(version int, frames ...[2]string) string {
	var body strings.Builder
	for _, frame := range frames {
		size := len(frame[1])
		body.WriteString(frame[0])
		switch version {
		case 2:
			body.Write(binary.BigEndian.AppendUint32(nil, uint32(size))[1:])
		case 3:
			body.Write(binary.BigEndian.AppendUint32(nil, uint32(size)))
			body.WriteString("\x00\x00")
		case 4:
			body.WriteString(syncsafe(size) + "\x00\x00")
		}
		body.WriteString(frame[1])
	}
	return "ID3" + string([]byte{byte(version), 0, 0}) +
		syncsafe(body.Len()) + body.String()
}

// Every value that TagLib reads and writing loses is shown, and the pictures
// stay.
func TestID3v2Versions(t *testing.T) {
	t.Parallel()
	picture := "\xff\xd8\xff\xe0 a picture"
	for version, c := range map[int]struct {
		frames [][2]string
		shown  []string
	}{
		2: {
			[][2]string{
				{"TT2", "\x00Old"}, {"TYE", "\x001959"}, {"TDA", "\x001708"},
				{"COM", "\x00engx\x00note"}, {"POP", "me\x00\x05"},
				{"PIC", "\x00JPG\x04back\x00" + picture},
			},
			[]string{
				"title:\n    - Old\n", "COMMENT:X:\n    - note\n",
			},
		},
		3: {
			[][2]string{
				{"TIT2", "\x00Old"}, {"TYER", "\x001959"},
				{"TDAT", "\x001708"}, {"TCON", "\x00(8)"},
				{"PRIV", "me\x00data"}, {"GEOB", "\x00data"},
				{"APIC", "\x00image/jpeg\x00\x04back\x00" + picture},
			},
			[]string{"date:\n    - 1959-08-17\n"},
		},
		4: {
			[][2]string{
				{"TIT2", "\x03Old"}, {"TCON", "\x03Jazz\x00Modal"},
				{"TPE1", "\x03A\x00B"}, {"TCOM", "\x03C"},
				{"TCOM", "\x03D"}, {"COMM", "\x03eng\x00hi\x00there"},
				{"XYZW", "?"}, {"TXXX", "\x03MOOD\x00"},
				{"APIC", "\x00image/jpeg\x00\x04back\x00" + picture},
			},
			[]string{
				"genre:\n    - Jazz\n    - Modal\n    + Jazz\n",
				"artist:\n    - A\n    - B\n",
				"composer:\n    - C\n    - D\n",
				"MOOD:\n    - \n",
			},
		},
	} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			t.Parallel()
			// A date before 2.4 is complete without its day.
			l := bonus(t)
			audio := l.read(bonusPath)
			hash := fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(audio)))
			l.write(bonusPath, id3Tag(version, c.frames...)+audio)
			screen := l.ok("in")
			for _, want := range c.shown {
				if version == 3 && strings.HasPrefix(want, "date:") {
					assert.NotContains(t, screen, "  date:")
					assert.NotContains(t, screen, "TDAT")
					continue
				}
				assert.Contains(t, screen, want)
			}
			l.fix(".")
			assertBare(t, l, fixedBonus, hash)
			assert.Equal(t, measuredBonusTags(), l.taglib("get", fixedBonus))
			assert.Equal(t, []string{fmt.Sprintf(
				"Back Cover, image/jpeg, back, %x", md5.Sum([]byte(picture))),
			}, l.taglib("covers", fixedBonus))
		})
	}
}

func TestPicturesInAnMP3Survive(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	var args []string
	for i, kind := range []string{"Front Cover", "Back Cover", "Artist"} {
		name := "../" + strconv.Itoa(i)
		l.write(name, "\x89PNG\r\n\x1a\n"+strings.Repeat(kind, 1+i*30_000))
		args = append(args, kind+"=ünd "+kind+"="+l.path(name))
	}
	l.taglib("pictures", bonusPath, args...)
	before := l.taglib("covers", bonusPath)
	assert.Equal(t, 3, len(before))
	l.fix(".")
	assert.Equal(t, before, l.taglib("covers", fixedBonus))
}

func apeTag(key, value string) string {
	le := binary.LittleEndian
	item := le.AppendUint32(nil, uint32(len(value)))
	item = le.AppendUint32(item, 0)
	item = append(append(item, key+"\x00"...), value...)
	footer := []byte("APETAGEX")
	footer = le.AppendUint32(footer, 2000)
	footer = le.AppendUint32(footer, uint32(len(item)+32))
	footer = le.AppendUint32(footer, 1)
	footer = append(footer, make([]byte, 12)...)
	return string(item) + string(footer)
}

func TestAPEAndID3v1AreShownAndRemoved(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	l.fix(".")
	audio := l.read(fixedBonus)
	id3v1 := "TAGA title" + strings.Repeat("\x00", 83) + "1959" +
		"a comment" + strings.Repeat("\x00", 19) + "\x00\x07\x08"
	l.write(fixedBonus, audio+apeTag("MOOD", "calm")+id3v1)

	screen := l.ok(album)
	for _, want := range []string{
		"APE tag:\n    - (data)\n", "ID3v1 tag:\n    - (data)\n",
		"\n2 changes\n",
	} {
		assert.Contains(t, screen, want)
	}
	l.fix(".")
	assert.Equal(t, audio, l.read(fixedBonus))
}

func TestDamagedMP3sAreErrors(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		damage func(audio string) string
		want   string
	}{
		"a cut tag": {func(string) string {
			return id3Tag(4, [2]string{"TIT2", "\x03Title"})[:15]
		}, "its ID3v2 tag is cut off"},
		"a cut APE tag": {func(audio string) string {
			ape := apeTag("MOOD", "calm")
			return audio[:0] + "\xff\xfb" + ape[len(ape)-32:]
		}, "its APE tag is damaged"},
		"not an MP3": {func(string) string {
			return "not audio"
		}, "there is no MPEG frame"},
		"other audio": {func(audio string) string {
			return audio[:len(audio)-1]
		}, "content doesn't match the lockfile"},
	} {
		l := bonus(t)
		l.write(bonusPath, c.damage(l.read(bonusPath)))
		assert.Contains(t, l.yesFails(), c.want, "%s", name)
	}
}

// A genre that TagLib takes for a number can't be written.
func TestAValueThatDoesNotReadBackStopsTheFix(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	l.write("in/.jeeves/overrides.toml", "[item]\ngenre = \"17\"\n")
	before := l.read(bonusPath)
	assert.Contains(t, l.yesFails(), "genre didn't read back")
	assert.Equal(t, before, l.read(bonusPath))
}

// cacheFile returns the only file that the cache in folder holds.
func cacheFile(t *testing.T, folder string) string {
	t.Helper()
	files, err := filepath.Glob(folder + "/jeeves/hashes/*")
	assert.NoError(t, err)
	assert.Equal(t, 1, len(files), "%v", files)
	return files[0]
}

// jeevesEnv runs a command with more in its environment.
func (l library) jeevesEnv(env []string, args ...string) (string, error) {
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestMP3HashesAreCached(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	folder := t.TempDir()
	// On FAT, a change can keep the size and time, so that the cache is still
	// used.
	env := []string{"JEEVES_FAT=" + l.root, "XDG_CACHE_HOME=" + folder}
	works := func(args ...string) string {
		out, err := l.jeevesEnv(env, args...)
		assert.NoError(t, err, "%s", out)
		return out
	}

	works("status")
	file := cacheFile(t, folder)
	content, err := os.ReadFile(file)
	assert.NoError(t, err)
	before, _, ok := strings.Cut(string(content), "mpeg-md5:")
	assert.True(t, ok, "%s", content)

	// A cached hash that would be an error is calculated again.
	assert.NoError(t, os.WriteFile(
		file, []byte(before+`mpeg-md5:00"}}`), 0o600))
	works("status")
	again, err := os.ReadFile(file)
	assert.NoError(t, err)
	assert.Equal(t, string(content), string(again))

	// One that can't be read is the same as none.
	assert.NoError(t, os.WriteFile(file, []byte("nonsense"), 0o600))
	works("fix", "--yes")
	// The written file is cached as it now is.
	l.keepingTimes(fixedBonus)
	assert.Equal(t, "no changes\n", works("fix", "--yes"))
}

func TestACacheThatCantBeWrittenIsNoError(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	l := bonus(t)
	folder := t.TempDir()
	chmod(t, folder, 0o555)
	out, err := l.jeevesEnv(
		[]string{"XDG_CACHE_HOME=" + folder}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)

	// One in a library isn't written to.
	other := bonus(t)
	out, err = other.jeevesEnv(
		[]string{"XDG_CACHE_HOME=" + other.path("cache")}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	assert.False(t, other.exists("cache"))
}

// FAT keeps less of a file's times, and has no inodes.
func TestFixOnFAT(t *testing.T) {
	t.Parallel()
	l := bonus(t)
	folder := t.TempDir()
	env := []string{"JEEVES_FAT=" + l.root, "XDG_CACHE_HOME=" + folder}
	out, err := l.jeevesEnv(env, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	out, err = l.jeevesEnv(env, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	assert.Equal(t, "no changes\n", out)
	// One for the folder where it was, and one for where it is.
	files, err := filepath.Glob(folder + "/jeeves/hashes/*")
	assert.NoError(t, err)
	assert.Equal(t, 2, len(files))
	for _, file := range files {
		content, err := os.ReadFile(file)
		assert.NoError(t, err)
		assert.Contains(t, string(content), ",0,0,0,0]")
	}
}

// mixed is messy with its second track as an MP3.
func mixed(t *testing.T) library {
	t.Helper()
	l := messy(t)
	flac := strings.TrimSpace(run(t, "metaflac", "--show-md5sum",
		l.path(kob+"/b.flac")))
	assert.NoError(t, os.Remove(l.path(kob+"/b.flac")))
	hash := l.mp3(kob+"/b.mp3", 2)
	l.setTags(kob+"/b.mp3", albumTags("2", "blue in green"))
	l.edit(kob+"/.jeeves/lock.toml", "b.flac", "b.mp3", 1)
	l.edit(kob+"/.jeeves/lock.toml", "flac-md5:"+flac, hash, 1)
	return l
}

func TestAKillWithAnMP3IsRecoveredFrom(t *testing.T) {
	t.Parallel()
	const second = album + "/02. Blue in Green.mp3"
	var hash string
	// Every file is whole, wherever it is.
	whole := func(l library, at int) {
		t.Helper()
		flacs, mp3s := 0, 0
		for path, content := range snapshot(t, l.root) {
			switch {
			case strings.Contains(path, "/staging/"):
			case strings.HasPrefix(content, "fLaC"):
				run(t, "flac", "--test", "--silent", path)
				flacs++
			case strings.HasPrefix(content, "ID3"):
				_, audio, ok := strings.Cut(content, "\xff\xfb")
				assert.True(t, ok, "%d: %s", at, path)
				sum := md5.Sum([]byte("\xff\xfb" + strings.TrimSuffix(audio,
					id3v1Of(audio))))
				assert.Equal(t, hash, fmt.Sprintf("mpeg-md5:%x", sum),
					"%d: %s", at, path)
				mp3s++
			}
		}
		assert.Equal(t, []int{1, 1}, []int{flacs, mp3s}, "%d", at)
	}
	pristine := mixed(t)
	for at := 1; ; at += stride(1) {
		l := pristine.copy(t)
		lock := l.read(kob + "/.jeeves/lock.toml")
		_, rest, _ := strings.Cut(lock, "mpeg-md5:")
		digest, _, _ := strings.Cut(rest, `"`)
		hash = "mpeg-md5:" + digest
		crash := func(at int) bool {
			cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), "fix", "--yes")
			out, err := cmd.CombinedOutput()
			if err == nil {
				return false
			}
			status := cmd.ProcessState.Sys().(syscall.WaitStatus)
			assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
			return true
		}
		if !crash(at) {
			assert.True(t, at > 12, "only %d crash points", at)
			break
		}
		whole(l, at)
		crash(1)
		whole(l, at)
		l.yes()
		l.assertSettled()
		assert.SliceContains(t, l.taglib("get", second), "TITLE=Blue in Green")
		assert.SliceContains(t, l.tags(first), "TITLE=So What")
	}
}

// id3v1Of returns the ID3v1 tag at the end of data, if there is one.
func id3v1Of(data string) string {
	if at := len(data) - 128; at >= 0 && data[at:at+3] == "TAG" {
		return data[at:]
	}
	return ""
}
