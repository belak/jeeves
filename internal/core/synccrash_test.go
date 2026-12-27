//go:build testhooks

package core_test

import (
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// killedEverywhere syncs, and returns copies of the library as it was at every
// point where that could be killed.
func (s *shelves) killedEverywhere() []string {
	s.t.Helper()
	// Files are made at the same time, in a folder that the next run clears.
	var one sync.Mutex
	var left []string
	folder := s.t.TempDir()
	kill := func() {
		one.Lock()
		defer one.Unlock()
		to := filepath.Join(folder, fmt.Sprint(len(left)+1))
		clone(s.t, s.dst, to)
		left = append(left, to)
	}
	s.kind.midway = kill
	core.AtEveryCrashPoint(kill, func() { s.sync() })
	s.kind.midway = nil
	assert.NotZero(s.t, left)
	return left
}

// A sync that is killed at any point, and then run again, gives what a new
// sync would. The library is copied at every point, which is what being killed
// there leaves, so one run tests all of them. It can't be parallel.
func TestASyncThatIsKilledIsFinishedByTheNext(t *testing.T) {
	for name, change := range map[string]func(*shelves){
		"everything at once": (*shelves).everythingAtOnce,
		"every name": func(s *shelves) {
			s.configure("\"{{ book }}\"", "\"{{ book }}\", \"in\"")
			s.configure("{{ title }}", "- {{ title }}")
		},
	} {
		s := newShelves(t, "convert = 'memo'\n[sync]\nindex = true")
		s.put("A/X/mine.txt", "mine")
		change(s)
		want := s.want()

		left := s.killedEverywhere()
		s.assertSynced(want)

		for i, dst := range left {
			t.Run(fmt.Sprintf("%s/%d", name, i+1), func(t *testing.T) {
				t.Parallel()
				again := s.at(t, dst)
				again.sync()
				again.assertSynced(want)
			})
		}
	}
}
