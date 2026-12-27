//go:build testhooks

package e2e

// Edits overrides from the review of an import, in a terminal and with a script
// as the editor.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const (
	jazz    = "[item]   # the whole item\ngenre = \"Jazz\"\n"
	tooLong = "bytes, over the limit of 200"
)

var importAsking = []string{"import", "--metadata", releaseID, "../rip"}

func plainRip(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac("../rip/1-01 a.flac", 1, nil)
	l.flac("../rip/1-02 b.flac", 2, nil)
	l.flac("../rip/2-01 c.flac", 3, nil)
	l.temporary()
	return l
}

// longTitle is a server whose release has a first title that is too long for a
// file name.
func longTitle(t *testing.T) *server {
	t.Helper()
	s := newServer(t)
	s.set(releaseID, strings.ReplaceAll(release,
		`"First"`, `"`+strings.Repeat("x", 250)+`"`))
	return s
}

// typeWith runs a command in a terminal and types answers. The editor runs the
// next of these scripts each time, and keeps what it was shown.
func (s *server) typeWith(
	l library, args []string, answers string, scripts ...string,
) string {
	l.t.Helper()
	script := "n=$(($(cat \"$0.runs\" 2>/dev/null || echo 0) + 1))\n" +
		"echo $n > \"$0.runs\"\ncp \"$1\" \"$0.shown$n\"\ncase $n in\n"
	for i, text := range scripts {
		script += strconv.Itoa(i+1) + ")\n" + text + "\n;;\n"
	}
	script += "*) exit 9;;\nesac"
	path := l.editorScript(script)
	_ = os.Remove(l.path("../editor.runs"))
	out := s.typedEnv(l, []string{
		"VISUAL=" + path, "TMPDIR=" + l.temporary(),
	}, answers, args...)
	assert.Equal(l.t, len(scripts), l.runs(), "%s", out)
	return out
}

// runs is how often the editor ran.
func (l library) runs() int {
	l.t.Helper()
	if !l.exists("../editor.runs") {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(l.read("../editor.runs")))
	assert.NoError(l.t, err)
	return n
}

func (l library) shown(run int) string {
	l.t.Helper()
	return l.read("../editor.shown" + strconv.Itoa(run))
}

func appendText(text string) string {
	return "cat >> \"$1\" <<'END'\n" + text + "\nEND"
}

// assertNothing checks that the library has nothing new, and that no text was
// left behind.
func assertNothing(t *testing.T, l library, before map[string]string) {
	t.Helper()
	assert.Equal(t, before, snapshot(t, l.root))
	assert.False(t, l.exists(".jeeves/import"))
	assert.Equal(t, 0, len(l.left()))
}

// takeKept is the text that a command says it kept, which is all it left.
func takeKept(t *testing.T, l library, out string) string {
	t.Helper()
	text := keptText(t, out)
	// The folder and its file.
	assert.Equal(t, 2, len(l.left()))
	_, path, _ := strings.Cut(out, "kept in ")
	path, _, _ = strings.Cut(path, "\n")
	assert.NoError(t, os.RemoveAll(filepath.Dir(path)))
	return text
}

const itemOverrides = target + "/.jeeves/overrides.toml"

func TestATitleThatIsTooLongCanBeOverridden(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), longTitle(t)
	input := l.input()
	mine := "[file.\"1-01\".names]  # too long\ntitle = \"Short\""
	// The first edit doesn't help.
	out := s.typeWith(l, importAsking, "\ny\ny\n",
		uncomment("genre", `"Jazz"`), appendText(mine))
	assert.Equal(t, 2, strings.Count(out, tooLong), "%s", out)
	assert.Equal(t, 2, strings.Count(out, "Edit the overrides? [Y/n]"), "%s", out)
	assert.Equal(t, 1, strings.Count(out, "Import this?"), "%s", out)
	assert.Contains(t, out, "imported "+target+"\n")

	title := strings.Repeat("x", 250)
	assert.Contains(t, l.shown(1),
		"#= title = '"+title+"'   # from musicbrainz\n")
	assert.Contains(t, l.shown(2), "\ngenre = \"Jazz\"\n")
	assert.Equal(t, jazz+mine+"\n", l.read(itemOverrides))
	assert.SliceContains(t, l.tags(target+"/1.01. Short.flac"), "TITLE="+title)
	assert.Equal(t, 0, len(l.left()))
	assert.Equal(t, input, l.input())
	l.assertSettled()
}

