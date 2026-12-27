package e2e

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// Go only reruns a cached test if something that it read has changed, and it
// can't see what the build in TestMain reads. So read the binary's sources.
func TestSourcesArePartOfTheCacheKey(t *testing.T) {
	t.Parallel()
	for _, root := range []string{"../cmd", "../internal", "testdata"} {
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
