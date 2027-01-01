package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

type localMedia struct{}

func (localMedia) Schema() *core.Schema {
	return &core.Schema{Fields: []core.FieldDef{
		{Name: "title", Required: true},
		{Name: "summary", Role: core.RoleMeasured},
	}}
}

func (localMedia) DefaultConfig() string {
	return "version = 1\nkind = 'local'\n[names]\n" +
		"path = ['{{ title }}']\nfile = '{{ title }}'\n"
}

func (localMedia) IsMedia(name string) bool {
	ext := filepath.Ext(name)
	return ext == ".draft" || ext == ".story"
}

func (localMedia) Read(path string) (core.FileData, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return core.FileData{}, err
	}
	text := strings.TrimPrefix(string(data), "archive\n")
	title, rest, ok := strings.Cut(text, "\n")
	summary, body, hasBody := strings.Cut(rest, "\n")
	if !ok || !hasBody {
		return core.FileData{}, fmt.Errorf("%s has no body", path)
	}
	return core.FileData{
		Fields: core.Fields{"title": core.Text(title), "summary": core.Text(summary)},
		Hash:   core.NewData([]byte(body), "").Hash,
	}, nil
}

func (k localMedia) Hash(path string) (core.ContentHash, error) {
	data, err := k.Read(path)
	return data.Hash, err
}

func (localMedia) Write(path string, fields core.Fields, _ []core.Extra, _ core.Content) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	text := strings.TrimPrefix(string(data), "archive\n")
	_, rest, _ := strings.Cut(text, "\n")
	_, body, _ := strings.Cut(rest, "\n")
	header := ""
	if strings.HasPrefix(string(data), "archive\n") {
		header = "archive\n"
	}
	out := fmt.Sprintf("%s%s\n%s\n%s", header, fields["title"], fields["summary"], body)
	return os.WriteFile(path, []byte(out), 0o644)
}

func (localMedia) CheckInput(_, _ []string) error { return nil }

func (k localMedia) Verify(path string) (core.Verified, error) {
	_, err := k.Read(path)
	return core.Verified{}, err
}

func (localMedia) Describe(files []core.InputFile) ([]core.Described, error) {
	return []core.Described{{Key: "story", Fields: files[0].Fields}}, nil
}

func (localMedia) ArchiveFormat(path string) (core.ArchiveFormat, error) {
	if filepath.Ext(path) != ".draft" {
		return core.ArchiveFormat{}, nil
	}
	return core.ArchiveFormat{
		Extension: ".story", Review: "archived as a story", Progress: "archiving",
		Produce: func(from, to string, write func(string) error) error {
			data, err := os.ReadFile(from)
			if err != nil {
				return err
			}
			if err := os.WriteFile(to, append([]byte("archive\n"), data...), 0o644); err != nil {
				return err
			}
			return write(to)
		},
	}, nil
}

func (localMedia) Complete(item *core.Item, _ core.Folder, _ core.Settings) (core.Completion, error) {
	item.Fields["summary"] = core.Text("Filed locally")
	return core.Completion{}, nil
}

// The normal commands work for a kind with local metadata and an archive
// transformation, without a provider, sync target, or measurement method.
func TestLocalImportAndCopySync(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	kinds["local"] = localMedia{}
	t.Cleanup(func() { delete(kinds, "local") })
	for _, path := range []string{"archive", "device", "input"} {
		assert.NoError(t, os.Mkdir(path, 0o755))
	}
	assert.NoError(t, os.WriteFile("input/in.draft", []byte("Story\n\nChapter one\n"), 0o644))

	in := func(dir string, want int, args ...string) string {
		t.Helper()
		previous, err := os.Getwd()
		assert.NoError(t, err)
		defer func() { assert.NoError(t, os.Chdir(previous)) }()
		var stdout, stderr bytes.Buffer
		code := Run(append([]string{"-C", dir}, args...), os.Stdin, &stdout, &stderr)
		assert.Equal(t, want, code, "%s%s", stdout.String(), stderr.String())
		return stdout.String() + stderr.String()
	}
	in("archive", 0, "init", "local")
	assert.Contains(t, in("archive", 1, "import", "--metadata", "example", "../input"),
		"local has no external metadata source")
	assert.Contains(t, in("archive", 0, "import", "--keep-tags", "--dry-run", "../input"),
		"1 file will be archived as a story")
	assert.Contains(t, in("archive", 0, "import", "--keep-tags", "--yes", "../input"),
		"imported Story")

	in("device", 0, "init", "--from", "../archive")
	assert.Contains(t, in("device", 0, "sync", "--dry-run"), "Story: copy 1 file")
	in("device", 0, "sync", "--yes")
	path := "device/Story/Story.story"
	content, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Equal(t, "archive\nStory\nFiled locally\nChapter one\n", string(content))
	assert.Equal(t, "no changes\n", in("device", 0, "sync", "--yes"))

	// A hash-only legacy copy can record fingerprints without copying again.
	manifest := "device/.jeeves/manifest/1.toml"
	record, err := os.ReadFile(manifest)
	assert.NoError(t, err)
	var legacy []string
	for line := range strings.SplitSeq(string(record), "\n") {
		if !strings.Contains(line, "fingerprint = ") {
			legacy = append(legacy, line)
		}
	}
	assert.NoError(t, os.WriteFile(manifest, []byte(strings.Join(legacy, "\n")), 0o644))
	assert.Equal(t, "no changes\n", in("device", 0, "sync", "--yes"))
	backfilled, err := os.ReadFile(manifest)
	assert.NoError(t, err)
	assert.Equal(t, string(record), string(backfilled))

	assert.NoError(t, os.WriteFile("archive/Story/.jeeves/overrides.toml",
		[]byte("[item]\ntitle = 'New title'\n"), 0o644))
	in("device", 0, "sync", "--yes")
	content, err = os.ReadFile("device/New title/New title.story")
	assert.NoError(t, err)
	assert.Equal(t, "archive\nNew title\nFiled locally\nChapter one\n", string(content))
	assert.Equal(t, "no changes\n", in("device", 0, "sync", "--yes"))
}
