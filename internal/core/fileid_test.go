//go:build testhooks

package core_test

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

var idLine = regexp.MustCompile(`(?m)^id: (.+)\n`)

// stamped is a settled shelf of a kind whose files hold IDs.
func stamped(t *testing.T) *shelf {
	t.Helper()
	s := newShelf(t)
	s.ids = true
	assert.NoError(t, s.fix())
	return s
}

// id returns the ID that a file holds, or "".
func (s *shelf) id(name string) string {
	s.t.Helper()
	return idIn(s.t, s.path(name))
}

func idIn(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	assert.NoError(t, err)
	if found := idLine.FindSubmatch(content); found != nil {
		return string(found[1])
	}
	return ""
}

func (s *shelf) lockText() string {
	s.t.Helper()
	text, err := os.ReadFile(s.path(lockName))
	assert.NoError(s.t, err)
	return string(text)
}

func (s *shelf) assertSettled() {
	s.t.Helper()
	plan, err := s.plan()
	assert.NoError(s.t, err)
	assert.Zero(s.t, plan.Changes)
}

func TestFixGivesFilesIDs(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	assert.Equal(t, "", s.id("T1.note"))
	s.ids = true
	plan, err := s.plan()
	assert.NoError(t, err)
	review := core.Render((&notes{ids: true}).Schema(), "A/X",
		plan.Changes, nil, false)
	assert.Contains(t, review, "1, 2 id:\n    + added\n")
	before := s.lockText()
	assert.NotContains(t, before, "\nid = ")

	assert.NoError(t, s.fix())
	one, two := s.id("T1.note"), s.id("T2.note")
	assert.NotEqual(t, one, two)
	for _, id := range []string{one, two} {
		assert.NotZero(t, id)
		assert.Contains(t, s.lockText(), "id = '"+id+"'")
	}
	s.assertSettled()
}

// A file whose content isn't known to be right doesn't get an ID.
func TestAFileInDoubtGetsNoID(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	s.ids = true
	s.write("T1.note", note("T1", "other"))
	s.assertRefused("content doesn't match", s.fix)
}

func TestAnIDThatIsLostIsRestored(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{
		"missing": "", "another": "id: someone-else\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := stamped(t)
			want := s.id("T1.note")
			s.write("T1.note", line+note("T1", "one"))
			assert.NoError(t, s.fix())
			assert.Equal(t, want, s.id("T1.note"))
			s.assertSettled()

			s.write("T1.note", line+note("T1", "other"))
			s.assertRefused("content doesn't match", s.fix)
		})
	}
}

func TestAnEditedFileIsReviewedAndKept(t *testing.T) {
	t.Parallel()
	s := stamped(t)
	replace(t, s.path("T1.note"), "one", "edited")
	plan, err := s.plan()
	assert.NoError(t, err)
	review := core.Render((&notes{ids: true}).Schema(), "A/X",
		plan.Changes, nil, false)
	assert.Contains(t, review, "1 content:\n    + edited outside jeeves\n")
	assert.Equal(t, 1, len(plan.Changes))

	// What was approved is this edit, and not a later one.
	replace(t, s.path("T1.note"), "edited", "edited twice")
	_, err = s.library().Apply(plan)
	var changed *core.ChangedError
	assert.True(t, errors.As(err, &changed), "%v", err)

	assert.NoError(t, s.fix())
	s.assertWhole("edited twice", "two")
	s.assertSettled()
}

func TestFilesThatSwapAreStillAnError(t *testing.T) {
	t.Parallel()
	s := stamped(t)
	one, two := s.path("T1.note"), s.path("T2.note")
	assert.NoError(t, os.Rename(one, one+"x"))
	assert.NoError(t, os.Rename(two, one))
	assert.NoError(t, os.Rename(one+"x", two))
	s.assertRefused("content doesn't match", s.fix)
}