func TestAnErrorThatIsNotSolvedImportsNothing(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), longTitle(t)
	before := snapshot(t, l.root)
	for _, answers := range []string{"n\n", "\x04"} {
		out := s.typeWith(l, importAsking, answers)
		assert.Equal(t, 1, strings.Count(out, tooLong), "%s", out)
		assertNothing(t, l, before)
	}

	// What was typed isn't lost.
	out := s.typeWith(l, importAsking, "y\nn\n", uncomment("genre", `"Jazz"`))
	assert.Equal(t, jazz, keptText(t, out))
	assert.Equal(t, before, snapshot(t, l.root))
}

func TestOtherNamesThatCannotBeUsedCanBeOverridden(t *testing.T) {
	t.Parallel()
	// Two that are the same.
	l, s := plainRip(t), newServer(t)
	same := "awk '/^\\[file\\..1-01.\\]/ " +
		"{ print; print \"number = 2\\ntitle = \\\"Second\\\"\"; next } 1' " +
		"\"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\""
	fixed := "sed -i.old 's/^number = 2$/number = 1/' \"$1\"\nrm \"$1.old\""
	out := s.typeWith(l, importAsking, "e\ny\ny\n", same, fixed)
	assert.Contains(t, out, "1-01 and 1-02 would both be named")
	assert.True(t, l.exists(target+"/1.01. Second.flac"), "%s", out)
	l.assertSettled()

	// A folder that exists.
	before := snapshot(t, l.path(target))
	out = s.typeWith(l, importAsking, "y\ny\n",
		appendText("[names]\nalbum = \"Another\""))
	assert.Contains(t, out, "the folder it needs already exists")
	assert.True(t, l.exists("The Band & Guest/Another (2001)"), "%s", out)
	assert.Equal(t, before, snapshot(t, l.path(target)))
	l.assertSettled()

	// An empty one.
	l = plainRip(t)
	s.set(releaseID, strings.ReplaceAll(release, `"Test Release"`, `""`))
	out = s.typeWith(l, importAsking, "y\ny\n", uncomment("album", `"Named"`))
	assert.True(t, l.exists("The Band & Guest/Named (2001)"), "%s", out)
	l.assertSettled()
}

func TestEditsAddUp(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	disc := "awk '{ print } /^\\[file\\..2-01.\\]/ { print \"disc = 3\" }' " +
		"\"$1\" > \"$1.new\" && mv \"$1.new\" \"$1\""
	out := s.typeWith(l, importAsking, "e\ne\ny\n",
		disc, uncomment("genre", `"Jazz"   # sure`))
	assert.Equal(t, 3, strings.Count(out, "Import this?"), "%s", out)
	assert.Equal(t, 1, strings.Count(out, "    + Jazz\n"), "%s", out)

	assert.Contains(t, l.shown(1), "#= discs = 2   # from musicbrainz\n")
	assert.Contains(t, l.shown(1), "[file.'1-01']   #= 1.01. First.flac\n")
	assert.Contains(t, l.shown(2), "#= discs = 3   # calculated\n")
	assert.Contains(t, l.shown(2), "#= disc is overridden here, and is 2 in")
	text := l.read(itemOverrides)
	assert.Contains(t, text, "genre = \"Jazz\"   # sure\n")
	assert.Contains(t, text, "\ndisc = 3\n")
	assert.NotContains(t, text, "#=")
	tags := l.tags(target + "/3.01. Third.flac")
	for _, tag := range []string{"GENRE=Jazz", "DISCNUMBER=3", "DISCTOTAL=3"} {
		assert.SliceContains(t, tags, tag)
	}
	assert.Equal(t, 1, len(s.requests()))
	l.assertSettled()

	// `jeeves edit` agrees.
	out = s.typeWith(l, []string{"edit", target}, "", "")
	assert.Equal(t, "no changes\n", out)
	assert.Contains(t, l.shown(1), "#= discs = 3   # calculated\n")
}

