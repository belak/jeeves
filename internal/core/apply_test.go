package core

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// meddling is a kind whose files hold just a title, and whose writer changes
// the original behind core's back.
type meddling struct{ original string }

func (meddling) Schema() *Schema {
	return &Schema{Fields: []FieldDef{{Name: "title", Scope: ScopeFile}}}
}
func (meddling) DefaultConfig() string { return "" }
func (meddling) IsMedia(string) bool   { return false }

func (meddling) Read(path string) (FileData, error) {
	content, err := os.ReadFile(path)
	return FileData{
		Fields:   Fields{"title": Text(content)},
		HashType: HashUnstable,
	}, err
}

func (meddling) Hash(string) (ContentHash, error) { return "", nil }

func (m meddling) Write(
	path string, fields Fields, _ []Extra, _ Content,
) error {
	title, _ := fields["title"].(Text)
	return errors.Join(
		os.WriteFile(path, []byte(title), 0o600),
		os.WriteFile(m.original, []byte("edited meanwhile"), 0o644))
}

func TestAFileThatChangesWhileItIsWrittenStays(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	original := filepath.Join(root, "item/New")
	write(t, libraryPath(root), "version = 1\nkind = \"meddling\"\n"+
		"[names]\npath = [\"item\"]\nfile = \"{{ title }}\"\n")
	write(t, lockPath(filepath.Join(root, "item")), "version = 1\n"+
		"metadata = \"none\"\n[file.\"1\"]\nname = \"New\"\n"+
		"hash = \"x:00\"\ntitle = \"New\"\n")
	write(t, original, "Old")
	library, err := Open(root, map[string]Kind{
		"meddling": meddling{original},
	})
	assert.NoError(t, err)
	plan, err := library.Plan("item")
	assert.NoError(t, err)

	_, err = library.Apply(plan)
	var changed *ChangedError
	assert.True(t, errors.As(err, &changed), "%v", err)
	_, help := Describe(err)
	assert.Equal(t, "run it again to see what is needed now", help)
	content, err := os.ReadFile(original)
	assert.NoError(t, err)
	assert.Equal(t, "edited meanwhile", string(content))
}
