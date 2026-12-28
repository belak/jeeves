//go:build testhooks

package e2e

import (
	"crypto/md5"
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

// jeevesEnv runs a command with more in its environment.
func (l library) jeevesEnv(env []string, args ...string) (string, error) {
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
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
