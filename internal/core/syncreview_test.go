//go:build testhooks

package core_test

// What changes between the review of a sync and its end, and what has to stay
// because its source is in doubt.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// planned is a plan that is closed when the test ends.
func (s *shelves) planned() *core.Sync {
	s.t.Helper()
	plan, err := s.plan()
	assert.NoError(s.t, err)
	s.t.Cleanup(plan.Close)
	return plan
}

func assertChanged(t *testing.T, problems []error) {
	t.Helper()
	var changed *core.ChangedError
	assert.True(t, errors.As(errors.Join(problems...), &changed),
		"%v", problems)
}

func TestCopiesThatChangeAfterTheReviewStay(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*shelves){
		"of a removed book": func(s *shelves) { s.remove("X") },
		"of a moved book":   func(s *shelves) { s.rename("X", "X", "Q") },
		"of a book that makes room for another": func(s *shelves) {
			s.rename("X", "X", "Y")
			s.rename("Y", "Y", "X")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			change(s)
			plan := s.planned()
			s.put("A/X/T1.note", "mine")
			assertChanged(t, carryOut(plan))
			assert.Equal(t, "mine", tree(t, s.dst)["A/X/T1.note"])
		})
	}
}

func TestABookThatIsBackAfterTheReviewIsNotRemoved(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	before := tree(t, s.dst)
	away := s.src + ".away"
	assert.NoError(t, os.Rename(filepath.Join(s.src, "X"), away))
	plan := s.planned()
	assert.NoError(t, os.Rename(away, filepath.Join(s.src, "X")))
	assertChanged(t, carryOut(plan))
	assert.Equal(t, before, tree(t, s.dst))
}

func TestNothingGoesWhereARemovalFailed(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	before := tree(t, s.dst)
	s.remove("X")
	s.rename("Y", "Y", "X")
	// Other names, so that only the folder is in the way.
	s.override("Y", "[file.1]\ntitle = \"Q1\"\n[file.2]\ntitle = \"Q2\"\n")
	plan := s.planned()
	s.put("A/X/T1.note", "mine")
	assertChanged(t, carryOut(plan))
	before["A/X/T1.note"] = "mine"
	assert.Equal(t, before, tree(t, s.dst))
}

// A source can lose its locks on some disks, so a sync there can start at any
// time.
func TestASourceThatStartsSyncingAfterTheReviewRemovesNothing(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	device := s.device("device", "")
	before := tree(t, device.dst)
	s.remove("X")
	s.sync()
	plan := device.planned()
	write(t, filepath.Join(s.dst, ".jeeves/syncing"), "")
	assertChanged(t, carryOut(plan))
	assert.Equal(t, before, tree(t, device.dst))
}

// It can't be parallel.
func TestASourceThatChangesWhileItIsCopiedIsNotSynced(t *testing.T) {
	s := newShelves(t, "")
	before := tree(t, s.dst)
	s.override("X", "[item]\ngenre = \"Jazz\"\n")
	plan := s.planned()
	var problems []error
	core.AtRunPoint("made", func(path string) {
		replace(t, path, "about X", "changed")
	}, func() { problems = carryOut(plan) })
	assertChanged(t, problems)
	assert.Equal(t, before, tree(t, s.dst))
}

func TestASourceThatGoesAwayWhileItIsReadIsOneError(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	s.override("X", "[item]\ngenre = \"Jazz\"\n")
	settings := filepath.Join(s.src, ".jeeves/library.toml")
	s.kind.reading = sync.OnceFunc(func() {
		assert.NoError(t, os.Remove(settings))
	})
	plan, err := s.plan()
	if err == nil {
		plan.Close()
	}
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "isn't there any more, or can't be read")
}

func TestASourceThatDidNotFinishSyncingRemovesNothing(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	device := s.device("device", "")
	s.remove("X")
	s.override("Y", "[item]\ngenre = \"Jazz\"\n")
	s.sync()
	marker := filepath.Join(s.dst, ".jeeves/syncing")
	write(t, marker, "")
	assert.Contains(t, strings.Join(device.planned().Warnings, "\n"),
		"nothing is removed")
	device.sync()
	got := tree(t, device.dst)
	assert.NotZero(t, got["A/X/T1.note"])
	assert.Contains(t, got["A/Y/T1.note"], "Jazz")

	assert.NoError(t, os.Remove(marker))
	device.sync()
	device.assertSynced(device.want())
}

func TestABookWithAnErrorInANewFolderKeepsItsCopy(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		damage func(t *testing.T, folder string)
		// keepsAll is set if it could be any book.
		keepsAll bool
	}{
		"a missing note": {func(t *testing.T, folder string) {
			assert.NoError(t, os.Remove(filepath.Join(folder, "1.note")))
		}, false},
		"no readable lockfile": {func(t *testing.T, folder string) {
			write(t, filepath.Join(folder, lockName), "nonsense")
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			moved := filepath.Join(s.src, "moved")
			assert.NoError(t, os.Rename(filepath.Join(s.src, "X"), moved))
			c.damage(t, moved)
			s.remove("W")
			_, err := s.try()
			assert.Error(t, err)
			got := tree(t, s.dst)
			assert.NotZero(t, got["A/X/T1.note"])
			assert.Equal(t, c.keepsAll, got["A/W/T1.note"] != "")
		})
	}
}

// Links where Jeeves writes files of its own are not written through.
func TestSyncWritesThroughNoLink(t *testing.T) {
	t.Parallel()
	for name, during := range map[string]bool{
		"syncing": false, "probe": false, "staging/probe": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, formats["converting"])
			precious := filepath.Join(filepath.Dir(s.dst), "precious")
			write(t, precious, "precious")
			link := func() {
				assert.NoError(t, os.Symlink(
					precious, filepath.Join(s.dst, ".jeeves", name)))
			}
			if during {
				s.kind.midway = sync.OnceFunc(link)
			} else {
				link()
			}
			// An error makes it try whether the disk still works.
			s.kind.broken = true
			s.book("N", "new")
			_, err := s.try()
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "the converter is broken")
			content, err := os.ReadFile(precious)
			assert.NoError(t, err)
			assert.Equal(t, "precious", string(content))
		})
	}
}

// The next run has to know that this one started, so nothing happens until
// that is on the disk. It can't be parallel.
func TestNothingIsRemovedBeforeTheMarkerIsOnTheDisk(t *testing.T) {
	s := newShelves(t, "")
	before := tree(t, s.dst)
	s.remove("X")
	plan := s.planned()
	var problems []error
	core.WithFlush(failingAt(1), func() { problems = carryOut(plan) })
	assert.NotZero(t, problems)
	assert.Equal(t, before, tree(t, s.dst))
}

func TestNewFieldsKeepThePermissionsOfAConvertedCopy(t *testing.T) {
	t.Parallel()
	s := newShelves(t, formats["converting"])
	path := filepath.Join(s.dst, "A/X/T1.memo")
	assert.NoError(t, os.Chmod(path, 0o600))
	s.override("X", "[item]\ngenre = \"Jazz\"\n")
	s.kind.conversions.Store(0)
	s.sync()
	assert.Zero(t, s.kind.conversions.Load())
	assert.Contains(t, tree(t, s.dst)["A/X/T1.memo"], "Jazz")
	info, err := os.Stat(path)
	assert.NoError(t, err)
	assert.Equal(t, 0o600, info.Mode().Perm())
}
