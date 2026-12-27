//go:build testhooks

package e2e

// What the disk tests of the core package leave: real programs, and the command
// line.

import (
	"os"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// onCard pretends that the synced library is on FAT.
func (s synced) onCard() []string { return []string{"JEEVES_FAT=" + s.dst.root} }

func (s synced) manifests() map[string]string {
	s.t.Helper()
	return snapshot(s.t, s.dst.path(".jeeves/manifest"))
}

func TestSpaceIsShown(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "")
	free := func(n string) []string { return []string{"JEEVES_FREE=" + n} }
	out := s.run(free("5000000000"), "", "sync", "--dry-run")
	assert.Contains(t, out.stdout, "needs about ")
	assert.Contains(t, out.stdout, "5.0 GB free")
	assert.Equal(t, "", out.stderr)
	out = s.run(free("100"), "", "sync", "--dry-run")
	assert.Equal(t, 0, out.code)
	assert.Contains(t, out.stderr, "warning: the disk may not have room")
	out = s.run(free("unknown"), "", "sync", "--dry-run")
	assert.NotContains(t, out.stdout+out.stderr, "free")

	// The size of MP3s is estimated.
	s.dst.edit(".jeeves/library.toml", "[names]", "convert = \"mp3-v0\"\n[names]", 1)
	out = s.run(free("100"), "", "sync", "--dry-run")
	assert.Contains(t, out.stderr, "warning: the disk may not have room")

	// What is removed or replaced makes room, and nothing says so when
	// nothing is written.
	s.dst.edit(".jeeves/library.toml", "convert = \"mp3-v0\"\n", "", 1)
	s.sync()
	out = s.run(free("100"), "", "sync", "--dry-run")
	assert.Equal(t, "no changes\n", out.stdout)
	assert.Equal(t, "", out.stderr)
	s.remove("B/Y")
	out = s.run(free("100"), "", "sync", "--dry-run")
	assert.NotContains(t, out.stdout+out.stderr, "free")
}

// A link that someone put where the disk is tried, before or during a run.
func TestTryingTheDiskFollowsNoLink(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{"probe": false, "staging/probe": true} {
		s := four(t, "convert = \"mp3-v9\"")
		s.src.addAlbum("src/N", "A", "N", 8)
		mine := s.dst.path("../mine")
		assert.NoError(t, os.WriteFile(mine, []byte("precious"), 0o644))
		at := s.dst.path(".jeeves/" + name)
		script := "exit 1"
		if during {
			script = "ln -s '" + mine + "' '" + at + "'; exit 1"
		} else {
			assert.NoError(t, os.Symlink(mine, at))
		}
		out := s.run(s.broken("lame", script), "", "sync", "--yes")
		assert.Equal(t, 1, out.code, "%s", out.stdout)
		assert.NotContains(t, out.stderr, "stopped", name)
		content, err := os.ReadFile(mine)
		assert.NoError(t, err)
		assert.Equal(t, "precious", string(content), name)
		if !during {
			_, err := os.Lstat(at)
			assert.NoError(t, err, "the link went")
		}
	}
}

// What can't be read isn't one error for each item.
func TestASourceThatGoesAwayWhileItIsRead(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	settings := s.src.path(".jeeves/library.toml")
	t.Cleanup(func() { _ = os.Chmod(settings, 0o644) })
	s.src.write("src/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	// Items are measured again, without what was kept.
	env := append(s.broken("rsgain", "chmod 0 '"+settings+"'\n"+
		"exec $(which -a rsgain | sed -n 2p) \"$@\""),
		"XDG_CACHE_HOME="+t.TempDir())
	cmd := jeevesCommand("status")
	cmd.Dir, cmd.Env = s.dst.root, append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	assert.Error(t, err, "%s", out)
	assert.Contains(t, string(out), "isn't there any more, or can't be read")
	assert.NotContains(t, string(out), "stopped")
	assert.Equal(t, 1, strings.Count(string(out), "\n"), "%s", out)
}

func TestSpaceCountsPictures(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	src.addAlbum("src/X", "A", "X", 1)
	src.write("../p.jpg", jpg(t, 30, 30, 1)+strings.Repeat("\x00", 200_000))
	run(t, "metaflac", "--import-picture-from="+src.path("../p.jpg"),
		src.path("src/X/t1.flac"))
	s := newSynced(t, src, "convert = \"mp3-v0\"")
	out := s.run([]string{"JEEVES_FREE=5000000000"}, "", "sync", "--dry-run")
	assert.Contains(t, out.stdout, "needs about 2", "%s", out.stderr)
}
