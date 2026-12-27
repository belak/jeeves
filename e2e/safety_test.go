//go:build testhooks

package e2e

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

// A name can be another track's once interrupted renames are finished.
func TestRmAfterInterruptedRenamesRemovesNothing(t *testing.T) {
	t.Parallel()
	swapped := 0
	for at := 1; ; at += stride(1) {
		l := settled(t)
		l.write(overridesPath,
			"[file.\"1-01\"]\nnumber = 2\ntitle = \"Blue in Green\"\n"+
				"[file.\"1-02\"]\nnumber = 1\ntitle = \"So What\"\n")
		if !l.crash(at, nil, "fix", "--yes") {
			break
		}
		if !l.exists(album + "/.jeeves/pending.toml") {
			continue
		}
		swapped++
		out := l.jeeves("rm", "--yes", first)
		assert.Equal(t, 1, out.code, "%d: %s", at, out.stdout)
		assert.Contains(t, out.stderr, "names may have changed", "%d", at)
		assert.Contains(t, out.stderr, "run `jeeves rm` again", "%d", at)
		wholeAudio(t, l, strconv.Itoa(at))
		lock := l.read(album + "/.jeeves/lock.toml")
		assert.Contains(t, lock, "1-01")
		assert.Contains(t, lock, "1-02")
		l.assertSettled()
	}
	assert.True(t, swapped > 3 || testing.Short() && swapped > 0,
		"only %d interrupted points", swapped)
}

func TestALinkedLockfileOrOverridesIsRefused(t *testing.T) {
	t.Parallel()
	s := newServer(t)
	for _, name := range []string{"lock.toml", "overrides.toml"} {
		l := imported(t, s)
		path := target + "/.jeeves/" + name
		if name == "overrides.toml" {
			l.write(path, "[file.\"1-01\"]\ncomposer = \"A\"\n")
			l.fix(".")
		}
		assert.NoError(t, os.Rename(l.path(path), l.path("../linked")))
		assert.NoError(t, os.Symlink(l.path("../linked"), l.path(path)))
		s.set(releaseID, strings.ReplaceAll(release, `"First"`, `"First!"`))
		before := snapshot(t, l.root)
		linked := l.read("../linked")
		for _, args := range [][]string{
			{"rm", "--yes", target + "/1.01. First.flac"},
			{"update", "--yes"},
			{"edit", "--yes", target},
		} {
			cmd := s.command(l, args...)
			cmd.Env = append(cmd.Env, "VISUAL=false")
			out, err := cmd.CombinedOutput()
			assert.Error(t, err, "%s %q: %s", name, args, out)
			assert.Contains(t, string(out), "not a regular file",
				"%s %q", name, args)
		}
		assert.Equal(t, before, snapshot(t, l.root), "%s", name)
		assert.Equal(t, linked, l.read("../linked"), "%s", name)
		s.set(releaseID, release)
	}
}

// Where the filesystem ignores letter case, another spelling isn't gone.
func TestRmOfAFileWithAnotherLetterCase(t *testing.T) {
	t.Parallel()
	l := settled(t)
	lower := album + "/01. so what.flac"
	assert.NoError(t, os.Rename(l.path(first), l.path(lower)))
	if !l.exists(first) {
		t.Skip("the filesystem tells letter cases apart")
	}
	before := snapshot(t, l.root)
	out := l.jeeves("rm", "--yes", first)
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	assert.Contains(t, out.stderr, "spelled another way")
	assert.Equal(t, before, snapshot(t, l.root))
}

func TestRmThatFailsPartwaySaysWhatWasRemoved(t *testing.T) {
	t.Parallel()
	// The files are gone when saving fails.
	l := settled(t)
	cmd := l.env("JEEVES_FAIL_AT=1:"+strconv.Itoa(int(syscall.ENOSPC)),
		"rm", "--yes", first)
	out, err := cmd.CombinedOutput()
	assert.Error(t, err)
	assert.Contains(t, string(out), "removed "+first+"\n")

	// The second item fails after the first is done.
	skipRoot(t)
	s := newServer(t)
	l = imported(t, s)
	other := "Miles Davis/Kind of Blue (1959)"
	assert.NoError(t, os.MkdirAll(l.path("Miles Davis"), 0o755))
	assert.NoError(t, os.Rename(settled(t).path(other), l.path(other)))
	chmod(t, l.path(target), 0o555)
	t.Cleanup(func() { chmod(t, l.path(target), 0o755) })
	got := l.jeeves("rm", "--yes", first, target+"/1.01. First.flac")
	assert.Equal(t, 1, got.code)
	assert.Contains(t, got.stdout, "removed "+first+"\n")
	assert.NotContains(t, got.stdout, "removed "+target)
}

