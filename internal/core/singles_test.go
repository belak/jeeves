//go:build testhooks

package core_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func TestASingleFileAsInput(t *testing.T) {
	t.Parallel()
	s, input := newInput(t)
	grows := growing{importing{&notes{}}}
	read := func(kind core.Kind, path string) (*core.Input, error) {
		library, err := core.Open(s.root, map[string]core.Kind{"notes": kind})
		assert.NoError(t, err)
		return library.ReadInput(path)
	}
	refused := func(kind core.Kind, path, want string) {
		t.Helper()
		_, err := read(kind, path)
		assert.Error(t, err)
		assert.Equal(t, want, err.Error())
	}
	takes := func(path string) {
		t.Helper()
		got, err := read(grows, path)
		assert.NoError(t, err)
		assert.Equal(t, 1, len(got.Files()))
		assert.Equal(t, filepath.Base(path), got.Files()[0].Name)
	}
	one := filepath.Join(input, "T1.note")
	takes(one)
	refused(importing{&notes{}}, one, one+": not a folder")

	// Its folder can hold the library, or have any name for it.
	beside := filepath.Join(filepath.Dir(s.root), "unnamed")
	write(t, beside, note("T", "body"))
	takes(beside)

	inside := filepath.Join(s.root, "x.note")
	write(t, inside, note("T", "body"))
	refused(grows, inside, inside+": already in the library")

	// A device can have its own files in a hidden folder of a synced library.
	device := filepath.Join(filepath.Dir(s.root), "device")
	write(t, filepath.Join(device, ".jeeves/library.toml"),
		"version = 1\nkind = 'notes'\nsync_from = '/x'\n")
	for name, allowed := range map[string]bool{
		".store/books/1": true, "A/1": false, ".jeeves/1": false} {
		path := filepath.Join(device, name)
		write(t, path, note("T", "body"))
		if allowed {
			takes(path)
			continue
		}
		refused(grows, path, device+": is a synced library, so its files "+
			"can't be imported")
	}

	assert.NoError(t, os.Mkdir(filepath.Join(input, ".jeeves"), 0o755))
	refused(grows, one, one+": already managed by jeeves, so copy the file instead")
}
