// Package e2e runs the built binary on libraries of generated media.
package e2e

import (
	"bytes"
	"debug/buildinfo"
	"encoding/binary"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

var jeeves string

func TestMain(m *testing.M) {
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "jeeves-e2e")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// The tests must not touch the user's cache.
	if err := os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache")); err != nil {
		panic(err)
	}

	// Nor the real services, whatever a test forgets.
	dead := "http://127.0.0.1:1"
	for _, name := range []string{
		"JEEVES_MUSICBRAINZ_URL", "JEEVES_COVERART_URL",
	} {
		if err := os.Setenv(name, dead); err != nil {
			panic(err)
		}
	}

	jeeves = filepath.Join(dir, "jeeves")
	build := exec.Command(
		"go", "build", "-tags", "testhooks", "-o", jeeves, "../cmd/jeeves")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		panic(err)
	}
	if err := checkTestBuild(jeeves); err != nil {
		panic(err)
	}
	return m.Run()
}

// checkTestBuild refuses a program without the testhooks tag, since the crash
// tests would pass without testing anything.
func checkTestBuild(program string) error {
	info, err := buildinfo.ReadFile(program)
	if err != nil {
		return err
	}
	for _, setting := range info.Settings {
		if setting.Key == "-tags" &&
			slices.Contains(strings.Split(setting.Value, ","), "testhooks") {
			return nil
		}
	}
	return errors.New("jeeves wasn't built with the testhooks tag")
}

const music = `
version = 1
kind = "music"

[names]
path = [
  "{{ albumartist }}",
  "{{ album }}{% if year %} ({{ year }}){% endif %}",
]
file = "{% if discs > 1 %}{{ disc }}.{% endif %}{{ number | pad(2) }}. {{ title }}"
`

const album = "Miles Davis/Kind of Blue (1959)"

type library struct {
	t    *testing.T
	root string
}

func newLibrary(t *testing.T, config string) library {
	t.Helper()
	// Resolved, since macOS keeps temporary folders behind a link.
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	l := library{t: t, root: filepath.Join(base, "library")}
	l.write(".jeeves/library.toml", config)
	return l
}

func (l library) path(path string) string {
	return filepath.Join(l.root, path)
}

func (l library) write(path, content string) {
	l.t.Helper()
	full := l.path(path)
	assert.NoError(l.t, os.MkdirAll(filepath.Dir(full), 0o755))
	assert.NoError(l.t, os.WriteFile(full, []byte(content), 0o644))
}

func (l library) read(path string) string {
	l.t.Helper()
	content, err := os.ReadFile(l.path(path))
	assert.NoError(l.t, err)
	return string(content)
}

type output struct {
	code           int
	stdout, stderr string
}

// jeeves runs a command from the library's root.
func (l library) jeeves(args ...string) output {
	l.t.Helper()
	cmd := exec.Command(jeeves, args...)
	cmd.Dir = l.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		l.t.Fatal(err)
	}
	return output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}

// dryRun runs a dry run on an item, and checks that it writes nothing.
func (l library) dryRun(item string) output {
	l.t.Helper()
	before := snapshot(l.t, l.root)
	out := l.jeeves("fix", "--dry-run", item)
	assert.Equal(l.t, before, snapshot(l.t, l.root), "a dry run wrote something")
	return out
}

// ok returns what a successful dry run printed.
func (l library) ok(item string) string {
	l.t.Helper()
	out := l.dryRun(item)
	assert.Equal(l.t, 0, out.code, "%s", out.stderr)
	return out.stdout
}

// fails returns the errors of a dry run that failed.
func (l library) fails(item string) string {
	l.t.Helper()
	out := l.dryRun(item)
	assert.Equal(l.t, 1, out.code, "%s%s", out.stdout, out.stderr)
	return out.stderr
}

// snapshot is every file below a folder, with its content or link target.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			out[path], err = os.Readlink(path)
			return err
		}
		content, err := os.ReadFile(path)
		out[path] = string(content)
		return err
	})
	assert.NoError(t, err)
	return out
}

