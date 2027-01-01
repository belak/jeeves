//go:build testhooks

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

const (
	first  = album + "/01. So What.flac"
	second = album + "/02. Blue in Green.flac"
	kob    = "incoming/kob"
)

// messy is an album that needs its tags written, its files renamed, and its
// folder moved.
func messy(t *testing.T) library {
	t.Helper()
	one := append(albumTags("1/2", "so what"), tag{"ENCODER", "Some Ripper"})
	l := kindOfBlue(t, kob, [2]track{
		{"a.flac", one},
		{"b.flac", albumTags("2", "blue in green")},
	})
	l.write(kob+"/rip.log", "log")
	l.write(kob+"/.jeeves/overrides.toml", "# mine\n[item]\ngenre = \"Jazz\"\n")
	return l
}

// tags returns a file's Vorbis comments, sorted.
func (l library) tags(path string) []string {
	l.t.Helper()
	out := run(l.t, "metaflac", "--export-tags-to=-", l.path(path))
	lines := strings.Split(strings.TrimSuffix(out, "\n"), "\n")
	slices.Sort(lines)
	return lines
}

// idTag is the tag with the ID that an item's lockfile has for a file.
func (l library) idTag(item, key string) string {
	l.t.Helper()
	_, entry, ok := strings.Cut(
		l.read(item+"/.jeeves/lock.toml"), "[file.'"+key+"']\n")
	assert.True(l.t, ok, "%s", key)
	entry, _, _ = strings.Cut(entry, "\n[")
	_, id, ok := strings.Cut(entry, "\nid = '")
	assert.True(l.t, ok, "%s", entry)
	id, _, _ = strings.Cut(id, "'")
	return "JEEVES_ID=" + id
}

func (l library) exists(path string) bool {
	_, err := os.Lstat(l.path(path))
	return err == nil
}

// yes runs fix --yes, which has to work.
func (l library) yes(args ...string) string {
	l.t.Helper()
	out := l.jeeves(append([]string{"fix", "--yes"}, args...)...)
	assert.Equal(l.t, 0, out.code, "%s%s", out.stdout, out.stderr)
	return out.stdout
}

// yesFails runs fix --yes, which has to fail.
func (l library) yesFails(args ...string) string {
	l.t.Helper()
	out := l.jeeves(append([]string{"fix", "--yes"}, args...)...)
	assert.Equal(l.t, 1, out.code, "%s%s", out.stdout, out.stderr)
	return out.stderr
}

// fix fixes a path, and checks that doing it again changes nothing.
func (l library) fix(path string) string {
	l.t.Helper()
	out := l.yes(path)
	l.assertSettled()
	return out
}

func (l library) assertSettled() {
	l.t.Helper()
	before := snapshot(l.t, l.root)
	assert.Equal(l.t, "no changes\n", l.yes())
	assert.Equal(l.t, before, snapshot(l.t, l.root))
}

// env runs a command with more in its environment.
func (l library) env(env string, args ...string) *exec.Cmd {
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env)
	return cmd
}

func assertFixed(t *testing.T, l library) {
	t.Helper()
	l.assertSettled()
	assert.Equal(t, []string{
		"ALBUM=Kind of Blue",
		"ALBUMARTIST=Miles Davis",
		"ARTIST=Miles Davis",
		"DATE=1959-08-17",
		"DISCNUMBER=1",
		"DISCTOTAL=1",
		"GENRE=Jazz",
		l.idTag(album, "1-01"),
		"REPLAYGAIN_ALBUM_GAIN=2.74 dB",
		"REPLAYGAIN_ALBUM_PEAK=0.302124",
		"REPLAYGAIN_TRACK_GAIN=2.74 dB",
		"REPLAYGAIN_TRACK_PEAK=0.302124",
		"TITLE=So What",
		"TRACKNUMBER=1",
		"TRACKTOTAL=2",
	}, l.tags(first))
	assert.SliceContains(t, l.tags(second), "TITLE=Blue in Green")
	assert.Equal(t, "log", l.read(album+"/rip.log"))
	overrides := l.read(overridesPath)
	assert.HasPrefix(t, overrides, "# mine\n")
	assert.False(t, l.exists("incoming"), "empty folders are removed")

	// Nothing is left over, and the audio still decodes to the same thing.
	entries, err := os.ReadDir(l.path(album + "/.jeeves"))
	assert.NoError(t, err)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	assert.Equal(t, []string{"lock.toml", "overrides.toml"}, names)
	run(t, "flac", "--test", "--silent", l.path(first), l.path(second))
}

// wholeAudio checks that both files are whole, wherever they are.
func wholeAudio(t *testing.T, l library, context string) {
	t.Helper()
	count := 0
	for path, content := range snapshot(t, l.root) {
		if strings.Contains(path, "/staging/") ||
			!strings.HasPrefix(content, "fLaC") {
			continue
		}
		run(t, "flac", "--test", "--silent", path)
		count++
	}
	assert.Equal(t, 2, count, "%s", context)
}

