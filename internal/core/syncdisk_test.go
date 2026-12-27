//go:build testhooks

package core_test

import (
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// onFAT pretends that the synced library is on a filesystem without inodes,
// change times, exact times, locks, or a rename that never replaces. Tests
// that use it can't be parallel.
func (s *shelves) onFAT() { s.t.Setenv("JEEVES_FAT", s.dst) }

func TestSyncWorksOnFAT(t *testing.T) {
	s := newShelves(t, formats["converting"])
	s.put("A/X/mine.txt", "mine")
	s.everythingAtOnce()
	want := s.want()
	s.onFAT()
	s.sync()
	s.assertSynced(want)
}

// Cards round times, and shift them when the clock changes.
func TestTimesOnFATAreNoChanges(t *testing.T) {
	s := newShelves(t, formats["converting"])
	want := tree(t, s.dst)
	s.onFAT()
	for _, change := range []func(time.Time) time.Time{
		func(at time.Time) time.Time { return at.Truncate(10 * time.Millisecond) },
		func(at time.Time) time.Time { return at.Truncate(2 * time.Second) },
		func(at time.Time) time.Time { return at.Add(time.Hour) },
	} {
		for path := range want {
			full := filepath.Join(s.dst, path)
			info, err := os.Stat(full)
			assert.NoError(t, err)
			at := change(info.ModTime())
			assert.NoError(t, os.Chtimes(full, at, at))
		}
		s.assertSynced(want)
	}
}

// What systems leave in folders goes with them, unless the user has something
// there too.
func TestJunkIsNotTheUsers(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	junk := func(folder string) {
		for _, name := range []string{".DS_Store", "Thumbs.db", "desktop.ini"} {
			write(t, filepath.Join(s.dst, folder, name), "junk")
		}
	}
	for _, folder := range []string{"A/X", "A/Y", "A/Z"} {
		junk(folder)
	}
	s.put("A/Z/mine.txt", "mine")
	s.remove("X")
	s.rename("Y", "Y", "Q")
	s.remove("Z")
	s.sync()

	got := tree(t, s.dst)
	for _, name := range []string{".DS_Store", "Thumbs.db", "desktop.ini"} {
		assert.Zero(t, got["A/X/"+name])
		assert.Zero(t, got["A/Y/"+name])
	}
	assert.Equal(t, "mine", got["A/Z/mine.txt"])
	assert.NotZero(t, got["A/Q/T1.note"])
}

// A disk that stops working is one error, however many books are left, and
// the next sync finishes the job. It can't be parallel.
func TestADiskThatStopsWorkingStopsTheSync(t *testing.T) {
	start := newShelves(t, "")
	start.put("A/X/mine.txt", "mine")
	start.everythingAtOnce()
	want := start.want()
	for code, message := range map[syscall.Errno]string{
		syscall.ENOSPC: "the disk is full",
		syscall.EIO:    "can't be written to any more",
	} {
		stopped := 0
		// A few points, spread over the whole sync.
		for from := 1; ; from += 5 {
			s := start.at(t, filepath.Join(t.TempDir(), "dst"))
			clone(t, start.dst, s.dst)
			plan, err := s.plan()
			assert.NoError(t, err)
			flushes := 0
			var problems []error
			core.WithFlush(func() error {
				if flushes++; flushes >= from {
					return code
				}
				return nil
			}, func() { problems = carryOut(plan) })
			plan.Close()
			if flushes < from {
				assert.Zero(t, problems)
				break
			}
			stopped++
			assert.Equal(t, 1, len(problems), "%d: %v", from, problems)
			assert.Contains(t, problems[0].Error(), message)
			s.sync()
			s.assertSynced(want)
		}
		assert.NotZero(t, stopped)
	}
}

// The folder that a disk was mounted at can stay when it is unplugged.
func TestAnUnpluggedDiskIsOneError(t *testing.T) {
	t.Parallel()
	for name, disk := range map[string]func(*shelves) string{
		"the library": func(s *shelves) string { return s.dst },
		"its source":  func(s *shelves) string { return s.src },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, formats["converting"])
			s.everythingAtOnce()
			want := s.want()
			root := disk(s)
			s.kind.midway = sync.OnceFunc(func() {
				assert.NoError(t, os.Rename(root, root+".away"))
				assert.NoError(t, os.Mkdir(root, 0o755))
			})
			plan, err := s.plan()
			assert.NoError(t, err)
			problems := carryOut(plan)
			plan.Close()
			assert.Equal(t, 1, len(problems), "%v", problems)
			assert.Contains(t, problems[0].Error(), "isn't there any more")
			// Nothing was written there meanwhile.
			assert.NoError(t, os.Remove(root))

			assert.NoError(t, os.Rename(root+".away", root))
			s.sync()
			s.assertSynced(want)
		})
	}
}

func TestASourceThatGoesAwayAfterTheReviewRemovesNothing(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	before := tree(t, s.dst)
	s.remove("X")
	plan, err := s.plan()
	assert.NoError(t, err)
	defer plan.Close()
	assert.NoError(t, os.Rename(s.src, s.src+".away"))
	assert.Equal(t, 1, len(carryOut(plan)))
	assert.Equal(t, before, tree(t, s.dst))
}