func TestTextThatIsWrongCanBeCorrected(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	before := snapshot(t, l.root)
	wrong := `echo 'gerne = "Jazz"' > "$1"`
	right := `printf '%s\n' '# mine' '[item]' 'genre = "Jazz"' > "$1"`

	for _, answers := range []string{"e\nn\n", "e\n\x04"} {
		out := s.typeWith(l, importAsking, answers, wrong)
		assert.Contains(t, out, "error: overrides.toml: unknown key: gerne")
		assert.Equal(t, "gerne = \"Jazz\"\n", keptText(t, out))
		assert.Equal(t, before, snapshot(t, l.root))
	}
	// Nor does it get lost if the editor fails after that.
	out := s.typeWith(l, importAsking, "e\ny\n",
		wrong, `echo '# newer' > "$1"; exit 1`)
	assert.Equal(t, "# newer\n", keptText(t, out))

	out = s.typeWith(l, importAsking, "e\n\ny\ny\n",
		wrong, `echo '[item' > "$1"`, right)
	assert.Equal(t, 2, strings.Count(out, "Edit it again? [Y/n]"), "%s", out)
	assert.Equal(t, "gerne = \"Jazz\"\n", l.shown(2))
	assert.Equal(t, "[item\n", l.shown(3))
	assert.Equal(t, "# mine\n[item]\ngenre = \"Jazz\"\n", l.read(itemOverrides))
	l.assertSettled()
}

func TestTurningDownAnEditedImportKeepsTheText(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	before := snapshot(t, l.root)
	for _, answers := range []string{"e\nn\n", "EDIT\nNo\n", "e\n\x04"} {
		out := s.typeWith(l, importAsking, answers,
			uncomment("genre", `"Jazz"`))
		assert.Contains(t, out, "    + Jazz\n")
		assert.Contains(t, out, "nothing was changed\nyour edit is kept in ")
		assert.Equal(t, jazz, takeKept(t, l, out))
		assertNothing(t, l, before)
	}
}

func TestEnterImports(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	out := s.typeWith(l, importAsking, "\n")
	assert.Equal(t, 1, strings.Count(out, "Import this? [Y/n/e] "), "%s", out)
	assert.Contains(t, out, "imported "+target+"\n")
	l.assertSettled()
}

func TestNoOrTheEndOfInputImportsNothing(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	before := snapshot(t, l.root)
	for _, answers := range []string{"n\n", "\x04"} {
		out := s.typeWith(l, importAsking, answers)
		assert.Equal(t, 1, strings.Count(out, "Import this?"), "%s", out)
		assert.HasSuffix(t, out, "nothing was changed\n")
		assertNothing(t, l, before)
	}
}

func TestAnAnswerThatIsNotRecognizedIsAskedForAgain(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), longTitle(t)
	before := snapshot(t, l.root)
	out := s.typeWith(l, importAsking, "e\nNO\n")
	assert.Equal(t, 2, strings.Count(out, "Edit the overrides?"), "%s", out)
	assert.Equal(t, 1, strings.Count(out, "answer yes or no\n"), "%s", out)
	assertNothing(t, l, before)

	s = newServer(t)
	out = s.typeWith(l, importAsking, "yess\n\x04")
	assert.Equal(t, 2, strings.Count(out, "Import this?"), "%s", out)
	assert.HasSuffix(t, out, "nothing was changed\n")
	assertNothing(t, l, before)

	out = s.typeWith(l, importAsking, "e\nq\nYES\n", uncomment("genre", `"Jazz"`))
	assert.Equal(t, 3, strings.Count(out, "Import this?"), "%s", out)
	assert.Equal(t, 1, strings.Count(out, "answer yes, no, or edit\n"), "%s", out)
	assert.Equal(t, jazz, l.read(itemOverrides))
	l.assertSettled()

	// Other questions have nothing to edit, and Enter means no.
	before = snapshot(t, l.root)
	out = s.typeWith(l, []string{"edit", target}, "e\n\n",
		uncomment("album", `"Named"`))
	assert.Equal(t, 2, strings.Count(out, "Make these changes? [y/N] "), "%s", out)
	assert.Contains(t, takeKept(t, l, out), `album = "Named"`)
	assertNothing(t, l, before)
}

