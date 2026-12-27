//go:build testhooks

package e2e

// Covers, encoders that don't work, and audio that an MP3 can't hold.

import (
	"bytes"
	"image"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"go.senan.xyz/taglib"
)

func TestSyncedCovers(t *testing.T) {
	t.Parallel()
	for _, convert := range []string{"", "convert = \"mp3-v9\"\n"} {
		src := archive(t)
		src.write("A/X/cover.jpg", jpg(t, 800, 800, 1))
		s := newSynced(t, src,
			convert+"[sync]\ncover_size = 300\ncover_file = true")
		s.sync()
		name := "A/X/01. T1.flac"
		if convert != "" {
			name = "A/X/01. T1.mp3"
		}
		config, _, err := image.DecodeConfig(
			strings.NewReader(s.dst.read("A/X/cover.jpg")))
		assert.NoError(t, err)
		assert.Equal(t, 300, config.Width)
		assert.Equal(t, 300, embeddedSide(t, s, name))
		s.settled()

		// Without cover_file, the cover.jpg goes.
		s.dst.edit(".jeeves/library.toml", "\ncover_file = true", "", 1)
		assert.Contains(t, s.sync(), "A/X: remove 1 file")
		assert.False(t, s.dst.exists("A/X/cover.jpg"))

		// A new cover is new tags.
		s.encoded()
		src.write("A/X/cover.jpg", jpg(t, 200, 200, 2))
		assert.Contains(t, s.sync(), "change tags of 2 files")
		assert.Equal(t, 0, s.encoded())
		assert.Equal(t, 200, embeddedSide(t, s, name))
		s.settled()
	}
}

func embeddedSide(t *testing.T, s synced, path string) int {
	t.Helper()
	if strings.HasSuffix(path, ".mp3") {
		return mp3Cover(t, s.dst.path(path)).Width
	}
	_, config := s.dst.image(path)
	return config.Width
}

func TestPicturesThatFixKeepsAreConverted(t *testing.T) {
	t.Parallel()
	src := archive(t)
	src.write(".jeeves/library.toml",
		music+"\n[normalize]\nart = \"track\"\n")
	src.embed("A/X/t1.flac", front(jpg(t, 100, 100, 1)))
	s := newSynced(t, src, "convert = \"mp3-v9\"")
	s.sync()
	assert.Equal(t, 100, embeddedSide(t, s, "A/X/01. T1.mp3"))
	s.settled()
}

// broken is a lame that does something else.
func (s synced) broken(name, script string) []string {
	s.t.Helper()
	dir := s.t.TempDir()
	assert.NoError(s.t, os.WriteFile(
		filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755))
	return []string{"PATH=" + dir + string(os.PathListSeparator) +
		os.Getenv("PATH")}
}

func TestEncodersThatFail(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ program, script, want string }{
		"lame fails":   {"lame", "echo boom >&2; exit 1", "boom"},
		"flac fails":   {"flac", "echo boom >&2; exit 1", "boom"},
		"wrong length": {"flac", `exec $(which -a flac | sed -n 2p) "$@" | head -c 9000`, "samples instead of"},
		"lame cut short": {"lame", `real=$(which -a lame | sed -n 2p)
for last; do :; done
"$real" "$@" || exit
case "$*" in *--decode*) ;; *) head -c 2000 "$last" > "$last.cut"; mv "$last.cut" "$last" ;; esac`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newSynced(t, archive(t), "convert = \"mp3-v9\"")
			out := s.run(s.broken(c.program, c.script), "", "sync", "--yes")
			assert.Equal(t, 1, out.code, "%s%s", out.stdout, out.stderr)
			assert.Contains(t, out.stderr, c.want)
			assert.Equal(t, []string(nil), s.files())
			s.sync()
			s.settled()
		})
	}
}

func TestAMissingEncoderIsOneError(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "convert = \"mp3-v9\"")
	out := s.run(withoutLame(t), "", "sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "converting needs lame")
	assert.Equal(t, "", out.stdout)
}

func TestWhatAnMP3CannotHold(t *testing.T) {
	t.Parallel()
	for name, s := range map[string]sound{
		"surround": cd.with(func(s *sound) { s.channels = 6 }),
		"too fast": cd.with(func(s *sound) { s.rate = 384_000; s.seconds = 0.1 }),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := archive(t)
			src.audio("A/X/t1.flac", s, 1)
			lock := src.read("A/X/.jeeves/lock.toml")
			before, rest, _ := strings.Cut(lock, "hash = \"")
			_, after, _ := strings.Cut(rest, "\"")
			src.write("A/X/.jeeves/lock.toml", before+"hash = \"flac-md5:"+
				s.md5(1)+"\""+after)
			synced := newSynced(t, src, "convert = \"mp3-v9\"")
			out := synced.jeeves("sync", "--yes")
			assert.Equal(t, 1, out.code)
			assert.Contains(t, out.stderr, "MP3")
			assert.Equal(t, []string{"B/Y/01. T3.mp3"}, synced.files())
		})
	}
}

func mp3Cover(t *testing.T, path string) image.Config {
	t.Helper()
	data, err := taglib.ReadImage(path)
	assert.NoError(t, err)
	config, _, err := image.DecodeConfig(bytes.NewReader(data))
	assert.NoError(t, err)
	return config
}

// withoutLame has the other programs that reading audio takes.
func withoutLame(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"flac", "metaflac", "rsgain"} {
		path, err := exec.LookPath(name)
		assert.NoError(t, err)
		assert.NoError(t, os.Symlink(path, filepath.Join(dir, name)))
	}
	return []string{"PATH=" + dir}
}
