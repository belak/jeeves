//go:build testhooks

package e2e

import (
	"strconv"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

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

func TestASignalWhileTheEditorRunsIsWaitedOut(t *testing.T) {
	t.Parallel()
	for signal := range signals {
		l := settled(t)
		// Nothing says when the signal has arrived, so the editor, which
		// Jeeves started, waits a moment before it saves and exits.
		script := l.editorScript("kill -" + strconv.Itoa(int(signal)) +
			" \"$PPID\"\nsleep 0.05\n" +
			"printf '[item]\\ngenre = \"Jazz\"\\n' > \"$1\"")
		out, err := l.jeevesEnv([]string{
			"VISUAL=" + script, "TMPDIR=" + l.temporary(),
		}, "edit", "--yes", album)
		assert.NoError(t, err, "%s", out)
		assert.SliceContains(t, l.tags(first), "GENRE=Jazz")
	}
}
