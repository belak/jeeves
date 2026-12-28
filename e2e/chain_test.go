//go:build testhooks

package e2e

// A synced library as the source of another: library -> ipod -> dap.

import (
	"os"
	"testing"

	"github.com/alecthomas/assert/v2"
	"golang.org/x/sys/unix"
)

// chain has an archive, the ipod synced from it, and the dap synced from that.
func chain(t *testing.T, middle, device string) (s, dap synced) {
	t.Helper()
	src := newLibrary(t, music)
	src.addAlbum("src/X", "A", "X", 1, 2)
	src.addAlbum("src/Y", "A", "Y", 3)
	s = newSynced(t, src, middle)
	s.sync()
	dap = newSyncedAs(t, s.dst, "dap", device)
	return s, dap
}

func TestAMiddleLibraryThatIsBeingSynced(t *testing.T) {
	t.Parallel()
	s, dap := chain(t, "", "")
	dap.sync()
	lock, err := os.Open(s.dst.path(".jeeves"))
	assert.NoError(t, err)
	defer lock.Close()
	assert.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_EX))
	before := stamped(t, dap.dst.root)
	for _, command := range []string{"sync", "status"} {
		out := dap.jeeves(command)
		assert.Equal(t, 1, out.code, "%s", out.stdout)
		assert.Contains(t, out.stderr, "another run of jeeves is working on it")
	}
	assert.Equal(t, before, stamped(t, dap.dst.root))
	// Others can read it at the same time.
	assert.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_SH))
	assert.Equal(t, "no changes\n", dap.sync())
	assert.NoError(t, unix.Flock(int(lock.Fd()), unix.LOCK_UN))

	// Nor can it be synced while something is made from it.
	s.src.write("src/Y/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	s.sync()
	// A sync there would want the lock alone, and wait for it in vain.
	out := dap.run([]string{"JEEVES_RUN_AT=approved:python3 -c 'import " +
		"fcntl,os,sys; fcntl.flock(os.open(sys.argv[1], os.O_RDONLY), " +
		"fcntl.LOCK_EX|fcntl.LOCK_NB)' '" + s.dst.path(".jeeves") + "' 2>'" +
		dap.dst.path("../err") + "'; true"}, "", "sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, dap.dst.read("../err"), "BlockingIOError")
}
