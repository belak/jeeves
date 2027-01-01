//go:build testhooks

package core_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

// growing is notes whose books get more of them later.
type growing struct{ importing }

func (growing) ParseID(text string) (string, error) { return text, nil }

func (growing) Identify([]core.InputFile) (string, bool) { return "", false }

func (growing) SearchHelp() string { return "" }

func (growing) Search(
	[]core.InputFile, string, fetch.Cache,
) ([]core.Candidate, error) {
	return nil, nil
}

func (growing) Fetch(string, fetch.Cache) (core.Entry, error) {
	return core.Entry{}, nil
}

func (growing) Assign(
	files []core.InputFile, _ []core.Part, _ fetch.Cache,
) ([]int, []string, error) {
	return make([]int, len(files)), nil, nil
}

func (growing) NextKey(taken []core.FileKey) core.FileKey {
	return core.FileKey(strings.Repeat("n", len(taken)+1))
}

func (growing) PartsName() string { return "notes" }

// grown is a book of two notes, and an input with a third one.
func grown(t *testing.T) (s *shelf, more string) {
	t.Helper()
	s, input := newInput(t)
	s.named(input)
	s.kind = growing{importing{&notes{ids: true}}}
	plan, err := s.review(input, s.kind)
	assert.NoError(t, err)
	_, err = plan.Run()
	assert.NoError(t, err)
	more = filepath.Join(filepath.Dir(input), "more")
	write(t, filepath.Join(more, "x.note"),
		"author: Me\n"+note("T3", "body of T3"))
	return s, more
}

func (s *shelf) reviewMore(input string) (*core.Import, error) {
	s.t.Helper()
	library := s.library()
	read, err := library.ReadInput(input)
	if err != nil {
		return nil, err
	}
	if err := library.AddTo(read, s.book); err != nil {
		return nil, err
	}
	draft, err := library.Unmatched(read)
	if err != nil {
		return nil, err
	}
	return draft.Plan()
}

func (s *shelf) addMore(input string) error {
	s.t.Helper()
	plan, err := s.reviewMore(input)
	if err != nil {
		return err
	}
	_, err = plan.Run()
	return err
}

// assertMore checks that the book has all three notes, and nothing is left.
func (s *shelf) assertMore() {
	s.t.Helper()
	plan, err := s.plan()
	assert.NoError(s.t, err)
	assert.Zero(s.t, plan.Changes)
	assert.Zero(s.t, plan.Unmanaged)
	s.assertWhole("body of T1", "body of T2", "body of T3")
	text, err := os.ReadFile(s.path(overridesName))
	assert.NoError(s.t, err)
	assert.Contains(s.t, string(text), "[file.'nnn']\ntitle = 'T3'\nauthor = 'Me'\n")
	for _, name := range []string{".jeeves/staging", ".jeeves/overrides.next.toml"} {
		_, err = os.Stat(s.path(name))
		assert.IsError(s.t, err, os.ErrNotExist, "%s", name)
	}
}

func TestAddingToAnItem(t *testing.T) {
	t.Parallel()
	s, more := grown(t)
	write(t, filepath.Join(more, "cover.jpg"), "x")
	before := everything(t, s.root)
	plan, err := s.reviewMore(more)
	assert.NoError(t, err)
	assert.True(t, plan.Adds)
	assert.Equal(t, 1, plan.Files())
	assert.Equal(t,
		[]string{"not copied, since the item exists: cover.jpg"}, plan.Warnings)
	assert.Equal(t, before, everything(t, s.root), "a review wrote something")
	_, err = plan.Run()
	assert.NoError(t, err)
	s.assertMore()
	after := everything(t, s.root)
	for path, content := range before {
		if !strings.Contains(path, ".jeeves") {
			assert.Equal(t, content, after[path], "%s", path)
		}
	}
	err = s.addMore(more)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "already in the library: A/X/T3.note")
}

// Killed anywhere, the item is valid, or fix makes it so, and the same import
// works again unless it was done. It can't be parallel.
func TestAddingThatIsKilledCanBeRepeated(t *testing.T) {
	s, more := grown(t)
	left := s.killedEverywhere(func() { assert.NoError(t, s.addMore(more)) })
	assert.NotZero(t, left)
	outcomes := map[string]int{}
	for _, root := range left {
		again := &shelf{t: t, root: root, book: s.book, kind: s.kind}
		if _, err := again.plan(); err != nil {
			outcomes["interrupted"]++
		}
		assert.NoError(t, again.fix())
		again.assertWhole("body of T1", "body of T2")
		plan, err := again.plan()
		assert.NoError(t, err)
		assert.Zero(t, plan.Changes)
		if len(plan.Unmanaged) > 0 {
			outcomes["left behind"]++
		}
		if err := again.addMore(more); err != nil {
			outcomes["done"]++
			assert.Contains(t, err.Error(), "already in the library")
		}
		again.assertMore()
	}
	for _, name := range []string{"interrupted", "left behind", "done"} {
		assert.NotZero(t, outcomes[name], "%s", name)
	}
}

