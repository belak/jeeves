//go:build testhooks

// Package e2e runs the CLI in subprocesses on libraries of generated media.
package e2e

import (
	"bytes"
	"embed"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/cli"
)

const cliMode = "--jeeves-test-command"

var jeeves, scripts string

//go:embed testdata/*.py
var pythonScripts embed.FS

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == cliMode {
		os.Exit(cli.Run(os.Args[2:], os.Stdin, os.Stdout, os.Stderr))
	}
	flag.Parse()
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

	// Emptying the disk's own cache is most of the time a run takes. A short one
	// flushes as on a disk that can't, except where a test sets this itself.
	if testing.Short() {
		err := os.Setenv("JEEVES_FAIL_AT", fmt.Sprintf("1:%d", syscall.ENOTSUP))
		if err != nil {
			panic(err)
		}
	}

	jeeves, err = os.Executable()
	if err != nil {
		panic(err)
	}
	scripts = dir
	for _, name := range []string{"pty.py", "taglib.py"} {
		body, err := pythonScripts.ReadFile("testdata/" + name)
		if err != nil {
			panic(err)
		}
		if err := os.WriteFile(filepath.Join(scripts, name), body, 0o600); err != nil {
			panic(err)
		}
	}
	return m.Run()
}

// jeevesCommand reexecs the Go test binary in CLI mode.
func jeevesCommand(args ...string) *exec.Cmd {
	return exec.Command(jeeves, append([]string{cliMode}, args...)...)
}

// shellJeeves names the same entry point in test hook scripts.
func shellJeeves() string {
	return "'" + strings.ReplaceAll(jeeves, "'", "'\\''") + "' " + cliMode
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

// copy is the same library, with its times and the files next to it, in a folder
// of its own.
func (l library) copy(t *testing.T) library {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	base = filepath.Join(base, "copy")
	run(t, "cp", "-Rp", filepath.Dir(l.root), base)
	return library{t: t, root: filepath.Join(base, filepath.Base(l.root))}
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

// stride is how far apart the points of a recovery sweep are. A short run tries
// a few, spread over the whole command, and still ends with one that finishes.
func stride(full int) int {
	if testing.Short() {
		return max(full, 7)
	}
	return full
}

type output struct {
	code           int
	stdout, stderr string
}

// jeeves runs a command from the library's root.
func (l library) jeeves(args ...string) output {
	l.t.Helper()
	cmd := jeevesCommand(args...)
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

// media is a generated file, with the hash of its audio.
type media struct {
	once       sync.Once
	data, hash string
}

// generated has media by what it was made from, since that runs programs.
var generated sync.Map

// generate writes the file for key, which only its first use has to make.
func (l library) generate(path, key string, encode func() string) string {
	l.t.Helper()
	value, _ := generated.LoadOrStore(key, &media{})
	made := value.(*media)
	made.once.Do(func() {
		hash := encode()
		made.data, made.hash = l.read(path), hash
	})
	assert.NotZero(l.t, made.data, "%s could not be made", key)
	l.write(path, made.data)
	return made.hash
}

// flac writes a FLAC with the given tags, and returns its audio MD5.
func (l library) flac(path string, tone int, tags []tag) string {
	l.t.Helper()
	return l.generate(path, fmt.Sprintf("flac %d %q", tone, tags),
		func() string { return l.encodeFLAC(path, tone, tags) })
}

func (l library) encodeFLAC(path string, tone int, tags []tag) string {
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
