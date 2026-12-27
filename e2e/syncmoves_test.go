//go:build testhooks

package e2e

// What the sync tests of the core package leave: real audio, and the command
// line.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// four has four albums of one artist, synced.
func four(t *testing.T, extra string) synced {
	t.Helper()
	src := newLibrary(t, music)
	for i, name := range []string{"X", "Y", "Z", "W"} {
		src.addAlbum("src/"+name, "A", name, i+1)
	}
	s := newSynced(t, src, extra)
	s.sync()
	s.encoded()
	return s
}

// rename gives an album another name in the archive.
func (s synced) rename(folder, old, name string) {
	s.t.Helper()
	s.src.edit("src/"+folder+"/.jeeves/lock.toml",
		"album = \""+old+"\"", "album = \""+name+"\"", 1)
}

// mv moves an album's folder in the archive.
func (s synced) mv(from, to string) {
	s.t.Helper()
	full := s.src.path(to)
	assert.NoError(s.t, os.MkdirAll(filepath.Dir(full), 0o755))
	assert.NoError(s.t, os.Rename(s.src.path(from), full))
}

func (s synced) remove(path string) {
	s.t.Helper()
	assert.NoError(s.t, os.RemoveAll(s.src.path(path)))
}

// swap swaps the names of two albums.
func (s synced) swap(a, b string) {
	s.t.Helper()
	s.rename(a, a, "swapping")
	s.rename(b, b, a)
	s.rename(a, "swapping", b)
}

// sameTitle gives the only tracks of albums the same title, so that their
// files have the same names.
func sameTitle(src library, folders ...string) {
	for _, folder := range folders {
		src.write("src/"+folder+"/.jeeves/overrides.toml",
			"[file.\"1-01\"]\ntitle = \"Same\"\n")
	}
}

func TestMovesInTheSourceAreNotEncoded(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	before := s.media()
	for _, move := range [][2]string{
		{"src/X", "deep/er/X"}, {"src/Y", "t/Y"}, {"src/Z", "é/Z"},
	} {
		s.mv(move[0], move[1])
	}
	assert.Equal(t, "no changes\n", s.sync())
	assert.Equal(t, 0, s.encoded())
	assert.Equal(t, before, s.media())
	s.settled()

	// Nor when all of it moves.
	assert.NoError(t, os.Rename(s.src.root, s.src.root+"2"))
	s.src.root += "2"
	assert.Contains(t, s.fails(), "isn't there")
	assert.Equal(t, "no changes\n", s.sync("--from", s.src.root))
	assert.Equal(t, 0, s.encoded())
}

func TestMoreThanHalfIsOnlyRemovedWhenAsked(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.remove("src/X")
	s.remove("src/Y")
	s.remove("src/Z")
	before := s.media()
	assert.Contains(t, s.fails(), "3 of 4 items would be removed")
	assert.Equal(t, before, s.media())
	out := s.run(nil, "y\n", "sync")
	assert.Equal(t, 1, out.code, "without a terminal")
	assert.Equal(t, before, s.media())
}

// run runs a command with something set in the environment.
func (l library) run(t *testing.T, env string, args ...string) output {
	t.Helper()
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}
