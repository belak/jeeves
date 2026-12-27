package core_test

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

const module = "github.com/belak/jeeves/internal/"

func deps(t *testing.T, pkg string) []string {
	t.Helper()
	out, err := exec.Command("go", "list", "-deps", module+pkg).Output()
	assert.NoError(t, err)
	return strings.Fields(string(out))
}

// readSources puts the files that go list reads into the test's cache key,
// which can't see what a subprocess reads.
func readSources(t *testing.T) {
	t.Helper()
	for _, root := range []string{".", "../kinds"} {
		err := filepath.WalkDir(root,
			func(path string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				_, err = os.ReadFile(path)
				return err
			})
		assert.NoError(t, err)
	}
}

// Core knows nothing about any kind, and kinds nothing about each other.
func TestImportBoundaries(t *testing.T) {
	readSources(t)
	kinds := []string{"kinds/music", "kinds/books"}
	for _, pkg := range append([]string{"core"}, kinds...) {
		got := deps(t, pkg)
		assert.True(t, slices.Contains(got, module+pkg))
		for _, dep := range got {
			if dep != module+pkg {
				assert.False(t, strings.HasPrefix(dep, module+"kinds"),
					"%s imports %s", pkg, dep)
			}
		}
	}
}
