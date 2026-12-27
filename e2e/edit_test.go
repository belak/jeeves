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

func (l library) refusesEdit(commands string, args ...string) string {
	l.t.Helper()
	out, err := l.editWith(commands, args...)
	assert.Error(l.t, err, "%s", out)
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

func TestEditCanRenameAndKeepsComments(t *testing.T) {
	t.Parallel()
	l := settled(t)
	mine := "# mine\n[file.\"1-02\"]  # hm\n  composer='B'   # sure\n"
	l.write(overridesPath2, mine)
	l.fix(album)
	out := l.edited(`printf '%s\n' '' '[names]' 'album = "KoB"' >> "$1"`,
		"--yes", album)
	assert.Contains(t, out, "edited Miles Davis/KoB (1959)\n")
	assert.Equal(t, mine+"\n[names]\nalbum = \"KoB\"\n",
		l.read("Miles Davis/KoB (1959)/.jeeves/overrides.toml"))
	l.assertSettled()
}

func TestEditKeepsOddFormatting(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"comments":         "# top\n\n[item]  # it\n# why\ngenre = \"Jazz\"  # sure\n# end\n",
		"quoting":          "[ file . '1-02' ]\n\"composer\" = 'B'\n[file.1-01]\ncomposer=\"A\"\n",
		"inline":           "file = { \"1-01\" = { composer = \"A\" } }\n",
		"dotted":           "item.genre = \"Jazz\"\nfile.\"1-01\".composer = \"A\"\n",
		"CRLF":             "# mine\r\n[item]\r\ngenre = \"Jazz\"\r\n",
		"no final newline": "[item]\ngenre = \"Jazz\"",
		"long strings":     "[item]\ncomposer = \"\"\"\n#= mine\n[item]\n\"\"\"\n",
		"names only":       "[file.\"1-01\".names]\ntitle = \"x\"\n",
	}
	for name, mine := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := settled(t)
			l.write(overridesPath2, mine)
			l.yes()
			item := albumOf(t, l)
			path := item + "/.jeeves/overrides.toml"
			before := snapshot(t, l.root)
			assert.Equal(t, "no changes\n", l.edited("", "--yes", item))
			assert.Equal(t, before, snapshot(t, l.root))
			// A change keeps every line that was there.
			appended := "[names]\nalbumartist = \"Miles Davis\""
			out := l.edited("printf '\\n%s\\n' '"+appended+"' >> \"$1\"",
				"--yes", item)
			assert.HasPrefix(t, l.read(path), strings.TrimRight(mine, "\n"),
				"%s", out)
			assert.NotContains(t, l.read(path), "#= title")
			l.assertSettled()
		})
	}
}

// albumOf is the folder of the only item.
func albumOf(t *testing.T, l library) string {
	t.Helper()
	found, err := filepath.Glob(l.path("*/*/.jeeves/lock.toml"))
	assert.NoError(t, err)
	assert.Equal(t, 1, len(found))
	return strings.TrimSuffix(
		strings.TrimPrefix(found[0], l.root+"/"), "/.jeeves/lock.toml")
}

// A line that is uncommented goes to the table that it is shown for, also when
// that table has no heading.
func TestEditATableWithoutAHeading(t *testing.T) {
	t.Parallel()
	for _, mine := range []string{
		"item.genre = \"Jazz\"\nfile.\"1-01\".composer = \"A\"\n",
		"[file.\"1-01\".names]\ntitle = \"x\"\n",
	} {
		l := settled(t)
		l.write(overridesPath2, mine)
		l.yes()
		script := "sed 's/^#= \\(.*\\)lyrics = \"\"   # not set/\\1lyrics = " +
			"\"la\"/' \"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\""
		l.edited(script, "--yes", album)
		l.assertSettled()
		files, err := filepath.Glob(l.path(album + "/*.flac"))
		assert.NoError(t, err)
		assert.Equal(t, 2, len(files))
		for _, path := range files {
			name := album + "/" + filepath.Base(path)
			assert.SliceContains(t, l.tags(name), "LYRICS=la", "%s", mine)
		}
	}
}

