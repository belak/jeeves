//go:build testhooks

package e2e

// Synced libraries on SD cards and such, whose filesystems know less, and
// which can be full or unplugged.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

// onCard pretends that the synced library is on FAT.
func (s synced) onCard() []string { return []string{"JEEVES_FAT=" + s.dst.root} }

// shift changes the time of every file of the synced library.
func (s synced) shift(by func(time.Time) time.Time) {
	s.t.Helper()
	for _, name := range s.files() {
		info, err := os.Stat(s.dst.path(name))
		assert.NoError(s.t, err)
		at := by(info.ModTime())
		assert.NoError(s.t, os.Chtimes(s.dst.path(name), at, at))
	}
}

func (s synced) manifests() map[string]string {
	s.t.Helper()
	return snapshot(s.t, s.dst.path(".jeeves/manifest"))
}

func TestRoundedTimesArentEdits(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	before := s.manifests()
	// As exFAT and FAT keep them, and as much later as still counts.
	for _, change := range []func(time.Time) time.Time{
		func(at time.Time) time.Time { return at.Truncate(10 * time.Millisecond) },
		func(at time.Time) time.Time { return at.Truncate(2 * time.Second) },
		func(at time.Time) time.Time { return at.Add(1900 * time.Millisecond) },
	} {
		s.shift(change)
		out := s.run(s.onCard(), "", "sync", "--yes")
		assert.Equal(t, "no changes\n", out.stdout, "%s", out.stderr)
		assert.Equal(t, before, s.manifests())
	}
	// Nothing else rounds them.
	s.shift(func(at time.Time) time.Time { return at.Add(time.Second) })
	s.sync()
	assert.NotEqual(t, before, s.manifests())
}

func TestShiftedTimesAreReadOnce(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	before := s.manifests()
	s.shift(func(at time.Time) time.Time { return at.Add(time.Hour) })
	out := s.run(s.onCard(), "", "sync", "--yes")
	assert.Equal(t, "no changes\n", out.stdout, "%s", out.stderr)
	assert.Equal(t, 0, s.encoded())
	assert.NotEqual(t, before, s.manifests())
}

// Without inodes, change times, exact times, locks, a way to flush, or a
// rename that refuses to replace, everything still works.
func TestFATCanDoItAll(t *testing.T) {
	t.Parallel()
	s := four(t, "convert = \"mp3-v9\"")
	sameTitle(s.src, "X", "Y")
	s.sync()
	s.swap("X", "Y")
	s.rename("Z", "Z", "Q")
	s.remove("src/W")
	s.src.addAlbum("src/V", "A", "V", 7)
	out := s.run(s.onCard(), "", "sync", "--yes")
	assert.Equal(t, 0, out.code, "%s%s", out.stdout, out.stderr)
	assert.Equal(t, "", out.stderr)
	out = s.run(s.onCard(), "", "sync", "--yes")
	assert.Equal(t, "no changes\n", out.stdout, "%s", out.stderr)
	s.sameAsNew()

	// The letter case of the folder that was there can stay.
	s.rename("Z", "Q", "q")
	out = s.run(s.onCard(), "", "sync", "--yes")
	assert.Equal(t, 0, out.code, "%s%s", out.stdout, out.stderr)
	assert.Equal(t, 4, len(s.files()))
}

func (s synced) junk(folders ...string) {
	s.t.Helper()
	for _, folder := range folders {
		for _, name := range []string{
			".DS_Store", "._01. T1.flac", "Thumbs.db", "desktop.ini",
		} {
			s.dst.write(folder+"/"+name, "junk")
		}
	}
}

func (s synced) names(folder string) []string {
	s.t.Helper()
	entries, err := os.ReadDir(s.dst.path(folder))
	assert.NoError(s.t, err)
	var out []string
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out
}

func TestJunkIsNotTheUsers(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	// In the folder of an item that is removed, one that moves, and one that
	// stays, and in place of a new one. macOS also puts it beside manifests.
	s.junk("A/X", "A/Y", "A/Z", "A/V")
	s.dst.write(".jeeves/manifest/._1.toml", "junk")
	s.remove("src/X")
	s.rename("Y", "Y", "Q")
	s.src.addAlbum("src/V", "A", "V", 7)
	out := s.sync()
	assert.Contains(t, out, "removed 1 item\n")
	assert.Equal(t, []string{"Q", "V", "W", "Z"}, s.names("A"))
	assert.Equal(t, []string{"01. T7.flac"}, sansJunk(s.names("A/V")))
	s.settled()

	// With a file of the user, all of it stays.
	s.dst.write("A/Z/notes.txt", "mine")
	s.remove("src/Z")
	s.sync()
	assert.Equal(t, 5, len(s.names("A/Z")), "%v", s.names("A/Z"))
}

