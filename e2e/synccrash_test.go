//go:build testhooks

package e2e

// A sync that is killed at any point, and then run again, gives what a new
// sync would.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// killedAt runs sync --yes, killed at the nth crash point, and says whether it
// got that far.
func (s synced) killedAt(n int) bool {
	s.t.Helper()
	cmd := jeevesCommand("sync", "--yes")
	cmd.Dir = s.dst.root
	cmd.Env = append(append([]string{}, s.env...),
		fmt.Sprintf("JEEVES_CRASH_AT=%d", n))
	out := killable(cmd)
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	if ok && status.Signaled() {
		return true
	}
	assert.Equal(s.t, 0, cmd.ProcessState.ExitCode(), "%s", out)
	return false
}

// killable runs a command that can be killed, and then kills the programs
// that it started, which would otherwise go on writing for a moment.
func killable(cmd *exec.Cmd) []byte {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, _ := cmd.CombinedOutput()
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return out
}

// at is the same synced library in another folder.
func (s synced) at(t *testing.T, root string) synced {
	s.t = t
	s.src.t = t
	s.dst = library{t: t, root: root}
	shim, log := lameShim(t)
	s.env, s.encodings = append(os.Environ(),
		"PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH")), log
	return s
}

// copyTo copies the synced library with its times.
func (s synced) copyTo(t *testing.T, root string) synced {
	t.Helper()
	run(t, "cp", "-Rp", s.dst.root, root)
	return s.at(t, root)
}

// assertNew checks that the media are those of a new sync.
func (s synced) assertNew(want map[string]string) {
	s.t.Helper()
	got := s.media()
	for name, content := range want {
		assert.True(s.t, got[name] == content, "%s differs from a new sync: %v",
			name, s.files())
	}
	assert.Equal(s.t, len(want), len(got), "%v", s.files())
}

// killedEverywhere changes a synced library's two ends, and then checks that a
// sync killed at each point, and run again, gives what a new sync would.
func killedEverywhere(t *testing.T, s synced, change func()) {
	t.Helper()
	s.sync()
	s.dst.write("A/X/notes.txt", "mine")
	change()

	newer := s.at(t, filepath.Join(filepath.Dir(s.src.root), "new"))
	assert.NoError(t, os.MkdirAll(filepath.Join(newer.dst.root, ".jeeves"), 0o755))
	newer.dst.write(".jeeves/library.toml",
		s.dst.read(".jeeves/library.toml"))
	newer.dst.write("A/X/notes.txt", "mine")
	newer.sync()
	want := newer.media()

	// Several at once, until one gets to its end.
	step := stride(1)
	batch := 12 * step
	var done atomic.Bool
	for first := 1; !done.Load(); first += batch {
		assert.True(t, first < 300, "it never ends")
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			for n := first; n < first+batch; n += step {
				t.Run(fmt.Sprint(n), func(t *testing.T) {
					t.Parallel()
					one := s.copyTo(t, filepath.Join(t.TempDir(), "ipod"))
					if !one.killedAt(n) {
						done.Store(true)
						assert.True(t, n > 10, "%d crash points", n)
					} else {
						one.sync()
					}
					one.assertNew(want)
					assert.Equal(t, "no changes\n", one.sync())
				})
			}
		})
	}
}

func TestASyncThatIsKilled(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	for i, album := range []string{"X", "Y", "W", "Z", "R"} {
		src.addAlbum("src/"+album, "A", album, i+1)
	}
	src.addAlbum("src/V", "A", "V", 6, 7)
	src.write("src/V/cover.jpg", jpg(t, 50, 50, 1))
	sameTitle(src, "X", "Y")
	s := newSynced(t, src, "convert = \"mp3-v9\"\n[sync]\ncover_file = true")

	killedEverywhere(t, s, func() {
		// A swap of the same file names, a move, a removal, new tags
		// alone, a new cover, a title, and a new item.
		s.swap("X", "Y")
		s.rename("Z", "Z", "Q")
		s.remove("src/W")
		src.write("src/R/.jeeves/overrides.toml",
			"[item]\ngenre = \"Jazz\"\n")
		src.write("src/V/cover.jpg", jpg(t, 60, 60, 2))
		src.write("src/V/.jeeves/overrides.toml",
			"[file.\"1-01\"]\ntitle = \"New\"\n")
		src.addAlbum("src/N", "A", "N", 8)
	})
}

func TestASyncThatMovesAndRenamesAndIsKilled(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	src.addAlbum("src/X", "A", "X", 1, 2)
	src.addAlbum("src/Y", "A", "Y", 3)
	s := newSynced(t, src, "")

	killedEverywhere(t, s, func() {
		// Every file gets another name, and one item moves below itself.
		s.dst.edit(".jeeves/library.toml", ". {{ title }}", " {{ title }}", 1)
		s.layout(`"{{ albumartist }}", "{{ album }}", "in"`)
	})
}
