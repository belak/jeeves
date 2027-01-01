//go:build testhooks

package core_test

import (
	"errors"
	"io/fs"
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

// archiving is notes that an import makes into memos.
type archiving struct{ importing }

func (archiving) ArchiveFormat(string) (core.ArchiveFormat, error) {
	return core.ArchiveFormat{Extension: ".memo", Review: "made into memos",
		Produce: func(from, to string, write func(string) error) error {
			content, err := os.ReadFile(from)
			if err != nil {
				return err
			}
			if err := os.WriteFile(to, content, 0o644); err != nil {
				return err
			}
			return write(to)
		}}, nil
}

// The copies that files are made from can be as large as the input, so they
// don't stay until all of it is done. It can't be parallel.
func TestCopiesOfTheInputGoOnceTheyAreUsed(t *testing.T) {
	s, input := newInput(t)
	s.named(input)
	plan, err := s.review(input, archiving{importing{&notes{}}})
	assert.NoError(t, err)
	left := s.killedEverywhere(func() { _, err = plan.Run() })
	assert.NoError(t, err)

	// The lockfile is written when all files are made.
	checked := 0
	for _, root := range left {
		locks, err := filepath.Glob(
			filepath.Join(root, ".jeeves/import/*/.jeeves/staging/text"))
		assert.NoError(t, err)
		if len(locks) == 0 {
			continue
		}
		checked++
		folder := filepath.Join(filepath.Dir(locks[0]), "input")
		assert.NoError(t, filepath.WalkDir(folder,
			func(path string, d fs.DirEntry, err error) error {
				assert.True(t, err != nil || d.IsDir(), "%s is still there", path)
				return err
			}))
	}
	assert.NotZero(t, checked)
}