func TestIDsCannotBeOverriddenOrNameFiles(t *testing.T) {
	t.Parallel()
	s := stamped(t)
	edit, err := s.library().Edit(s.book)
	assert.NoError(t, err)
	assert.NotContains(t, string(edit.Text), s.id("T1.note"))
	s.override("[file.1]\nid = \"x\"\n")
	s.assertRefused("id can't be set here", s.fix)
	assert.NoError(t, os.Remove(s.path(overridesName)))
	replace(t, filepath.Join(s.root, ".jeeves/library.toml"),
		"{{ title }}", "{{ id }}")
	_, err = s.plan()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown field: id")
}

// It can't be parallel, as every test of crash points.
func TestGivingIDsThatIsKilledIsFinishedByFix(t *testing.T) {
	s := settledShelf(t)
	replace(t, s.path("T1.note"), "book: X", "book: Z")
	s.ids = true
	left := s.killedEverywhere(func() { assert.NoError(t, s.fix()) })
	assert.NotZero(t, left)
	for _, root := range left {
		again := s.at(t, root)
		again.ids = true
		again.assertWhole("one", "two")
		assert.NoError(t, again.fix())
		assert.NotZero(t, again.id("T1.note"))
		assert.NotZero(t, again.id("T2.note"))
		again.assertSettled()
	}
}

func TestImportGivesIDs(t *testing.T) {
	t.Parallel()
	s, input := newInput(t)
	s.ids = true
	s.named(input)
	// As if it came from another library.
	replace(t, filepath.Join(input, "T1.note"), "shelf: A", "id: foreign\nshelf: A")
	kind := importing{&notes{ids: true}}
	plan, err := s.review(input, kind)
	assert.NoError(t, err)
	assert.Zero(t, plan.Changes)
	_, err = plan.Run()
	assert.NoError(t, err)
	assert.NotZero(t, s.id("T1.note"))
	assert.NotEqual(t, "foreign", s.id("T1.note"))
	assert.NotEqual(t, s.id("T1.note"), s.id("T2.note"))
	s.assertSettled()

	// A copy of a file that this library has.
	again := filepath.Join(t.TempDir(), "again")
	write(t, filepath.Join(again, "T9.note"),
		"book: Other\nid: "+s.id("T2.note")+"\nshelf: A\ntitle: T9\n\nedited")
	_, err = s.review(again, kind)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "already in the library: A/X/T2.note")
}

// stampedShelves are synced before and after the source gets IDs.
func stampedShelves(t *testing.T, settings string) *shelves {
	t.Helper()
	s := newShelves(t, settings)
	s.kind.ids = true
	s.stamp("X")
	s.sync()
	return s
}

// stamp fixes a book of the source, which gives its files IDs.
func (s *shelves) stamp(folder string) {
	s.t.Helper()
	source := &shelf{t: s.t, root: s.src, book: folder, ids: true}
	assert.NoError(s.t, source.fix())
}

func TestSyncCopiesIDs(t *testing.T) {
	t.Parallel()
	for format, settings := range formats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, settings)
			s.kind.ids = true
			source := tree(t, s.src)
			assert.Equal(t, "", s.sync(), "the source has no IDs yet")
			assert.Equal(t, source, tree(t, s.src))

			s.stamp("X")
			s.kind.conversions.Store(0)
			review := s.sync()
			assert.Equal(t, int64(0), s.kind.conversions.Load())
			assert.Contains(t, review, "change tags of 2 files")
			ext := map[string]string{"": ".note"}[settings]
			if ext == "" {
				ext = ".memo"
			}
			want := idIn(t, filepath.Join(s.src, "A/X/T1.note"))
			assert.NotZero(t, want)
			assert.Equal(t, want, idIn(t, filepath.Join(s.dst, "A/X/T1"+ext)))
			assert.Equal(t, "", idIn(t, filepath.Join(s.dst, "A/Y/T1"+ext)))
			s.assertSynced(s.want())
		})
	}
}

