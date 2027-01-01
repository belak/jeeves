//go:build testhooks

package core_test

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// importing is notes that can be imported, all of them as one book.
type importing struct{ *notes }

func (importing) CheckInput(_, _ []string) error { return nil }

func (importing) Verify(string) (core.Verified, error) {
	return core.Verified{}, nil
}

func (importing) Describe(files []core.InputFile) ([]core.Described, error) {
	out := make([]core.Described, len(files))
	for i, file := range files {
		out[i] = core.Described{
			Key: core.FileKey(fmt.Sprint(i + 1)), Fields: file.Fields}
	}
	return out, nil
}

// newInput is an empty library and a folder with a book to import into it.
func newInput(t *testing.T) (s *shelf, input string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	s = &shelf{t: t, root: filepath.Join(base, "library"), book: "A/X"}
	assert.NoError(t, os.Mkdir(s.root, 0o755))
	_, err = core.Init(s.root, "notes", s.kinds())
	assert.NoError(t, err)
	input = filepath.Join(base, "input")
	for _, title := range []string{"T1", "T2"} {
		write(t, filepath.Join(input, title+".note"),
			note(title, "body of "+title))
	}
	return s, input
}

func (s *shelf) add(input string) error {
	s.t.Helper()
	plan, err := s.review(input, importing{&notes{}})
	if err != nil {
		return err
	}
	_, err = plan.Run()
	return err
}

// review plans an import.
func (s *shelf) review(input string, kind core.Kind) (*core.Import, error) {
	s.t.Helper()
	library, err := core.Open(s.root, map[string]core.Kind{"notes": kind})
	assert.NoError(s.t, err)
	read, err := library.ReadInput(input)
	if err != nil {
		return nil, err
	}
	draft, err := library.Unmatched(read)
	if err != nil {
		return nil, err
	}
	return draft.Plan()
}

// named gives the input what it lacks, which is the shelf and book.
func (s *shelf) named(input string) {
	s.t.Helper()
	for _, title := range []string{"T1", "T2"} {
		write(s.t, filepath.Join(input, title+".note"),
			"shelf: A\nbook: X\n"+note(title, "body of "+title))
	}
}

// assertImported checks that the book is there in full, or else that importing
// it again works, and that the input is as it was.
func (s *shelf) assertImported(input string, before map[string]string) {
	s.t.Helper()
	assert.Equal(s.t, before, everything(s.t, input))
	if _, err := os.Stat(s.path("")); err != nil {
		assert.NoError(s.t, s.add(input))
		_, err = os.Stat(filepath.Join(s.root, ".jeeves/import"))
		assert.IsError(s.t, err, os.ErrNotExist)
	}
	plan, err := s.plan()
	assert.NoError(s.t, err)
	assert.Zero(s.t, len(plan.Changes), "%v", plan.Changes)
	s.assertWhole("body of T1", "body of T2")
}

func TestAnImportThatIsKilledLeavesAllOrNothing(t *testing.T) {
	s, input := newInput(t)
	s.named(input)
	before := everything(t, input)
	left := s.killedEverywhere(func() { assert.NoError(t, s.add(input)) })
	assert.NotZero(t, left)
	for _, root := range left {
		again := &shelf{t: t, root: root, book: s.book}
		again.assertImported(input, before)
	}
}

func TestAnImportWithAFlushThatFailsLeavesAllOrNothing(t *testing.T) {
	for n := int64(1); ; n++ {
		s, input := newInput(t)
		s.named(input)
		before := everything(t, input)
		var err error
		core.WithFlush(failingAt(n), func() { err = s.add(input) })
		if err != nil {
			assert.IsError(t, err, syscall.ENOSPC)
			if _, err := os.Stat(s.path("")); err != nil {
				_, err = os.Stat(filepath.Join(s.root, "A"))
				assert.IsError(t, err, os.ErrNotExist, "an empty folder stayed")
			}
		}
		s.assertImported(input, before)
		if err == nil {
			assert.True(t, n > 1)
			break
		}
	}
}

// Saving an edit and then fixing, killed at any point, leaves the old overrides
// or the new ones, and fixing finishes either. update saves the same way.
func TestAnEditThatIsKilledIsFinishedByFix(t *testing.T) {
	const old = "[item]\ngenre = \"Pop\"\n"
	const new = old + "book = \"Y\"\n"
	s := settledShelf(t)
	s.override(old)
	assert.NoError(t, s.fix())
	edit, err := s.library().Edit(s.book)
	assert.NoError(t, err)
	plan, err := edit.Plan([]byte(new))
	assert.NoError(t, err)
	left := s.killedEverywhere(func() {
		_, err := s.library().Apply(plan)
		assert.NoError(t, err)
	})
	assert.NotZero(t, left)
	saved := 0
	for _, root := range left {
		again := s.at(t, root)
		again.assertWhole("one", "two")
		assert.NoError(t, again.fix())
		text, err := os.ReadFile(again.path(overridesName))
		assert.NoError(t, err)
		if string(text) == new {
			saved++
			assert.Equal(t, "A/Y", again.book)
		} else {
			assert.Equal(t, old, string(text))
			assert.Equal(t, "A/X", again.book)
		}
	}
	assert.NotZero(t, saved)
	assert.True(t, saved < len(left))
}