func TestAddingWithAFlushThatFailsCanBeRepeated(t *testing.T) {
	for n := int64(1); ; n++ {
		s, more := grown(t)
		before := everything(t, s.root)
		var err error
		core.WithFlush(failingAt(n), func() { err = s.addMore(more) })
		if err == nil {
			assert.True(t, n > 1)
			break
		}
		assert.IsError(t, err, syscall.ENOSPC)
		after := everything(t, s.root)
		if after[s.path(lockName)] == before[s.path(lockName)] {
			assert.Equal(t, before, after, "flush %d left something", n)
			assert.NoError(t, s.addMore(more))
		}
		assert.NoError(t, s.fix())
		s.assertMore()
	}
}

func TestWhatCannotBeAdded(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(s *shelf, more string)
		want   string
	}{
		"to an item that isn't settled": {func(s *shelf, _ string) {
			replace(s.t, s.path("T1.note"), "title: T1", "title: Q")
		}, "run `jeeves fix` before adding to it"},
		"a note that is there": {func(s *shelf, more string) {
			write(s.t, filepath.Join(more, "x.note"), note("Q", "body of T2"))
		}, "already in the library: A/X/T2.note"},
		"a name that the item has": {func(s *shelf, more string) {
			replace(s.t, filepath.Join(more, "x.note"), "title: T3", "title: T2")
		}, "would both be named T2.note"},
		"a name that something else has": {func(s *shelf, _ string) {
			s.write("T3.note", note("T3", "someone else's"))
		}, "needs a name that is taken: T3.note"},
		"a name that the same note without an ID has": {func(s *shelf, _ string) {
			s.write("T3.note", "author: Me\n"+note("T3", "body of T3"))
		}, "needs a name that is taken: T3.note"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, more := grown(t)
			c.change(s, more)
			before := everything(t, s.root)
			err := s.addMore(more)
			assert.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			assert.Equal(t, before, everything(t, s.root))
		})
	}
}

// The editor shows the overrides of the whole item, but only those of the new
// files can change here.
func TestAddingChangesNothingElse(t *testing.T) {
	t.Parallel()
	s, more := grown(t)
	library := s.library()
	read, err := library.ReadInput(more)
	assert.NoError(t, err)
	assert.NoError(t, library.AddTo(read, s.book))
	draft, err := library.Unmatched(read)
	assert.NoError(t, err)
	shown, err := draft.EditorText()
	assert.NoError(t, err)
	edit := func(old, new string) error {
		t.Helper()
		assert.Contains(t, string(shown), old)
		_, err := draft.Edit(shown,
			[]byte(strings.Replace(string(shown), old, new, 1)))
		assert.NoError(t, err)
		_, err = draft.Plan()
		return err
	}
	err = edit("title = 'T1'", "title = 'Q'")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "would change more than the new files")
	err = edit("book = 'X'", "book = 'Y'")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "would change more than the new files")
	assert.NoError(t, edit("title = 'T3'", "title = 'T4'"))
}

func TestAnItemThatChangesAfterTheReviewIsNotAddedTo(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(s *shelf, more string){
		"its overrides": func(s *shelf, _ string) {
			text, err := os.ReadFile(s.path(overridesName))
			assert.NoError(s.t, err)
			s.override(string(text) + "# new\n")
		},
		"its files": func(s *shelf, _ string) {
			replace(s.t, s.path("T1.note"), "title: T1", "title: Q")
		},
		"its folder": func(s *shelf, _ string) {
			s.write("T3.note", "someone else's")
		},
		"the input": func(s *shelf, more string) {
			replace(s.t, filepath.Join(more, "x.note"), "body of", "changed")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, more := grown(t)
			plan, err := s.reviewMore(more)
			assert.NoError(t, err)
			change(s, more)
			before := everything(t, s.root)
			_, err = plan.Run()
			var changed *core.ChangedError
			assert.True(t, errors.As(err, &changed), "%v", err)
			assert.Equal(t, before, everything(t, s.root))
		})
	}
}
