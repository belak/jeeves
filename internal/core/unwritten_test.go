//go:build testhooks

package core_test

// Fields that files don't hold.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// inRoom keeps the book of a settled shelf in the room Attic.
func inRoom(t *testing.T) *shelf {
	t.Helper()
	s := settledShelf(t)
	replace(t, filepath.Join(s.root, ".jeeves/library.toml"),
		`"{{ shelf }}"`, `"{{ room }}"`)
	replace(t, s.path(lockName), "[item]\n", "[item]\nroom = 'Attic'\n")
	assert.NoError(t, s.fix())
	return s
}

func TestUnwrittenFieldsNameFoldersButStayOutOfFiles(t *testing.T) {
	t.Parallel()
	s := inRoom(t)
	assert.Equal(t, "Attic/X", s.book)
	assertUnwritten(t, s.path("T1.note"))

	s.override("[item]\nroom = \"Cellar\"\n")
	plan, err := s.plan()
	assert.NoError(t, err)
	assert.Equal(t,
		[]core.Change{core.Rename{From: "Attic/X", To: "Cellar/X"}}, plan.Changes)
	assert.NoError(t, s.fix())
	assert.Equal(t, "Cellar/X", s.book)
	assertUnwritten(t, s.path("T1.note"))
	plan, err = s.plan()
	assert.NoError(t, err)
	assert.Zero(t, plan.Changes)

	edit, err := s.library().Edit(s.book)
	assert.NoError(t, err)
	assert.Contains(t, string(edit.Text),
		"room is overridden here, and is 'Attic' in")
}

func assertUnwritten(t *testing.T, path string) {
	t.Helper()
	content, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.NotContains(t, string(content), "room")
}

// Manifests keep what files don't say, so that a library synced from a synced
// one can name folders by it too.
func TestUnwrittenFieldsPassDown(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	device := s.device("device", "")
	device.configure(`"{{ shelf }}"`, `"{% if room %}{{ room }}{% else %}-{% endif %}"`)
	s.override("X", "[item]\nroom = \"Attic\"\n")
	s.sync()
	device.sync()
	assert.NotZero(t, tree(t, device.dst)["Attic/X/T1.note"])
	assertUnwritten(t, filepath.Join(device.dst, "Attic/X/T1.note"))
}
