package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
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
	return fake(t, "flac", commands)
}

// fake makes a folder with a program of this name, which runs these shell
// commands.
func fake(t *testing.T, program, commands string) string {
	t.Helper()
	folder := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(folder, program),
		[]byte("#!/bin/sh\n"+commands+"\n"), 0o755))
	return folder
}

func TestFlacThatDoesNotWork(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	// Only the second flac, which encodes what the first one decoded.
	encoder := func(commands string) string {
		return script(t, `case "$*" in *--decode*) exec `+real+
			` "$@";; esac; `+commands)
	}
	for name, c := range map[string]struct{ path, want string }{
		"a killed encoder":  {encoder("kill -9 $$"), "flac was stopped"},
		"a failing encoder": {encoder("exit 1"), "flac failed"},
		"an idle encoder":   {encoder("exit 0"), "what flac decoded can't be read"},
		"missing":           {t.TempDir(), "can't run flac: "},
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

func TestASignalWhileHashingLeavesNoTemporaryFile(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	sleep, err := exec.LookPath("sleep")
	assert.NoError(t, err)
	for signal := range signals {
		// The second flac stops jeeves, which started it.
		path := script(t, fmt.Sprintf(`case "$*" in *--decode*) exec %s "$@";; `+
			`esac; kill -%d "$PPID"; exec %s 1`, real, int(signal), sleep))
		l := settled(t)
		l.withoutMD5(first)
		folder := t.TempDir()
		out, err := l.jeevesEnv(
			[]string{"PATH=" + path, "TMPDIR=" + folder}, "status")
		assert.Error(t, err, "%s", out)
		// TagLib also keeps a cache there.
		left, err := filepath.Glob(filepath.Join(folder, "jeeves-*"))
		assert.NoError(t, err)
		assert.Equal(t, 0, len(left), "%s", signal)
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
		"1-01 ID3v2 TIT2:\n    - Other\n",
		"1-01 ID3v2 TXXX MOOD:\n    - calm\n    - blue\n",
		"1-01 ID3v2 PRIV:\n    - (data)\n",
		"1-01 ID3v2 APIC:\n    - (data)\n",
		"1-01 ID3v1 tag:\n    - (data)\n",
		"\n5 changes\n",
	} {
		assert.Contains(t, screen, want)
	}
	// Removing an ID3v1 tag is checked with flac.
	only := t.TempDir()
	metaflac, err := exec.LookPath("metaflac")
	assert.NoError(t, err)
	assert.NoError(t, os.Symlink(metaflac, filepath.Join(only, "metaflac")))
	before := snapshot(t, l.root)
	out, err := l.jeevesEnv([]string{"PATH=" + only}, "fix", "--yes")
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
	_, frames := audio(t, l.path(first))
	l.write(first, rawTag(4, 0, "TIT2\x00\x00\x00\x7f\x00\x00x")+l.read(first))
	assert.Contains(t, l.ok(album),
		"1-01 other ID3v2 data:\n    - (can't be listed)\n")
	l.fix(".")
	_, after := audio(t, l.path(first))
	assert.True(t, frames == after, "the audio changed")
}

func TestMetaflacThatDoesNotWork(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("metaflac")
	assert.NoError(t, err)
	// The last argument is the file.
	const file = `for f; do :; done; `
	for name, c := range map[string]struct{ commands, want string }{
		"missing": {"", "can't run metaflac: "},
		"failing": {"echo oh no >&2; exit 3",
			"metaflac failed: exit status 3: oh no"},
		"killed while it writes": {file + `printf fLaC > "$f"; kill -9 $$`,
			"metaflac was stopped: signal: killed"},
		"idle": {"exit 0", "didn't read back as written"},
		"damaging the audio": {real + ` "$@" || exit; ` + file +
			`python3 -I -c 'import sys
d=bytearray(open(sys.argv[1],"rb").read()); d[-20]^=255
open(sys.argv[1],"wb").write(d)' "$f"`, "writing tags changed the audio"},
		"cutting the audio": {real + ` "$@" || exit; ` + file +
			`python3 -I -c 'import os,sys
os.truncate(sys.argv[1], os.path.getsize(sys.argv[1])-1)' "$f"`,
			"writing tags changed the audio"},
	} {
		l := settled(t)
		l.write(overridesPath, "[item]\ngenre = \"Jazz\"\n")
		before := snapshot(t, l.root)
		path := t.TempDir()
		if name != "missing" {
			path = fake(t, "metaflac", c.commands) + ":" + os.Getenv("PATH")
		}
		out, err := l.jeevesEnv([]string{"PATH=" + path}, "fix", "--yes")
		assert.Error(t, err, "%s", name)
		assert.Contains(t, out, c.want, "%s", name)
		assert.Equal(t, before, snapshot(t, l.root), "%s", name)
	}
}

// The values go to metaflac as they are, whatever the locale.
func TestTagsAreWrittenAsUTF8(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath, "[item]\ngenre = \"Jàzz = ❤\"\n")
	out, err := l.jeevesEnv([]string{"LC_ALL=C"}, "fix", "--yes")
	assert.NoError(t, err, "%s", out)
	assert.SliceContains(t, l.tags(first), "GENRE=Jàzz = ❤")
	l.assertSettled()
}

func TestAPEAndLyrics3TagsAfterAFlac(t *testing.T) {
	t.Parallel()
	l := settled(t)
	_, frames := audio(t, l.path(first))
	l.write(first, l.read(first)+lyrics3("LYR00002la")+apeTag("MOOD", "calm"))
	screen := l.ok(album)
	for _, want := range []string{
		"1-01 APE tag:\n    - (data)\n", "1-01 Lyrics3 tag:\n    - (data)\n",
		"\n2 changes\n",
	} {
		assert.Contains(t, screen, want)
	}
	l.fix(".")
	_, after := audio(t, l.path(first))
	assert.True(t, frames == after, "the audio changed")
}