func sansJunk(names []string) []string {
	var out []string
	for _, name := range names {
		if !strings.HasPrefix(name, ".") && name != "Thumbs.db" &&
			name != "desktop.ini" {
			out = append(out, name)
		}
	}
	return out
}

func TestAFullOrMissingDiskStopsEverything(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	sameTitle(s.src, "X", "Y")
	s.sync()
	s.swap("X", "Y")
	s.rename("Z", "Z", "Q")
	s.remove("src/W")
	s.src.addAlbum("src/N", "A", "N", 8)

	newer := s.at(t, filepath.Join(filepath.Dir(s.src.root), "new"))
	assert.NoError(t, os.MkdirAll(newer.dst.path(".jeeves"), 0o755))
	newer.dst.write(".jeeves/library.toml", s.dst.read(".jeeves/library.toml"))
	newer.sync()
	want := newer.media()

	for _, c := range []struct {
		code syscall.Errno
		want string
		step int
	}{
		{syscall.ENOSPC, "the disk is full, so `sync` stopped", 3},
		{syscall.EIO, "can't be written to any more", 7},
	} {
		stopped := 0
		for at := 1; ; at += stride(c.step) {
			one := s.copyTo(t, filepath.Join(t.TempDir(), "ipod"))
			out := one.run([]string{"JEEVES_FAIL_AT=" + strconv.Itoa(at) + ":" +
				strconv.Itoa(int(c.code))}, "", "sync", "--yes")
			if out.code == 0 {
				break
			}
			stopped++
			assert.Equal(t, 1, strings.Count(out.stderr, "\n"), "%d: %s", at,
				out.stderr)
			assert.Contains(t, out.stderr, c.want, "%d", at)
			one.sync()
			one.assertNew(want)
			assert.False(t, one.dst.exists(".jeeves/syncing"))
			if t.Failed() {
				t.FailNow()
			}
		}
		assert.True(t, stopped > 2, "%d", stopped)
	}
}

// Either library can be unplugged while a run writes.
func TestAnUnpluggedDiskIsOneError(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"ipod", "library"} {
		src := newLibrary(t, music)
		for i := range 6 {
			name := "N" + strconv.Itoa(i)
			src.addAlbum("src/"+name, "A", name, i+1)
		}
		s := newSynced(t, src, "convert = \"mp3-v9\"")
		dir := s.dst.root
		if which == "library" {
			dir = src.root
		}
		// The folder that it was mounted at stays.
		env := s.broken("lame", `case "$*" in *--decode*) ;; *)
if mkdir '`+dir+`.swap' 2>/dev/null; then
mv '`+dir+`' '`+dir+`.gone' && mkdir '`+dir+`' && mkdir '`+dir+`.swapped'
fi
while [ ! -d '`+dir+`.swapped' ]; do sleep 0.05; done
exit 1;; esac
exec $(which -a lame | sed -n 2p) "$@"`)
		out := s.dst.run(t, env[0], "sync", "--yes")
		assert.Equal(t, 1, out.code, "%s", out.stdout)
		assert.Equal(t, 1, strings.Count(out.stderr, "\n"), "%s", out.stderr)
		assert.Contains(t, out.stderr, "isn't there any more", which)
		// Nothing is written to that folder.
		entries, err := os.ReadDir(dir)
		assert.NoError(t, err)
		assert.Equal(t, 0, len(entries), "%v", entries)
		assert.NoError(t, os.Remove(dir))
		assert.NoError(t, os.Rename(dir+".gone", dir))
		s.sync()
		assert.Equal(t, 6, len(s.files()))
	}
}

func TestASourceThatGoesAwayDuringTheReview(t *testing.T) {
	t.Parallel()
	s := four(t, "")
	s.remove("src/W")
	s.remove("src/Z")
	settings := s.src.path(".jeeves/library.toml")
	t.Cleanup(func() { _ = os.Chmod(settings, 0o644) })
	before := s.media()
	out := s.dst.run(t, "JEEVES_RUN_AT=approved:chmod 0 '"+settings+"'",
		"sync", "--yes")
	assert.NoError(t, os.Chmod(settings, 0o644))
	assert.Equal(t, 1, out.code, "%s", out.stdout)
	assert.Equal(t, 1, strings.Count(out.stderr, "\n"), "%s", out.stderr)
	assert.Contains(t, out.stderr, "isn't there any more, or can't be read")
	assert.Equal(t, before, s.media())
	s.sync()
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
