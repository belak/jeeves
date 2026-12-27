package e2e

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// withoutMD5 removes the audio MD5 from a FLAC's header, as some encoders
// leave it out.
func (l library) withoutMD5(path string) {
	l.t.Helper()
	flac := []byte(l.read(path))
	// STREAMINFO's MD5 follows the marker, the block header, and 18 bytes.
	copy(flac[4+4+18:], make([]byte, 16))
	l.write(path, string(flac))
}

func (l library) md5(path string) string {
	l.t.Helper()
	return strings.TrimSpace(run(l.t, "metaflac", "--show-md5sum", l.path(path)))
}

func TestAFlacWithoutAnMD5(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.withoutMD5(kob + "/a.flac")
	l.yes()
	l.assertSettled()
	assert.Equal(t, strings.Repeat("0", 32), l.md5(first), "none is added")
	assert.SliceContains(t, l.tags(first), "TITLE=So What")

	// Other audio is noticed.
	other := settled(t)
	other.flac(album+"/01. So What.flac", 99, albumTags("1", "So What"))
	other.withoutMD5(first)
	assert.Contains(t, other.fails(album), "content doesn't match")
}

// script makes a folder with a flac that runs these shell commands.
func script(t *testing.T, commands string) string {
	t.Helper()
	folder := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(folder, "flac"),
		[]byte("#!/bin/sh\n"+commands+"\n"), 0o755))
	return folder
}

func TestFlacThatDoesNotWork(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ path, want string }{
		"missing": {t.TempDir(), "can't run flac: "},
		"failing": {script(t, "echo oh no >&2; exit 3"),
			"flac failed: exit status 3: oh no"},
		"killed": {script(t, "kill -9 $$"), "flac was stopped: signal: killed"},
		"wrong output": {script(t, "echo nonsense"),
			"what flac decoded can't be read"},
	} {
		l := settled(t)
		l.withoutMD5(first)
		before := snapshot(t, l.root)
		out, err := l.jeevesEnv([]string{"PATH=" + c.path}, "fix", "--yes")
		assert.Error(t, err, "%s", name)
		assert.Contains(t, out, c.want, "%s", name)
		assert.Equal(t, before, snapshot(t, l.root), "%s", name)
	}
}

func TestID3TagsAroundAFlac(t *testing.T) {
	t.Parallel()
	l := settled(t)
	id3v2 := id3Tag(4,
		[2]string{"TIT2", "\x03Other"},
		[2]string{"TXXX", "\x03MOOD\x00calm\x00blue"},
		[2]string{"PRIV", "me\x00data"},
		[2]string{"APIC", "\x00image/jpeg\x00\x03\x00jpg"},
	)
	id3v1 := "TAGA title" + strings.Repeat("\x00", 117) + "\xff"
	l.write(first, id3v2+l.read(first)+id3v1)
	blocks, frames := audio(t, l.path(first))

	screen := l.ok(album)
	for _, want := range []string{
		"1-01 ID3v2 TITLE:\n    - Other\n",
		"1-01 ID3v2 MOOD:\n    - calm\n    - blue\n",
		"1-01 ID3v2 PRIV:\n    - (data)\n",
		"1-01 ID3v2 picture:\n    - 17 bytes\n",
		"1-01 ID3v1 title:\n    - A title\n",
		"\n5 changes\n",
	} {
		assert.Contains(t, screen, want)
	}
	// Removing an ID3v1 tag is checked with flac.
	before := snapshot(t, l.root)
	out, err := l.jeevesEnv([]string{"PATH=" + t.TempDir()}, "fix", "--yes")
	assert.Error(t, err)
	assert.Contains(t, out, "can't run flac: ")
	assert.Equal(t, before[l.path(first)], l.read(first))

	l.fix(".")
	after, framesAfter := audio(t, l.path(first))
	assert.Equal(t, blocks, after)
	assert.True(t, frames == framesAfter+id3v1, "the audio changed")
	assert.True(t, bytes.HasPrefix([]byte(l.read(first)), []byte("fLaC")))
	run(t, "flac", "--test", "--silent", l.path(first))
}

func TestADamagedID3v2TagInFrontOfAFlac(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(first, id3Tag(4, [2]string{"tit2", "x"})+l.read(first))
	assert.Contains(t, l.fails(album), "its ID3v2 tag is damaged")
}
