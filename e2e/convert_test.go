//go:build testhooks

package e2e

// Converting on import: what a kill leaves, and what a terminal shows. The music
// package tests the rest.

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// assertHolds checks that a FLAC holds exactly this audio.
func (l library) assertHolds(path string, s sound, seed int) {
	l.t.Helper()
	got := run(l.t, "metaflac", "--show-sample-rate", "--show-bps",
		"--show-channels", "--show-total-samples", "--show-md5sum",
		l.path(path))
	want := fmt.Sprintf("%d\n%d\n%d\n%d\n%s\n", s.Rate, s.Bits, s.Channels,
		int(float64(s.Rate)*s.Seconds), s.MD5(seed))
	assert.Equal(l.t, want, got, "%s", path)
	run(l.t, "flac", "--test", "--silent", l.path(path))
}

// mixed3 is a rip with a FLAC, a WAV, and an MP3.
func mixed3(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	for i, ext := range []string{"flac", "wav", "mp3"} {
		path := fmt.Sprintf("../rip/%d.%s", i+1, ext)
		l.audio(path, cd, i)
		l.setTags(path, named(i+1))
	}
	return l
}

func TestAKillWhileConverting(t *testing.T) {
	t.Parallel()
	l := mixed3(t)
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	// Jeeves dies with a half-written result.
	path := script(t, `case " $* " in *" -8 "*) `+
		`for a; do if [ "$p" = -o ]; then echo half > "$a"; fi; p=$a; done; `+
		`kill -9 $PPID; exit 1;; esac; exec `+real+` "$@"`)
	_, err = l.jeevesEnv(
		[]string{"PATH=" + path + ":" + os.Getenv("PATH")}, keepImport...)
	assert.Error(t, err)
	assert.False(t, l.exists("A"))

	pristine := mixed3(t)
	for at := 1; ; at += stride(1) {
		l := pristine.copy(t)
		input := l.input()
		cmd := l.env("JEEVES_CRASH_AT="+strconv.Itoa(at), keepImport...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			assert.True(t, at > 10, "only %d crash points", at)
			break
		}
		status := cmd.ProcessState.Sys().(syscall.WaitStatus)
		assert.Equal(t, syscall.SIGKILL, status.Signal(), "%d: %s", at, out)
		assert.Equal(t, input, l.input(), "%d", at)
		if !l.exists("A") {
			assert.Equal(t, "0 items\n", l.jeeves("status").stdout, "%d", at)
			again := l.jeeves(keepImport...)
			assert.Equal(t, 0, again.code, "%d: %s", at, again.stderr)
			assert.False(t, l.exists(".jeeves/import"), "%d", at)
		}
		l.assertHolds(imported1(1), cd, 0)
		l.assertHolds(imported1(2), cd, 1)
		l.assertSettled()
	}
}

func TestProgressIsShownInATerminal(t *testing.T) {
	t.Parallel()
	l, s := mixed3(t), newServer(t)
	genre := uncomment("genre", `"Jazz"`)
	env, runs := counting(t, "rsgain")
	// Nothing can be cached here, so measuring again would show.
	l.write("../nocache", "")
	environment := []string{
		env, "XDG_CACHE_HOME=" + l.path("../nocache"),
		"VISUAL=" + l.editorScript(genre), "TMPDIR=" + l.temporary(),
	}
	out := s.typedEnv(l, environment, "e\ny\n", "import", "--keep-tags", "../rip")
	assert.Contains(t, out, "imported A/Album\n")
	assert.Equal(t, 1, strings.Count(out, "measuring A/Album"), "%q", out)
	for _, want := range []string{"1 of 2: ", "2 of 2: ", "converting A/Album",
		"compressing A/Album"} {
		assert.Contains(t, out, want)
	}
	assert.Equal(t, 1, len(runs()), "audio isn't measured again")

	// Not without a terminal.
	l = mixed3(t)
	got := l.jeeves(keepImport...)
	assert.Equal(t, "", got.stderr)
	assert.NotContains(t, got.stdout, "measuring")
}
