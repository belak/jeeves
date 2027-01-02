//go:build testhooks

package core_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// washing is notes that have to be washed before an import can read them.
type washing struct{ importing }

func (washing) Clean(from, to string) ([]string, error) {
	content, err := os.ReadFile(from)
	switch {
	case err != nil:
		return nil, err
	case bytes.Contains(content, []byte("ruined")):
		return nil, errors.New("can't be washed")
	case !bytes.HasPrefix(content, []byte("mud\n")):
		return nil, nil
	}
	return []string{"mud", "dust"},
		os.WriteFile(to, bytes.TrimPrefix(content, []byte("mud\n")), 0o600)
}

func TestAnImportIsOfTheCleanCopy(t *testing.T) {
	t.Parallel()
	s, input := newInput(t)
	path := filepath.Join(input, "T2.note")
	dirty := "mud\n" + note("T2", "body of T2")
	write(t, path, dirty)
	kind := washing{importing{&notes{}}}
	plan, err := s.review(input, kind)
	assert.NoError(t, err)
	assert.Equal(t, []core.ArchiveReview{
		{Description: "cleaned up (mud, dust)", Files: []string{"T2.note"}}},
		plan.Transforms)
	item, err := plan.Run()
	assert.NoError(t, err)
	content, err := os.ReadFile(filepath.Join(s.root, item, "T2.note"))
	assert.NoError(t, err)
	assert.Contains(t, string(content), "body of T2")
	assert.NotContains(t, string(content), "mud")
	now, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Equal(t, dirty, string(now), "the input changed")
}

// Errors name the user's file, and not the copy.
func TestInputThatCannotBeCleaned(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		"ruined": ": can't be washed", "mud\nno note": ": "} {
		s, input := newInput(t)
		path := filepath.Join(input, "T2.note")
		write(t, path, body)
		_, err := s.review(input, washing{importing{&notes{}}})
		var problem *core.InvalidError
		assert.True(t, errors.As(err, &problem), "%v", err)
		assert.Equal(t, path, problem.Path)
		assert.Contains(t, err.Error(), want)
	}
}
