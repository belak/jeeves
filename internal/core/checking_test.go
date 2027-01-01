//go:build testhooks

package core_test

// Files that a kind says it can't write, before anything is approved.

import (
	"errors"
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