func TestEditRefusesWhatIsWrongAndKeepsTheText(t *testing.T) {
	t.Parallel()
	l := settled(t)
	before := snapshot(t, l.root)
	out := l.refusesEdit(`echo 'gerne = "Jazz"' > "$1"`, "--yes", album)
	assert.Contains(t, out, "unknown key: gerne")
	assert.Equal(t, "gerne = \"Jazz\"\n", keptText(t, out))
	assert.Equal(t, before, snapshot(t, l.root))

	// Duplicates, which would be lost if only tomledit read them.
	out = l.refusesEdit(`printf '[item]\ngenre="a"\ngenre="b"\n' > "$1"`,
		"--yes", album)
	assert.Contains(t, out, "genre")
	assert.Equal(t, before, snapshot(t, l.root))

	// Overrides that are already wrong can still be edited.
	l.write(overridesPath2, "[item\n")
	l.edited(`echo '[item]' > "$1"`, "--yes", album)
	assert.Equal(t, "[item\n", l.read("../editor.shown"))
	l.assertSettled()
}

func TestAnEditorThatFails(t *testing.T) {
	t.Parallel()
	l := settled(t)
	before := snapshot(t, l.root)
	out := l.refusesEdit("exit 1", "--yes", album)
	assert.Contains(t, out, "the editor failed")
	assert.NotContains(t, out, "kept in")
	assert.Equal(t, 0, len(l.left()))

	// Unless it saved something first.
	out = l.refusesEdit(`echo '# long' > "$1"; exit 1`, "--yes", album)
	assert.Equal(t, "# long\n", keptText(t, out))
	assert.Equal(t, before, snapshot(t, l.root))
}

func TestEditWithoutApprovalChangesNothing(t *testing.T) {
	t.Parallel()
	l := settled(t)
	before := snapshot(t, l.root)
	script := uncomment("genre", `"Jazz"`)
	out := l.edited(script, "--dry-run", album)
	assert.Contains(t, out, "+ Jazz")
	assert.Contains(t, keptText(t, out), `genre = "Jazz"`)
	assert.NotContains(t, l.edited("", "--dry-run", album), "kept in")
	out = l.refusesEdit(script, album)
	assert.Contains(t, out, "without a terminal")
	assert.Contains(t, keptText(t, out), `genre = "Jazz"`)
	assert.Equal(t, before, snapshot(t, l.root))
}

// The editor can have arguments, and its path and the text's can have spaces.
func TestAnEditorWithArgumentsAndSpaces(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write("../my tools/edit it", "#!/bin/sh\n[ \"$1\" = --wait ] || exit 3\n"+
		"printf '[item]\\ngenre = \"Jazz\"\\n' > \"$2\"\n")
	assert.NoError(t, os.Chmod(l.path("../my tools/edit it"), 0o755))
	assert.NoError(t, os.MkdirAll(l.path("../my tmp"), 0o755))
	for _, variable := range []string{"VISUAL", "EDITOR"} {
		out, err := l.jeevesEnv([]string{
			"VISUAL=", variable + "='" + l.path("../my tools/edit it") +
				"' --wait",
			"TMPDIR=" + l.path("../my tmp"),
		}, "edit", "--yes", album)
		assert.NoError(t, err, "%s", out)
	}
	assert.SliceContains(t, l.tags(first), "GENRE=Jazz")
}

func TestAnItemThatChangesWhileTheEditorIsOpen(t *testing.T) {
	t.Parallel()
	for _, change := range []string{
		"printf '# theirs\\n' > '$item/.jeeves/overrides.toml'",
		"printf '# theirs\\n' >> '$item/.jeeves/lock.toml'",
	} {
		l := settled(t)
		change = strings.ReplaceAll(change, "$item", l.path(album))
		script := change + "\nprintf '[item]\\ngenre = \"Jazz\"\\n' > \"$1\""
		out := l.refusesEdit(script, "--yes", album)
		assert.Contains(t, out, "changed since it was read")
		assert.Contains(t, keptText(t, out), "Jazz")
		theirs := 0
		for path, content := range snapshot(t, l.root) {
			assert.NotContains(t, content, "Jazz", "%s", path)
			theirs += strings.Count(content, "# theirs\n")
		}
		assert.Equal(t, 1, theirs, "%s", change)
	}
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

func TestAKillWhileEditingIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	const old = "# mine\n[item]\ngenre = \"Pop\"\n"
	const new = old + "\n[names]\nalbum = \"KoB\"\n"
	const moved = "Miles Davis/KoB (1959)"
	for at := 1; ; at++ {
		l := settled(t)
		l.write(overridesPath2, old)
		l.fix(album)
		env := []string{"VISUAL=" + l.editorScript(
			`printf '\n[names]\nalbum = "KoB"\n' >> "$1"`)}
		killed := l.crash(at, env, "edit", "--yes", album)
		wholeAudio(t, l, strconv.Itoa(at))
		l.yes()
		l.assertSettled()
		item := albumOf(t, l)
		text := l.read(item + "/.jeeves/overrides.toml")
		if item == moved {
			assert.Equal(t, new, text, "%d", at)
		} else {
			assert.Equal(t, old, text, "%d", at)
		}
		wholeAudio(t, l, strconv.Itoa(at))
		if !killed {
			assert.Equal(t, moved, item)
			assert.True(t, at > 5, "only %d crash points", at)
			break
		}
	}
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
	assert.Equal(t, "no changes\n", s.run(l, "update", "--yes"))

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
	assert.Equal(t, "no changes\n", s.run(l, "update", "--yes"))
}

