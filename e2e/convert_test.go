//go:build testhooks

package e2e

// Converting on import: what a kill leaves, and what a terminal shows. The music
// package tests the rest.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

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
