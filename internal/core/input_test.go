package core

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

// Some filesystems can't hold both, so this can't be tried with real files
// everywhere.
func TestNamesThatOneFilesystemWouldMerge(t *testing.T) {
	t.Parallel()
	for _, names := range [][]string{
		{"Scans", "scans"}, {"a.log", "A.LOG"}, {"Caf\u00e9", "Cafe\u0301"},
		{"ß", "SS"},
	} {
		first, second, found := clash(names)
		assert.True(t, found, "%q", names)
		assert.Equal(t, names, []string{first, second})
	}
	_, _, found := clash([]string{"a", "b", "a.log"})
	assert.False(t, found)
}
