//go:build testhooks

package core_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// at is the same library in another folder, with its book wherever that is.
func (s *shelf) at(t *testing.T, root string) *shelf {
	t.Helper()
	out := &shelf{t: t, root: root}
	for path := range everything(t, root) {
		if item, ok := strings.CutSuffix(path, "/"+lockName); ok {
			var err error
			out.book, err = filepath.Rel(root, item)
			assert.NoError(t, err)
		}
	}
	assert.NotZero(t, out.book, "the lockfile is gone")
	return out
}

// killedEverywhere returns copies of the library as it was at every point where
// run could be killed.
func (s *shelf) killedEverywhere(run func()) []string {
	s.t.Helper()
	// Files can be made at the same time.
	var one sync.Mutex
	var left []string
	folder := s.t.TempDir()
	core.AtEveryCrashPoint(func() {
		one.Lock()
		defer one.Unlock()
		to := filepath.Join(folder, fmt.Sprint(len(left)+1))
		clone(s.t, s.root, to)
		left = append(left, to)
	}, run)
	return left
}

// assertWhole checks that each body is in one whole note, apart from copies
// that are still being written.
func (s *shelf) assertWhole(bodies ...string) {
	s.t.Helper()
	count := map[string]int{}
	for path, content := range everything(s.t, s.root) {
		_, body, ok := strings.Cut(content, "\n\n")
		if ok && !strings.Contains(path, "/staging/") &&
			!strings.HasSuffix(path, ".toml") {
			count[body]++
		}
	}
	for _, body := range bodies {
		assert.Equal(s.t, 1, count[body], "%q", body)
	}
}

// Fixing after being killed at any point gives what one run would. Until then
// nothing else touches the book. It can't be parallel.
func TestAFixThatIsKilledIsFinishedByTheNext(t *testing.T) {
	for _, c := range fixes {
		s := newShelf(t)
		c.change(s)
		left := s.killedEverywhere(func() { assert.NoError(t, s.fix()) })
		assert.NotZero(t, left)
		interrupted := 0
		for i, root := range left {
			again := s.at(t, root)
			again.assertWhole("one", "two")
			before := everything(t, root)
			if _, err := again.plan(); err != nil {
				interrupted++
				var expected *core.InterruptedError
				assert.True(t, errors.As(err, &expected), "%v", err)
				_, err = again.removal("T1.note")
				assert.True(t, errors.As(err, &expected), "%v", err)
			}
			assert.Equal(t, before, everything(t, root))

			t.Run(fmt.Sprintf("%s/%d", c.name, i+1), func(t *testing.T) {
				t.Parallel()
				again := s.at(t, root)
				assert.NoError(t, again.fix())
				again.assertFixed(c.want)
			})
		}
		if c.name == "everything" {
			assert.NotZero(t, interrupted, "no renames were interrupted")
		}
	}
}

// Being killed again while finishing is no different.
func TestAFixThatIsKilledTwiceIsFinished(t *testing.T) {
	c := fixes[0]
	s := newShelf(t)
	for _, root := range s.killedEverywhere(func() {
		assert.NoError(t, s.fix())
	}) {
		once := s.at(t, root)
		for i, root := range once.killedEverywhere(func() {
			assert.NoError(t, once.fix())
		}) {
			t.Run(fmt.Sprintf("%s/%d", filepath.Base(once.root), i+1),
				func(t *testing.T) {
					t.Parallel()
					twice := s.at(t, root)
					twice.assertWhole("one", "two")
					assert.NoError(t, twice.fix())
					twice.assertFixed(c.want)
				})
		}
	}
}

// failingAt fails the nth flush, as on a full disk.
func failingAt(n int64) func() error {
	var count atomic.Int64
	return func() error {
		if count.Add(1) == n {
			return syscall.ENOSPC
		}
		return nil
	}
}

func TestAFlushThatFailsLosesNothing(t *testing.T) {
	c := fixes[0]
	for n := int64(1); ; n++ {
		s := newShelf(t)
		var err error
		core.WithFlush(failingAt(n), func() { err = s.fix() })
		if err == nil {
			assert.True(t, n > 1)
			break
		}
		assert.IsError(t, err, syscall.ENOSPC)
		s = s.at(t, s.root)
		s.assertWhole("one", "two")
		assert.NoError(t, s.fix(), "%d", n)
		s.assertFixed(c.want)
	}
}

func TestAReadOnlyFolderLosesNothing(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	// The folder above only stops the move, which is the last step.
	for _, folder := range []string{"in/x", "in"} {
		s := newShelf(t)
		lock(t, filepath.Join(s.root, folder), 0o555)
		assert.IsError(t, s.fix(), fs.ErrPermission)
		s.assertWhole("one", "two")
		lock(t, filepath.Join(s.root, folder), 0o755)
		assert.NoError(t, s.fix())
		s.assertFixed(fixes[0].want)
	}
}

// Removing again after being killed finishes it.
func TestARemovalThatIsKilledCanBeRepeated(t *testing.T) {
	s := settledShelf(t)
	s.override("[file.1]\ntitle = \"T1\"\n")
	left := s.killedEverywhere(func() {
		_, err := s.removal("T1.note")
		assert.NoError(t, err)
	})
	assert.NotZero(t, left)
	for _, root := range left {
		again := s.at(t, root)
		// Only the last points have nothing left to do.
		content, err := os.ReadFile(again.path(lockName))
		assert.NoError(t, err)
		if strings.Contains(string(content), "T1.note") {
			_, err := again.removal("T1.note")
			assert.NoError(t, err)
		}
		assert.NoError(t, again.fix())
		again.assertFixed(map[string]string{
			"A/X/T2.note": note("T2", "two"), "A/X/log.txt": "mine"})
	}
}

func TestARemovalThatFailsSaysWhatIsGone(t *testing.T) {
	s := settledShelf(t)
	var removed []string
	var err error
	core.WithFlush(failingAt(1), func() {
		removed, err = s.removal("T1.note")
	})
	assert.IsError(t, err, syscall.ENOSPC)
	assert.Equal(t, []string{"A/X/T1.note"}, removed)
}

// A new library has all of its library.toml, or none and can be made again.
func TestInitLeavesNoPartialLibrary(t *testing.T) {
	config := ".jeeves/library.toml"
	kinds := (*shelf)(nil).kinds()
	check := func(root string) {
		t.Helper()
		content, err := os.ReadFile(filepath.Join(root, config))
		if errors.Is(err, fs.ErrNotExist) {
			_, err = core.Init(root, "notes", kinds)
			assert.NoError(t, err)
			content, err = os.ReadFile(filepath.Join(root, config))
		}
		assert.NoError(t, err)
		assert.Equal(t, (&notes{}).DefaultConfig(), string(content))
	}

	s := &shelf{t: t, root: t.TempDir()}
	left := s.killedEverywhere(func() {
		_, err := core.Init(s.root, "notes", kinds)
		assert.NoError(t, err)
	})
	assert.NotZero(t, left)
	for _, root := range left {
		check(root)
	}
	for n := int64(1); ; n++ {
		root := t.TempDir()
		var err error
		core.WithFlush(failingAt(n), func() {
			_, err = core.Init(root, "notes", kinds)
		})
		check(root)
		if err == nil {
			assert.True(t, n > 1)
			break
		}
	}
}
