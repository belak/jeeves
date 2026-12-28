//go:build testhooks

package e2e

// Generated audio, and what the gain and conversion tests share.

import (
	"crypto/md5"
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

func imported1(number int) string {
	return fmt.Sprintf("A/Album/%02d. T%d.flac", number, number)
}

var keepImport = []string{"import", "--yes", "--keep-tags", "../rip"}

// gains are a file's ReplayGain tags.
func (l library) gains(path string) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	for _, line := range l.taglib("tags", path) {
		name, value, _ := strings.Cut(line, "=")
		if rest, ok := strings.CutPrefix(name, "REPLAYGAIN_"); ok {
			out[rest] = value
		}
	}
	return out
}

// assertGains compares the tags of files with what rsgain says about them.
func (l library) assertGains(folder string, album bool, names ...string) {
	l.t.Helper()
	args := []string{
		"custom", "--album", "--tagmode=s", "--loudness=-18", "--output",
		"--quiet", "--",
	}
	cmd := exec.Command("rsgain", append(args, names...)...)
	cmd.Dir = l.path(folder)
	out, err := cmd.Output()
	assert.NoError(l.t, err)
	rows := strings.Split(strings.TrimSpace(string(out)), "\n")[1:]
	assert.Equal(l.t, len(names)+1, len(rows), "%s", out)
	columns := func(row string) (string, string) {
		c := strings.Split(row, "\t")
		return c[2] + " dB", c[3]
	}
	for i, name := range names {
		want := map[string]string{}
		want["TRACK_GAIN"], want["TRACK_PEAK"] = columns(rows[i])
		if album {
			want["ALBUM_GAIN"], want["ALBUM_PEAK"] = columns(rows[len(names)])
		}
		assert.Equal(l.t, want, l.gains(folder+"/"+name), "%s", name)
	}
}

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

// hash is the content hash of a file without tags.
func (l library) hash(path string) string {
	l.t.Helper()
	if filepath.Ext(path) == ".mp3" {
		return fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(l.read(path))))
	}
	return "flac-md5:" + l.md5(path)
}

// raw encodes 16-bit mono samples at a rate.
func (l library) raw(path string, data []byte, rate int) {
	l.t.Helper()
	pcm := l.path(path) + ".pcm"
	assert.NoError(l.t, os.WriteFile(pcm, data, 0o644))
	run(l.t, "flac", "--silent", "--force", "--force-raw-format",
		"--sign=signed", "--endian=little", "--channels=1", "--bps=16",
		fmt.Sprintf("--sample-rate=%d", rate), "-o", l.path(path), pcm)
	assert.NoError(l.t, os.Remove(pcm))
}
