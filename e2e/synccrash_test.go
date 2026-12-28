//go:build testhooks

package e2e

// A sync that is really killed, and then run again, gives what a new sync
// would.

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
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

// The core tests try every point. This kills a real process early and late.
func TestASyncThatIsKilled(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, music)
	for i, album := range []string{"X", "Y", "Z"} {
		src.addAlbum("src/"+album, "A", album, i+1)
	}
	sameTitle(src, "X", "Y")
	s := newSynced(t, src, "convert = \"mp3-v9\"")
	s.sync()
	// A swap of the same file names, a move, and a new item.
	s.swap("X", "Y")
	s.rename("Z", "Z", "Q")
	src.addAlbum("src/N", "A", "N", 8)

	newer := s.at(t, filepath.Join(filepath.Dir(src.root), "new"))
	newer.dst.write(".jeeves/library.toml",
		s.dst.read(".jeeves/library.toml"))
	newer.sync()
	want := newer.media()

	for _, at := range []int{4, 12} {
		one := s.copyTo(t, filepath.Join(t.TempDir(), "ipod"))
		assert.True(t, one.killedAt(at), "%d", at)
		one.sync()
		one.assertNew(want)
		assert.Equal(t, "no changes\n", one.sync())
	}
}