type tag struct{ name, value string }

// flac writes a FLAC with the given tags, and returns its audio MD5.
func (l library) flac(path string, tone int, tags []tag) string {
	l.t.Helper()
	l.write(path, "")
	full := l.path(path)
	pcm := full + ".pcm"

	assert.NoError(l.t, os.WriteFile(pcm, samples(tone), 0o644))

	args := []string{
		"--silent", "--force", "--force-raw-format", "--sign=signed",
		"--endian=little", "--channels=1", "--bps=16", "--sample-rate=44100",
	}
	for _, tag := range tags {
		args = append(args, "--tag="+tag.name+"="+tag.value)
	}
	run(l.t, "flac", append(args, "-o", full, pcm)...)
	assert.NoError(l.t, os.Remove(pcm))
	return strings.TrimSpace(run(l.t, "metaflac", "--show-md5sum", full))
}

// samples are 16-bit mono. Only the first one differs, so all have the same
// loudness.
func samples(tone int) []byte {
	var out []byte
	for i := range 19_000 {
		sample := int16(i % 100 * 100)
		if i == 0 {
			sample = int16(tone)
		}
		out = binary.LittleEndian.AppendUint16(out, uint16(sample))
	}
	return out
}

func run(t *testing.T, program string, args ...string) string {
	t.Helper()
	out, err := exec.Command(program, args...).CombinedOutput()
	assert.NoError(t, err, "%s", out)
	return string(out)
}

// albumTags match the lockfile that kindOfBlue writes.
func albumTags(number, title string) []tag {
	return []tag{
		{"ALBUM", "Kind of Blue"},
		{"ALBUMARTIST", "Miles Davis"},
		{"DATE", "1959-08-17"},
		{"DISCTOTAL", "1"},
		{"TITLE", title},
		{"ARTIST", "Miles Davis"},
		{"DISCNUMBER", "1"},
		{"TRACKNUMBER", number},
		{"TRACKTOTAL", "2"},
		{"REPLAYGAIN_ALBUM_GAIN", "2.74 dB"},
		{"REPLAYGAIN_ALBUM_PEAK", "0.302124"},
		{"REPLAYGAIN_TRACK_GAIN", "2.74 dB"},
		{"REPLAYGAIN_TRACK_PEAK", "0.302124"},
	}
}

type track struct {
	name string
	tags []tag
}

// kindOfBlue is a library with an album of two tracks in folder.
func kindOfBlue(t *testing.T, folder string, tracks [2]track) library {
	t.Helper()
	l := newLibrary(t, music)
	lock := `
version = 1
metadata = "musicbrainz:7e2d1c3a"
fetched = 2026-12-24

[item]
album = "Kind of Blue"
albumartist = "Miles Davis"
date = "1959-08-17"
`
	titles := []string{"So What", "Blue in Green"}
	for i, track := range tracks {
		md5 := l.flac(folder+"/"+track.name, i+1, track.tags)
		lock += strings.NewReplacer(
			"$name", track.name, "$n", string(rune('1'+i)), "$md5", md5,
			"$title", titles[i],
		).Replace(`
[file."1-0$n"]
name = "$name"
hash = "flac-md5:$md5"
metadata_id = "track-$n"
title = "$title"
artist_credit = ["Miles Davis"]
disc = 1
number = $n
`)
	}
	l.write(folder+"/.jeeves/lock.toml", lock)
	return l
}

func settled(t *testing.T) library {
	t.Helper()
	return kindOfBlue(t, album, [2]track{
		{"01. So What.flac", albumTags("1", "So What")},
		{"02. Blue in Green.flac", albumTags("2", "Blue in Green")},
	})
}

// edit replaces text in a file of the library.
func (l library) edit(path, old, new string, n int) {
	l.t.Helper()
	text := l.read(path)
	assert.Contains(l.t, text, old)
	l.write(path, strings.Replace(text, old, new, n))
}
