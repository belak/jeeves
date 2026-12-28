//go:build testhooks

package e2e

// Generated audio, and what the gain and conversion tests share.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/audiotest"
)

type sound = audiotest.Sound

var cd = audiotest.CD

// audio writes the audio in the format that the name says, without tags.
func (l library) audio(path string, s sound, seed int) {
	l.t.Helper()
	ext := strings.ToLower(filepath.Ext(path))
	l.generate(path, fmt.Sprintf("audio %s %+v %d", ext, s, seed),
		func() string { l.encodeAudio(path, s, seed); return "" })
}

func (l library) encodeAudio(path string, s sound, seed int) {
	l.t.Helper()
	l.write(path, "")
	full := l.path(path)
	wav := full + ".source.wav"
	assert.NoError(l.t, os.WriteFile(wav, s.WAV(seed), 0o644))
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		run(l.t, "flac", "--silent", "--force", "--lax", "-0",
			"-o", full, wav)
	case ".mp3":
		args := []string{"--silent", "-V5"}
		if s.Channels == 1 {
			args = append(args, "-m", "m")
		}
		run(l.t, "lame", append(args, wav, full)...)
	default:
		assert.NoError(l.t, os.WriteFile(full, s.WAV(seed), 0o644))
	}
	assert.NoError(l.t, os.Remove(wav))
}

// named are tags that put a file in "A/Album".
func named(number int) []tag {
	return []tag{
		{"ALBUM", "Album"}, {"ALBUMARTIST", "A"},
		{"TITLE", fmt.Sprintf("T%d", number)},
		{"TRACKNUMBER", fmt.Sprint(number)},
	}
}

var keepImport = []string{"import", "--yes", "--keep-tags", "../rip"}

// counting is a PATH on which each run of the program is noted in a file.
func counting(t *testing.T, program string) (env string, runs func() []string) {
	t.Helper()
	real, err := exec.LookPath(program)
	assert.NoError(t, err)
	notes := filepath.Join(t.TempDir(), "runs")
	folder := fake(t, program,
		`echo "$*" >> `+notes+`; exec `+real+` "$@"`)
	return "PATH=" + folder + ":" + os.Getenv("PATH"), func() []string {
		out, _ := os.ReadFile(notes)
		return strings.Split(string(out), "\n")[:strings.Count(string(out), "\n")]
	}
}
