//go:build testhooks

package e2e

// Converting on import: what a kill leaves, and what it says meanwhile. The music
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

func TestEachStepIsShown(t *testing.T) {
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
	assert.Equal(t, 1, strings.Count(out, "measuring loudness of 3 files in A/Album\n"), "%q", out)
	for _, want := range []string{
		"1 of 3 files will be recompressed:\n  01. T1.flac\n",
		"1 of 3 files will be converted to FLAC:\n  02. T2.flac\n",
		"copying 1.flac\n", "copying 2.wav\n", "copying 3.mp3\n",
		"compressing 01. T1.flac\n", "converting 02. T2.flac\n",
		"tagging 03. T3.mp3\n",
	} {
		assert.Contains(t, out, want)
	}
	assert.Equal(t, 1, len(runs()), "audio isn't measured again")

	// Results stay apart from it.
	l = mixed3(t)
	got := l.jeeves(keepImport...)
	assert.Contains(t, got.stderr, "compressing 01. T1.flac\n")
	assert.NotContains(t, got.stdout, "compressing")

	path := "A/Album/.jeeves/overrides.toml"
	l.write(path, strings.Replace(l.read(path), "'T3'", "'New'", 1))
	got = l.jeeves("fix", "--yes")
	assert.Contains(t, got.stderr, "tagging A/Album/03. T3.mp3\n"+
		"renaming A/Album/03. T3.mp3 to 03. New.mp3\n")
	assert.Equal(t, 1, strings.Count(got.stderr, "tagging"), "%q", got.stderr)
}