func TestAFileThatTheEditorDeletesIsWrittenAgain(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	before := snapshot(t, l.root)
	genre := uncomment("genre", `"Jazz"`)
	const remove = `rm "$1"`
	out := s.typeWith(l, importAsking, "e\ne\n", genre, remove)
	assert.Equal(t, l.shown(2), takeKept(t, l, out))
	assert.Contains(t, l.shown(2), "\ngenre = \"Jazz\"\n")
	assertNothing(t, l, before)

	// What can't be read as text is still what the user saved.
	out = s.typeWith(l, importAsking, "e\ne\nn\n", genre, `printf '\377' > "$1"`)
	assert.Equal(t, "\xff", takeKept(t, l, out))

	s.typeWith(l, importAsking, "e\ny\n", genre)
	before = snapshot(t, l.root)
	out = s.typeWith(l, []string{"edit", target}, "y\nn\n",
		`echo 'gerne = "Jazz"' > "$1"`, remove)
	assert.Equal(t, "gerne = \"Jazz\"\n", takeKept(t, l, out))
	assertNothing(t, l, before)
}

func TestAKillAfterAnEditLeavesAllOrNothing(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for at := 1; ; at += stride(1) {
		l := plainRip(t)
		path := l.editorScript(uncomment("genre", `"Jazz"`))
		out := s.typedEnv(l, []string{
			"VISUAL=" + path, "TMPDIR=" + l.temporary(),
			"JEEVES_CRASH_AT=" + strconv.Itoa(at),
		}, "e\ny\n", importAsking...)
		if l.exists(target) {
			l.yes()
			assert.Contains(t, l.read(itemOverrides), `genre = "Jazz"`)
		}
		l.assertSettled()
		if strings.Contains(out, "imported ") {
			assert.True(t, at > 4, "only %d crash points", at)
			break
		}
	}
}

func TestAnEditThatChangesNothing(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	out := s.typeWith(l, importAsking, "e\ne\ny\n", "exit 1", "")
	assert.Contains(t, out, "error: the editor failed")
	assert.Contains(t, out, "no changes to the overrides\n")
	assert.Equal(t, 3, strings.Count(out, "Import this?"), "%s", out)
	assert.Contains(t, out, "imported ")
	assert.False(t, l.exists(itemOverrides))
	assert.Equal(t, 0, len(l.left()))
	l.assertSettled()
}

func TestKeptTagsCanBeEdited(t *testing.T) {
	t.Parallel()
	l, s := newLibrary(t, music), newServer(t)
	long := strings.Repeat("y", 220)
	l.flac("../rip/01. x.flac", 1,
		[]tag{{"ALBUM", "Demo"}, {"ALBUMARTIST", "Me"}, {"TITLE", long}})
	script := "sed -i.old 's/^title = .*/title = \"One\"   # was long/' " +
		"\"$1\"; rm \"$1.old\""
	out := s.typeWith(l, []string{"import", "--keep-tags", "../rip"},
		"y\ne\ny\n", script, uncomment("genre", `"Noise"`))
	assert.Contains(t, out, tooLong)
	assert.Contains(t, l.shown(1), "\ntitle = '"+long+"'\n")
	assert.Contains(t, l.shown(1), "\nalbum = 'Demo'\n")
	text := l.read("Me/Demo/.jeeves/overrides.toml")
	assert.Contains(t, text, "title = \"One\"   # was long\n")
	assert.Contains(t, text, "genre = \"Noise\"\n")
	assert.True(t, l.exists("Me/Demo/01. One.flac"))
	l.assertSettled()

	// Then update has nothing to ask about.
	assert.Equal(t, "no changes\n", s.run(l, "update", "--yes"))
}

func TestTheEditorNeverOpensWithoutAQuestion(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), longTitle(t)
	before := snapshot(t, l.root)
	for _, option := range []string{"--yes", "--dry-run"} {
		out := s.typeWith(l, append(importAsking[:4:4], option), "y\ny\n")
		assert.Contains(t, out, tooLong)
		assert.NotContains(t, out, "[Y/n]")
		assertNothing(t, l, before)
	}

	run := func(s *server) string {
		t.Helper()
		cmd := s.command(l, importAsking...)
		cmd.Env = append(cmd.Env, "VISUAL="+l.path("../editor"))
		out, err := cmd.CombinedOutput()
		assert.Error(t, err)
		assert.Equal(t, 0, l.runs())
		assertNothing(t, l, before)
		return string(out)
	}
	out := run(s)
	assert.Contains(t, out, tooLong)
	assert.NotContains(t, out, "terminal")
	assert.Contains(t, run(newServer(t)),
		"can't ask for approval without a terminal")

	out = newServer(t).typeWith(l, append(importAsking[:4:4], "--yes"), "")
	assert.Contains(t, out, "imported ")
	assert.NotContains(t, out, "Import this?")
	l.assertSettled()
}