// An item whose metadata is the same isn't touched, even if it is out of date.
func TestUpdateLeavesAnItemWithTheSameMetadata(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	l.write(target+"/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	before := snapshot(t, l.root)
	assert.Equal(t, "no changes\n", s.run(l, "update", "--yes"))
	assert.Equal(t, before, snapshot(t, l.root))
}

func TestUpdateNeverBringsBackAFile(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	s.run(l, "rm", "--yes", target+"/1.02. Second.flac")
	l.yes()
	s.set(releaseID, strings.ReplaceAll(release, `"First"`, `"First!"`))
	s.run(l, "update", "--yes")
	l.assertSettled()
	assert.NotContains(t, l.read(target+"/.jeeves/lock.toml"), "1-02")
	assert.False(t, l.exists(target+"/1.02. Second.flac"))
}

func TestUpdateSurvivesADeletedEntryAndAMissingTrack(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	before := snapshot(t, l.root)
	s.delete(releaseID)
	out := s.run(l, "update", "--yes")
	assert.Contains(t, out, "warning: ")
	assert.Contains(t, out, "doesn't exist")

	// This one has no second disc.
	out = s.fails(l, "update", "--yes", "--metadata", otherID)
	assert.Contains(t, out, "no match: 2.01. Third.flac")
	assert.Equal(t, before, snapshot(t, l.root))

	// Asking for the deleted one is an error.
	out = s.fails(l, "update", "--yes", "--metadata", releaseID)
	assert.Contains(t, out, "error: ")
}

func TestUpdateSwitchesToAnotherRelease(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	s.run(l, "rm", "--yes", target+"/2.01. Third.flac")
	// Its tracks are 100 ms long, so make one that is far off.
	s.set(otherID, strings.Replace(otherRelease(),
		`"length": 100`, `"length": 60000`, 1))
	out := s.run(l, "update", "--yes", "--metadata", otherID)
	assert.Contains(t, out, "warning: 1-01 is 0:00 long, but should be 1:00\n")
	l.assertSettled()
	item := "The Band/Test Release (1999)"
	assert.True(t, l.exists(item+"/02. Other.flac"))
	lock := l.read(item + "/.jeeves/lock.toml")
	assert.Contains(t, lock, "musicbrainz:"+otherID)
	assert.Contains(t, lock, `metadata_id = 'ot-2'`)

	// Only one item can be switched.
	out = s.fails(l, "update", "--yes", "--metadata", releaseID, ".", "new")
	assert.Contains(t, out, "error: ")
}

func TestUpdateOfAnItemThatChangesMeanwhile(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	s.set(releaseID, strings.ReplaceAll(release, `"Second"`, `"Second!"`))
	path := target + "/.jeeves/overrides.toml"
	out := s.typed(l, "echo '# theirs' > '"+l.path(path)+"'", "y\n", "update")
	assert.Contains(t, out, "changed since it was read")
	assert.Equal(t, "# theirs\n", l.read(path))
	assert.True(t, l.exists(target+"/1.02. Second.flac"))
}

func TestAKillWhileUpdatingIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	const old = "# mine\n[item]\ndate = \"2002\"\n\n[file.\"1-01\"]\ncomposer = \"C\"\n"
	const item = "The Band & Guest/Test Release (2002)"
	s := newServer(t)
	updated := strings.NewReplacer(
		"2001-05-02", "2002", `"Second"`, `"Second!"`).Replace(release)
	for at := 1; ; at++ {
		s.set(releaseID, release)
		l := imported(t, s)
		l.write(target+"/.jeeves/overrides.toml", old)
		l.fix(".")
		s.set(releaseID, updated)
		killed := l.crash(at, s.envs(), "update", "--yes")
		text := l.read(albumOf(t, l) + "/.jeeves/overrides.toml")
		if strings.Contains(text, "date") {
			assert.Equal(t, old, text, "%d", at)
		} else {
			assert.Contains(t, text, `composer = "C"`, "%d", at)
			assert.HasPrefix(t, text, "# mine\n", "%d", at)
		}
		saved := strings.Contains(
			l.read(albumOf(t, l)+"/.jeeves/lock.toml"), "Second!")
		// fix alone finishes what was saved.
		l.yes()
		l.assertSettled()
		assert.Equal(t, saved, l.exists(item+"/1.02. Second!.flac"), "%d", at)
		s.run(l, "update", "--yes")
		l.assertSettled()
		assert.True(t, l.exists(item+"/1.02. Second!.flac"), "%d", at)
		assert.True(t, l.exists(item+"/1.01. First.flac"), "%d", at)
		assert.True(t, l.exists(item+"/2.01. Third.flac"), "%d", at)
		if !killed {
			assert.True(t, at > 6, "only %d crash points", at)
			break
		}
	}
}

func TestAKillWhileSwitchingReleasesIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	const moved = "The Band/Test Release (1999)"
	s := newServer(t)
	switching := []string{"update", "--yes", "--metadata", otherID}
	for at := 1; ; at++ {
		l := imported(t, s)
		s.run(l, "rm", "--yes", target+"/2.01. Third.flac")
		l.yes()
		killed := l.crash(at, s.envs(), switching...)
		saved := strings.Contains(
			l.read(albumOf(t, l)+"/.jeeves/lock.toml"), otherID)
		l.yes()
		l.assertSettled()
		assert.Equal(t, saved, l.exists(moved+"/02. Other.flac"), "%d", at)
		if !saved {
			s.run(l, switching...)
			l.assertSettled()
		}
		assert.True(t, l.exists(moved+"/01. First.flac"), "%d", at)
		assert.True(t, l.exists(moved+"/02. Other.flac"), "%d", at)
		if !killed {
			assert.True(t, at > 6, "only %d crash points", at)
			break
		}
	}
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

func TestRmWorksWhenTheFileIsGone(t *testing.T) {
	t.Parallel()
	l := withOverrides(t)
	assert.NoError(t, os.Remove(l.path(first)))
	l.fails(album)
	out := l.jeeves("rm", "--yes", first)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "- 01. So What.flac (already gone)\n")
	assertRemoved(t, l)
}

func TestRmOfSeveralFiles(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	l := imported(t, s)
	l.write(target+"/.jeeves/overrides.toml",
		"file = {\"1-01\" = {composer = \"A\"}}\n")
	l.yes()
	other := "Miles Davis/Kind of Blue (1959)"
	from := settled(t)
	assert.NoError(t, os.MkdirAll(l.path("Miles Davis"), 0o755))
	assert.NoError(t, os.Rename(from.path(other), l.path(other)))

	// Two of one item and one of another.
	args := []string{"rm", "--yes", target + "/1.01. First.flac",
		target + "/1.02. Second.flac", other + "/02. Blue in Green.flac"}
	out := l.jeeves(args...)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.HasSuffix(t, out.stdout, "removed 3 files\n")
	l.yes()
	l.assertSettled()
	lock := l.read(target + "/.jeeves/lock.toml")
	assert.NotContains(t, lock, "1-01")
	assert.NotContains(t, lock, "1-02")
	assert.NotContains(t, l.read(target+"/.jeeves/overrides.toml"), "1-01")
	assert.NotContains(t, l.read(other+"/.jeeves/lock.toml"), "1-02")

	// One refused item stops the others.
	before := snapshot(t, l.root)
	out = l.jeeves("rm", "--yes", target+"/2.01. Third.flac",
		other+"/01. So What.flac")
	assert.Equal(t, 1, out.code)
	assert.Equal(t, before, snapshot(t, l.root))
}