func TestAnEditThatFailsAfterSavingSaysSo(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	l := settled(t)
	chmod(t, l.path(album), 0o555)
	t.Cleanup(func() { chmod(t, l.path(album), 0o755) })
	out := l.refusesEdit(uncomment("genre", `"Jazz"`), "--yes", album)
	assert.Contains(t, out, "the overrides are saved, and `jeeves fix`")
	assert.NotContains(t, out, "not saved")
	assert.Contains(t, l.read(overridesPath), `genre = "Jazz"`)
	chmod(t, l.path(album), 0o755)
	l.yes()
	assert.SliceContains(t, l.tags(first), "GENRE=Jazz")
}

var signals = map[syscall.Signal]int{syscall.SIGINT: 130, syscall.SIGTERM: 143}

// at is a shell command that sends the signal to the command being typed at.
func at(signal syscall.Signal) string {
	return "kill -" + strconv.Itoa(int(signal)) + " \"$JEEVES_PID\""
}

func TestASignalAtAQuestionKeepsTheEdit(t *testing.T) {
	t.Parallel()
	for signal, code := range signals {
		// edit
		l, s := settled(t), newServer(t)
		before := snapshot(t, l.root)
		env := []string{
			"VISUAL=" + l.editorScript(uncomment("genre", `"Jazz"`)),
			"TMPDIR=" + l.temporary(), "MEANWHILE=" + at(signal),
		}
		out, got := s.typedCode(l, env, "", "edit", album)
		assert.Equal(t, code, got, "%s", out)
		assert.Contains(t, keptText(t, out), `genre = "Jazz"`)
		assert.Equal(t, before, snapshot(t, l.root))

		// "Edit it again?"
		env[0] = "VISUAL=" + l.editorScript(`echo 'gerne = 1' > "$1"`)
		out, got = s.typedCode(l, env, "", "edit", album)
		assert.Equal(t, code, got, "%s", out)
		assert.Equal(t, "gerne = 1\n", keptText(t, out))

		// import, at the question after an edit
		l = plainRip(t)
		before = snapshot(t, l.root)
		env = []string{
			"VISUAL=" + l.editorScript(uncomment("genre", `"Jazz"`)),
			"TMPDIR=" + l.temporary(),
		}
		// A terminal only sends SIGINT, and the other needs the ID.
		answers := "e\n\x1c\x03"
		if signal == syscall.SIGTERM {
			env = append(env, "SIGNAL_AT=2", "SIGNAL="+at(signal))
			answers = "e\n\x1c"
		}
		out, got = s.typedCode(l, env, answers, importAsking...)
		assert.Equal(t, code, got, "%s", out)
		assert.Equal(t, jazz, keptText(t, out))
		assert.Equal(t, before, snapshot(t, l.root))
	}
}

// Without an edit, a signal stops it as ever.
func TestASignalWithoutAnEdit(t *testing.T) {
	t.Parallel()
	l, s := plainRip(t), newServer(t)
	for _, c := range []struct {
		editor, answers, meanwhile string
	}{
		// Typed once the question is there.
		{"", "\x03", ":"},
		// An edit that changed nothing.
		{`true`, "e\n\x1c\x03", ""},
	} {
		env := []string{
			"VISUAL=" + l.editorScript(c.editor), "TMPDIR=" + l.temporary(),
			"MEANWHILE=" + c.meanwhile,
		}
		out, got := s.typedCode(l, env, c.answers, importAsking...)
		assert.Equal(t, 200+int(syscall.SIGINT), got, "%s", out)
		assert.NotContains(t, out, "kept in")
		assert.Equal(t, 0, len(l.left()))
	}
}

func TestASignalWhileTheEditorRunsIsWaitedOut(t *testing.T) {
	t.Parallel()
	for signal := range signals {
		l := settled(t)
		// It says that it runs, and waits to be let go.
		script := l.editorScript("touch \"$0.running\"\n" +
			"while [ ! -e \"$0.go\" ]; do sleep 0.02; done\n" +
			"printf '[item]\\ngenre = \"Jazz\"\\n' > \"$1\"")
		cmd := jeevesCommand("edit", "--yes", album)
		cmd.Dir = l.root
		cmd.Env = append(os.Environ(),
			"VISUAL="+script, "TMPDIR="+l.temporary())
		var out strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &out
		assert.NoError(t, cmd.Start())
		for start := time.Now(); !l.exists("../editor.running"); {
			assert.True(t, time.Since(start) < 10*time.Second)
			time.Sleep(10 * time.Millisecond)
		}
		assert.NoError(t, cmd.Process.Signal(signal))
		time.Sleep(200 * time.Millisecond)
		l.write("../editor.go", "")
		assert.NoError(t, cmd.Wait(), "%s", out.String())
		assert.SliceContains(t, l.tags(first), "GENRE=Jazz")
	}
}
