//go:build testhooks

package core_test

// Files that a kind says it can't write, before anything is approved.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// picky is a kind that can't write a book of the genre Horror.
type picky struct {
	*notes
	checked *[]string
}

func (p picky) Check(path string, fields core.Fields) error {
	*p.checked = append(*p.checked, filepath.Base(path))
	if fields["genre"] == core.Text("Horror") {
		return errors.New("too scary")
	}
	return nil
}

func TestAPlanRefusesWhatCannotBeWritten(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	var checked []string
	library, err := core.Open(s.root,
		map[string]core.Kind{"notes": picky{&notes{}, &checked}})
	assert.NoError(t, err)
	_, err = library.Plan(s.book)
	assert.NoError(t, err)
	assert.Zero(t, checked, "nothing is to be written")

	s.override("[file.1]\nauthor = \"A\"\n")
	_, err = library.Plan(s.book)
	assert.NoError(t, err)
	assert.Equal(t, []string{"T1.note"}, checked, "only what changes")

	s.override("[file.1.path]\ntitle = \"Other\"\n")
	checked = nil
	_, err = library.Plan(s.book)
	assert.NoError(t, err)
	assert.Zero(t, checked, "renaming doesn't write")

	s.override("[item]\ngenre = \"Horror\"\n")
	_, err = library.Plan(s.book)
	assert.Error(t, err)
	assert.Equal(t, s.path("T1.note")+": too scary", err.Error())
}

// choosy is a kind that only converts notes about memos, which can't be
// Horror either way.
type choosy struct {
	importing
	checked *[]string
}

func (c choosy) Check(path string, fields core.Fields) error {
	return picky{c.notes, c.checked}.Check(path, fields)
}

func (c choosy) ArchiveFormat(path string) (core.ArchiveFormat, error) {
	content, err := os.ReadFile(path)
	switch {
	case err != nil:
		return core.ArchiveFormat{}, err
	case bytes.Contains(content, []byte("sealed")):
		return core.ArchiveFormat{}, errors.New("is sealed")
	case !bytes.Contains(content, []byte("memo")):
		return core.ArchiveFormat{}, nil
	}
	format, err := archiving{}.ArchiveFormat(path)
	format.Check = func(fields core.Fields) error {
		return c.Check("memo of "+filepath.Base(path), fields)
	}
	return format, err
}

func TestAnImportIsConvertedByItsContent(t *testing.T) {
	t.Parallel()
	s, input := newInput(t)
	var checked []string
	kind := choosy{importing{&notes{}}, &checked}
	write(t, filepath.Join(input, "T2.note"), note("T2", "a memo"))
	plan, err := s.review(input, kind)
	assert.NoError(t, err)
	assert.Equal(t, []core.ArchiveReview{
		{Description: "made into memos", Files: []string{"T2.memo"}}},
		plan.Transforms)
	assert.Equal(t, []string{"T1.note", "memo of T2.note"}, checked)

	replace(t, filepath.Join(input, "T2.note"), "a memo", "sealed")
	_, err = s.review(input, kind)
	assert.Error(t, err)
	assert.Equal(t, filepath.Join(input, "T2.note")+": is sealed", err.Error())
}

func TestAnImportSaysFirstWhatCannotBeWritten(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"plain", "a memo"} {
		s, input := newInput(t)
		for _, name := range []string{"T1.note", "T2.note"} {
			write(t, filepath.Join(input, name),
				note(name[:2], body, "genre: Horror\n"))
		}
		_, err := s.review(input, choosy{importing{&notes{}}, new([]string)})
		// An override can solve it.
		var overridable *core.OverridableError
		assert.True(t, errors.As(err, &overridable), "%v", err)
		assert.Equal(t, filepath.Join(input, "T1.note")+": too scary", err.Error())
	}
}

// located is a kind that reads more of an input when it describes it.
type located struct{ importing }

func (l located) Describe(files []core.InputFile) ([]core.Described, error) {
	for _, file := range files {
		if _, err := os.Stat(file.Path); err != nil {
			return nil, err
		}
	}
	return l.importing.Describe(files)
}

func TestAKindIsToldWhereTheInputIs(t *testing.T) {
	t.Parallel()
	s, input := newInput(t)
	_, err := s.review(input, located{importing{&notes{}}})
	assert.NoError(t, err)
}