func TestAKillWhileRemovingIsRecoveredFrom(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	one, two := target+"/1.01. First.flac", target+"/1.02. Second.flac"
	const path = target + "/.jeeves/overrides.toml"
	for at := 1; ; at++ {
		l := imported(t, s)
		l.write(path, "[file.\"1-01\"]\ncomposer = \"A\"\n\n"+
			"[file.\"1-02\"]\ncomposer = \"B\"\n\n"+
			"# kept\n[file.\"2-01\"]\ncomposer = \"C\"\n")
		l.fix(".")
		killed := l.crash(at, nil, "rm", "--yes", one, two)
		assert.Contains(t, l.read(path), "composer = \"C\"", "%d", at)
		// Unless it was done, it can be done again.
		if strings.Contains(l.read(target+"/.jeeves/lock.toml"), "1-01") {
			assert.True(t, killed, "%d", at)
			out := l.jeeves("rm", "--yes", one, two)
			assert.Equal(t, 0, out.code, "%d: %s", at, out.stderr)
		}
		l.yes()
		l.assertSettled()
		assert.False(t, l.exists(one), "%d", at)
		assert.False(t, l.exists(two), "%d", at)
		assert.True(t, l.exists(target+"/2.01. Third.flac"), "%d", at)
		lock := l.read(target + "/.jeeves/lock.toml")
		assert.NotContains(t, lock, "1-01")
		assert.NotContains(t, lock, "1-02")
		assert.Contains(t, lock, "2-01")
		assert.NotContains(t, l.read(path), "1-0")
		assert.Contains(t, l.read(path), "# kept\n")
		if !killed {
			assert.True(t, at > 5, "only %d crash points", at)
			break
		}
	}
}

func TestRmRefusesWhatItDoesNotManage(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(album+"/rip.log", "log")
	l.write(album+"/sub/01. So What.flac", "x")
	before := snapshot(t, l.root)
	for _, c := range []struct {
		paths   []string
		problem string
	}{
		{[]string{album + "/rip.log"}, "not in the lockfile"},
		{[]string{"Miles Davis/x.flac"}, "not a file of an item"},
		{[]string{album}, "not a file of an item"},
		{[]string{album + "/sub/01. So What.flac"}, "not a file of an item"},
		{[]string{first, second}, "delete the folder instead"},
		{[]string{first, album + "/rip.log"}, "not in the lockfile"},
	} {
		out := l.jeeves(append([]string{"rm", "--yes"}, c.paths...)...)
		assert.Equal(t, 1, out.code, "%s", c.problem)
		assert.Contains(t, out.stderr, c.problem)
	}
	assert.Equal(t, before, snapshot(t, l.root))

	// A link isn't the file that was meant.
	assert.NoError(t, os.Rename(l.path(first), l.path("../kept.flac")))
	assert.NoError(t, os.Symlink(l.path("../kept.flac"), l.path(first)))
	out := l.jeeves("rm", "--yes", first)
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "not a regular file")
	assert.True(t, l.exists(first))
}

func TestAFileThatChangesAfterTheReviewOfRm(t *testing.T) {
	t.Parallel()
	l, s := settled(t), newServer(t)
	out := s.typed(l, "echo x >> '"+l.path(first)+"'", "y\n", "rm", first)
	assert.Contains(t, out, "changed since it was read")
	assert.True(t, l.exists(first))
	assert.Contains(t, l.read(album+"/.jeeves/lock.toml"), "1-01")
}

func TestUsageOfEditUpdateAndRm(t *testing.T) {
	t.Parallel()
	l := settled(t)
	for _, args := range [][]string{
		{"edit", "a", "b"}, {"rm"}, {"rm", ""}, {"rm", "--all", "x"},
		{"update", "--metadata", "", "a"}, {"edit", "--keep-tags"},
	} {
		assert.Equal(t, 2, l.jeeves(args...).code, "%q", args)
	}
}

func TestRmOfTheOnlyOverriddenFile(t *testing.T) {
	t.Parallel()
	l := settled(t)
	l.write(overridesPath2, "[file.\"1-01\"]\ncomposer = \"A\"\n")
	l.fix(".")
	out := l.jeeves("rm", "--yes", first)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Equal(t, "", l.read(overridesPath2))
	l.fix(".")
}
