//go:build testhooks

package core_test

// Fields that files don't hold, and what the tidy-up rules warn about.

import (
	"os"
	"path/filepath"
	"strings"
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

func TestTidyUpRulesWarnUnlessTheFieldIsOverridden(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	replace(t, s.path(lockName), "[item]\n", "[item]\ngenre = 'none'\n")
	replace(t, s.path(lockName), "title = 'T1'\n", "title = 'T1'\nauthor = '?'\n")
	warnings := func() string {
		plan, err := s.plan()
		assert.NoError(t, err)
		return strings.Join(plan.Warnings, "\n")
	}
	assert.Equal(t, "none isn't a genre\n1: ? isn't an author", warnings())
	s.override("[item]\ngenre = \"Jazz\"\n")
	assert.Equal(t, "1: ? isn't an author", warnings())
	s.override("[item]\ngenre = \"\"\n[file.1]\nauthor = \"A\"\n")
	assert.Equal(t, "", warnings())
	s.override("[item]\nauthor = \"A\"\n")
	assert.Equal(t, "none isn't a genre", warnings())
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