func TestFixesTagsNamesAndFolder(t *testing.T) {
	t.Parallel()
	l := messy(t)
	assert.HasSuffix(t, l.yes(), "fixed 1 item\n")
	assertFixed(t, l)
}

// The core tests try every point. This kills a real process once, late enough
// that every file is out of the way, and again while it recovers.
func TestAKillIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	l := messy(t)
	for at := 1; !l.exists(kob + "/.jeeves/renaming/1"); at++ {
		assert.True(t, l.crash(at, nil, "fix", "--yes"), "%d", at)
	}
	wholeAudio(t, l, "killed")
	before := snapshot(t, l.root)
	out := l.jeeves("status")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "an earlier run was interrupted")
	assert.Equal(t, before, snapshot(t, l.root))

	assert.True(t, l.crash(1, nil, "fix", "--yes"))
	wholeAudio(t, l, "killed again")
	l.yes()
	assertFixed(t, l)
}

func TestAsksBeforeChangingAnything(t *testing.T) {
	t.Parallel()
	l := messy(t)
	before := snapshot(t, l.root)
	out := l.jeeves("fix")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stdout, "  genre:\n    + Jazz\n")
	assert.Contains(t, out.stderr, "can't ask for approval without a terminal")
	assert.Equal(t, before, snapshot(t, l.root))

	// Python gives the command a terminal.
	answer := func(input string) string {
		cmd := exec.Command("python3", "-I", "-c",
			"import pty, sys; sys.exit(pty.spawn(sys.argv[1:]) >> 8)",
			jeeves, cliMode, "fix")
		cmd.Dir = l.root
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.Output()
		assert.NoError(t, err, "%s", out)
		return string(out)
	}
	said := answer("what\nN\n")
	assert.Contains(t, said, "Make these changes? [y/N] ")
	assert.Contains(t, said, "answer yes or no")
	assert.Contains(t, said, "nothing was changed")
	assert.Equal(t, before, snapshot(t, l.root))
	assert.Contains(t, answer("\n"), "nothing was changed")
	assert.Contains(t, answer("YES\n"), "fixed 1 item")
	assertFixed(t, l)
}

func TestStatusSummarizesEachItem(t *testing.T) {
	t.Parallel()
	l := messy(t)
	l.write(kob+"/stray.flac", "")
	before := snapshot(t, l.root)
	out := l.jeeves("status")
	assert.Equal(t, 0, out.code)
	assert.Equal(t, "incoming/kob: 9 changes\n1 item, 1 out of date\n", out.stdout)
	// It may have to measure the files first.
	assert.HasSuffix(t, out.stderr,
		"warning: not in the lockfile: incoming/kob/stray.flac\n")
	assert.Equal(t, before, snapshot(t, l.root))

	l.write("Bad/.jeeves/lock.toml", "version = 9")
	out = l.jeeves("status")
	assert.Equal(t, 1, out.code)
	assert.HasSuffix(t, out.stdout, "2 items, 1 out of date, 1 error\n")

	l.write(kob+"/Scans/.jeeves/lock.toml", "")
	out = l.jeeves("status")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "an item inside another one")
}

func TestInitMakesALibrary(t *testing.T) {
	t.Parallel()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	l := library{t: t, root: dir}
	assert.Equal(t, 1, l.jeeves("init", "films").code)
	assert.Equal(t, 1, l.jeeves("status").code)
	assert.Equal(t, output{0, "created " + dir + "/.jeeves/library.toml\n", ""},
		l.jeeves("init", "music"))
	assert.Equal(t, output{0, "0 items\n", ""}, l.jeeves("status"))
	assert.Equal(t, "no changes\n", l.yes())

	assert.NoError(t, os.Mkdir(l.path("inner"), 0o755))
	assert.Equal(t, 1, l.jeeves("-C", "inner", "init", "music").code)
	out := l.jeeves("init", "music")
	assert.Contains(t, out.stderr, "already in the library")

	books := library{t: t, root: t.TempDir()}
	assert.Equal(t, 0, books.jeeves("init", "books").code)
	assert.Equal(t, output{0, "0 items\n", ""}, books.jeeves("status"))
}

func TestTwoRunsAtOnce(t *testing.T) {
	t.Parallel()
	// One that holds the item stops the other right away.
	l := messy(t)
	held, err := os.Open(l.path(kob + "/.jeeves"))
	assert.NoError(t, err)
	defer held.Close()
	assert.NoError(t, unix.Flock(int(held.Fd()), unix.LOCK_EX))
	before := snapshot(t, l.root)
	assert.Contains(t, l.yesFails(), "another run of jeeves is working on it")
	assert.Equal(t, before, snapshot(t, l.root))
	assert.NoError(t, unix.Flock(int(held.Fd()), unix.LOCK_UN))

	// Two that race never damage anything.
	runs := []*exec.Cmd{l.env("", "fix", "--yes"), l.env("", "fix", "--yes")}
	for _, cmd := range runs {
		assert.NoError(t, cmd.Start())
	}
	for _, cmd := range runs {
		_ = cmd.Wait()
	}
	l.yes()
	assertFixed(t, l)
}
