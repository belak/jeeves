//go:build testhooks

package core_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// assertNothingAdded checks that an import left nothing behind.
func (s *shelf) assertNothingAdded() {
	s.t.Helper()
	for _, name := range []string{"A", ".jeeves/import"} {
		_, err := os.Stat(filepath.Join(s.root, name))
		assert.IsError(s.t, err, os.ErrNotExist, "%s", name)
	}
}

func TestAnInputThatChangesAfterTheReviewIsNotImported(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, input string){
		"a title": func(t *testing.T, input string) {
			replace(t, filepath.Join(input, "T1.note"), "title: T1", "title: Q")
		},
		"a body": func(t *testing.T, input string) {
			replace(t, filepath.Join(input, "T1.note"), "body of", "changed")
		},
		"another file": func(t *testing.T, input string) {
			write(t, filepath.Join(input, "log.txt"), "more")
		},
		"another file that goes": func(t *testing.T, input string) {
			assert.NoError(t, os.Remove(filepath.Join(input, "log.txt")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, input := newInput(t)
			s.named(input)
			write(t, filepath.Join(input, "log.txt"), "log")
			plan, err := s.review(input, importing{&notes{}})
			assert.NoError(t, err)
			change(t, input)
			_, err = plan.Run()
			var changed *core.ChangedError
			assert.True(t, errors.As(err, &changed), "%v", err)
			s.assertNothingAdded()
		})
	}
}

// It can't be parallel.
func TestWhatGoesWrongWhileCopyingIsNoticed(t *testing.T) {
	for name, c := range map[string]struct {
		point, file, old, new string
	}{
		"input that changes while copied": {
			"copying", "log.txt", "log", "more"},
		"a copy with another title": {
			"copied", ".note", "title: T1", "title: Q"},
		"a copy with another extra": {
			"copied", ".note", "title: T1", "title: T1\nmood: calm"},
		"a copy with another body": {
			"copied", ".note", "body of T1", "changed"},
	} {
		t.Run(name, func(t *testing.T) {
			s, input := newInput(t)
			s.named(input)
			write(t, filepath.Join(input, "log.txt"), "log")
			plan, err := s.review(input, importing{&notes{}})
			assert.NoError(t, err)
			happened := false
			core.AtRunPoint(c.point, func(path string) {
				content, err := os.ReadFile(path)
				assert.NoError(t, err)
				if strings.HasSuffix(path, c.file) &&
					strings.Contains(string(content), c.old) {
					happened = true
					replace(t, path, c.old, c.new)
				}
			}, func() { _, err = plan.Run() })
			assert.True(t, happened)
			var changed *core.ChangedError
			assert.True(t, errors.As(err, &changed), "%v", err)
			s.assertNothingAdded()
		})
	}
}