func TestSyncReplacesACopyThatWasEdited(t *testing.T) {
	t.Parallel()
	s := stampedShelves(t, "")
	want := tree(t, s.dst)
	replace(t, filepath.Join(s.dst, "A/X/T1.note"), "about X", "scribbles")
	plan, err := s.plan()
	assert.NoError(t, err)
	assert.Contains(t, plan.Review(false), "replace 1 file edited here")
	assert.Contains(t, plan.Review(true), "T1.note: replace, since it was edited here")
	plan.Close()
	s.sync()
	s.assertSynced(want)

	// Without the ID, it could be anyone's.
	write(t, filepath.Join(s.dst, "A/X/T1.note"), "\n\nmine")
	_, err = s.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "was changed by something else")
}

func TestSyncFollowsAnItemByItsIDs(t *testing.T) {
	t.Parallel()
	s := stampedShelves(t, "")
	// Another folder in the source, and other content, so that only the IDs
	// say that it is the same book.
	replace(t, filepath.Join(s.src, "A/X/T1.note"), "about X", "revised")
	replace(t, filepath.Join(s.src, "A/X/T2.note"), "more about X", "revised too")
	source := &shelf{t: t, root: s.src, book: "A/X", ids: true}
	source.override("[item]\nbook = \"Q\"\n")
	assert.NoError(t, source.fix())
	s.put("A/X/mine.txt", "mine")
	review := s.sync()
	assert.Contains(t, review, "A/X: move to A/Q")
	assert.False(t, strings.Contains(review, "remove"), "%s", review)
	s.assertSynced(s.want())
}

// sourced is a kind with one entry, whose genre is what the test says.
type sourced struct {
	importing
	genre string
}

func (sourced) ParseID(text string) (string, error) { return text, nil }

func (sourced) Identify([]core.InputFile) (string, bool) { return "", false }

func (sourced) SearchHelp() string { return "" }

func (sourced) Search(
	[]core.InputFile, string, fetch.Cache,
) ([]core.Candidate, error) {
	return nil, nil
}

func (s sourced) Fetch(id string, _ fetch.Cache) (core.Entry, error) {
	part := func(n string) core.Part {
		return core.Part{Key: core.FileKey(n), ID: "part-" + n,
			Fields: core.Fields{"title": core.Text("T" + n)}}
	}
	return core.Entry{ID: id, Fields: core.Fields{
		"shelf": core.Text("A"), "book": core.Text("X"),
		"genre": core.Text(s.genre),
	}, Parts: []core.Part{part("1"), part("2")}}, nil
}

func (sourced) Assign(
	files []core.InputFile, _ []core.Part, _ fetch.Cache,
) ([]int, []string, error) {
	out := make([]int, len(files))
	for i := range files {
		out[i] = i
	}
	return out, nil, nil
}

func TestUpdateKeepsIDs(t *testing.T) {
	t.Parallel()
	s := stamped(t)
	one, two := s.id("T1.note"), s.id("T2.note")
	library, err := core.Open(s.root, map[string]core.Kind{
		"notes": sourced{importing{&notes{ids: true}}, "Jazz"}})
	assert.NoError(t, err)
	update, err := library.Update(s.book, "test:1")
	assert.NoError(t, err)
	_, err = library.Apply(update.Plan)
	assert.NoError(t, err)
	assert.Contains(t, s.lockText(), "metadata = 'test:1'")
	assert.Equal(t, []string{one, two},
		[]string{s.id("T1.note"), s.id("T2.note")})
	s.assertSettled()
}

func TestACopyOfACopyHasTheID(t *testing.T) {
	t.Parallel()
	s := stampedShelves(t, "")
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	next := &shelves{t: t, kind: &notes{ids: true}, src: s.dst,
		dst: filepath.Join(base, "next"), own: map[string]string{}}
	assert.NoError(t, os.Mkdir(next.dst, 0o755))
	next.start("")
	want := idIn(t, filepath.Join(s.src, "A/X/T1.note"))
	assert.NotZero(t, want)
	assert.Equal(t, want, idIn(t, filepath.Join(next.dst, "A/X/T1.note")))

	// An edited copy in the middle has to be put right there first.
	replace(t, filepath.Join(s.dst, "A/X/T1.note"), "about X", "scribbles")
	_, err = next.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "changed: T1.note")
	s.sync()
	next.assertSynced(tree(t, s.dst))
}
