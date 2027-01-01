//go:build testhooks

package e2e

import (
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const overridesPath2 = album + "/.jeeves/overrides.toml"

// editorScript writes an editor beside the library, which keeps what it was
// shown and then runs these commands on the file "$1".
func (l library) editorScript(commands string) string {
	l.t.Helper()
	l.write("../editor", "#!/bin/sh\ncp \"$1\" \"$0.shown\"\n"+commands+"\n")
	assert.NoError(l.t, os.Chmod(l.path("../editor"), 0o755))
	return l.path("../editor")
}

// uncomment turns a line of the reference into an override.
func uncomment(field, value string) string {
	return "awk -v v='" + field + " = " + value + "' " +
		"'!done && /^#= " + field + " = / { print v; done = 1; next } 1' " +
		"\"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\""
}

// temporary makes the folder that the editor's files go in.
func (l library) temporary() string {
	l.t.Helper()
	assert.NoError(l.t, os.MkdirAll(l.path("../tmp"), 0o755))
	return l.path("../tmp")
}

func (l library) editWith(commands string, args ...string) (string, error) {
	l.t.Helper()
	env := []string{
		"VISUAL=" + l.editorScript(commands), "TMPDIR=" + l.temporary(),
	}
	return l.jeevesEnv(env, append([]string{"edit"}, args...)...)
}

func (l library) edited(commands string, args ...string) string {
	l.t.Helper()
	out, err := l.editWith(commands, args...)
	assert.NoError(l.t, err, "%s", out)
	return out
}

// left is what editors left in the temporary folder. TagLib keeps things
// there too.
func (l library) left() map[string]string {
	l.t.Helper()
	found, err := filepath.Glob(l.temporary() + "/jeeves-*")
	assert.NoError(l.t, err)
	out := map[string]string{}
	for _, folder := range found {
		maps.Copy(out, snapshot(l.t, folder))
		out[folder] = ""
	}
	return out
}

// keptText is what a command says it kept.
func keptText(t *testing.T, out string) string {
	t.Helper()
	_, path, ok := strings.Cut(out, "kept in ")
	assert.True(t, ok, "%s", out)
	path, _, _ = strings.Cut(path, "\n")
	text, err := os.ReadFile(path)
	assert.NoError(t, err)
	return string(text)
}

func TestEditOverridesAField(t *testing.T) {
	t.Parallel()
	l := settled(t)
	out := l.edited(uncomment("genre", `"Jazz"`), "--yes", album)
	assert.Contains(t, out, "  genre:\n    + Jazz\n")
	assert.Contains(t, out, "edited "+album+"\n")
	assert.Equal(t, "[item]   # the whole item\ngenre = \"Jazz\"\n",
		l.read(overridesPath2))
	l.assertSettled()
	assert.SliceContains(t, l.tags(first), "GENRE=Jazz")

	// The next edit shows it, and saving without changes does nothing.
	before := snapshot(t, l.root)
	assert.Equal(t, "no changes\n", l.edited("", "--yes", album))
	assert.Equal(t, before, snapshot(t, l.root))
	shown := l.read("../editor.shown")
	for _, line := range []string{
		"#= genre is only set here",
		`#= album = 'Kind of Blue'   # from musicbrainz`,
		"#= year is 1959, which is calculated",
		`#= lyrics = ""   # not set`,
		`[file.'1-02']   #= 02. Blue in Green.flac`,
		`#= title = 'Blue in Green'   # from musicbrainz`,
	} {
		assert.Contains(t, shown, line+"\n")
	}
	assert.Equal(t, 0, len(l.left()))
}

// crash runs a command that is killed at the nth crash point, and returns
// false if there is no such point.
func (l library) crash(at int, env []string, args ...string) bool {
	l.t.Helper()
	cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), args...)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return false
	}
	status := cmd.ProcessState.Sys().(syscall.WaitStatus)
	assert.Equal(l.t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
	return true
}

// imported is a settled library with an album of three tracks on two discs.
func imported(t *testing.T, s *server) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac("../rip/1-01 a.flac", 1, nil)
	l.flac("../rip/1-02 b.flac", 2, nil)
	l.flac("../rip/2-01 c.flac", 3, nil)
	s.run(l, importRip...)
	return l
}

func TestUpdateOffersNewValuesAndKeepsOverrides(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	asking := "checking the Cover Art Archive for a cover: " + target +
		"\nno changes\n"
	assert.Equal(t, asking, s.run(l, "update", "--yes"))

	path := target + "/.jeeves/overrides.toml"
	l.write(path, "[item]\ndate = \"2001\"\noriginal_date = \"1998\"\n\n"+
		"[file.\"1-01\"]  # mine\ntitle = \"Mine\"\ncomposer = \"C\"\n")
	l.fix(".")
	s.set(releaseID, strings.NewReplacer(
		`"date": "2001-05-02"`, `"date": "2001"`,
		`"1999"`, `"1997"`, `"First"`, `"First!"`, `"Second"`, `"Second!"`,
	).Replace(release))

	before := snapshot(t, l.root)
	out := s.run(l, "update", "--dry-run")
	assert.Equal(t, before, snapshot(t, l.root))
	for _, part := range []string{
		"    - Second\n    + Second!\n",
		"  date: override removed, since the new metadata says the same\n",
		"  original_date: override kept, though the metadata changed to\n" +
			"      1997\n",
		"  1-01 title: override kept, though the metadata changed to\n" +
			"      First!\n",
	} {
		assert.Contains(t, out, part)
	}
	assert.NotContains(t, out, "composer")
	out = s.fails(l, "update")
	assert.Contains(t, out, "without a terminal")
	assert.Equal(t, before, snapshot(t, l.root))

	out = s.run(l, "update", "--yes")
	assert.HasSuffix(t, out, "updated 1 item\n")
	l.assertSettled()
	text := l.read(path)
	assert.NotContains(t, text, "date = \"2001\"")
	assert.Contains(t, text, `original_date = "1998"`)
	assert.Contains(t, text, "# mine\ntitle = \"Mine\"\ncomposer = \"C\"\n")
	assert.True(t, l.exists(target+"/1.02. Second!.flac"))
	assert.Equal(t, asking, s.run(l, "update", "--yes"))
}

// withOverrides is an album whose first file has the overrides that the second
// one's follow.
func withOverrides(t *testing.T) library {
	t.Helper()
	l := settled(t)
	l.write(overridesPath2, "# mine\n[file.\"1-01\"]\ncomposer = \"A\"\n\n"+
		"# his\n[file.\"1-02\"]\ncomposer = \"B\"\n")
	l.fix(".")
	return l
}

func assertRemoved(t *testing.T, l library) {
	t.Helper()
	assert.False(t, l.exists(first))
	assert.True(t, l.exists(second))
	lock := l.read(album + "/.jeeves/lock.toml")
	assert.NotContains(t, lock, "1-01")
	assert.Contains(t, lock, "1-02")
	text := l.read(overridesPath2)
	assert.NotContains(t, text, "1-01")
	assert.NotContains(t, text, `"A"`)
	assert.HasPrefix(t, text, "# mine\n")
	assert.Contains(t, text, "# his\n[file.")
	assert.Contains(t, text, "composer = \"B\"\n")
	// Only the number of tracks is left to correct.
	assert.Contains(t, l.ok(album), "1 change, 1 not shown")
	l.fix(".")
}

func TestRmRemovesAllThereIsOfAFile(t *testing.T) {
	t.Parallel()
	l := withOverrides(t)
	before := snapshot(t, l.root)
	out := l.jeeves("rm", "--dry-run", first)
	assert.Contains(t, out.stdout, "1-01 removed:\n    - 01. So What.flac\n")
	assert.Equal(t, 1, l.jeeves("rm", first).code)
	assert.Equal(t, before, snapshot(t, l.root))

	out = l.jeeves("rm", "--yes", first, "./"+first)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.HasSuffix(t, out.stdout, "removed 1 file\n")
	assertRemoved(t, l)
}
