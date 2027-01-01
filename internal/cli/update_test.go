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
	"github.com/belak/jeeves/internal/fetch"
)

// limitedMedia has a source that answers once.
type limitedMedia struct {
	localMedia
	asked *int
}

func (l limitedMedia) DefaultConfig() string {
	return strings.Replace(l.localMedia.DefaultConfig(), "local", "limited", 1)
}

func (limitedMedia) ParseID(text string) (string, error) { return text, nil }

func (limitedMedia) Identify([]core.InputFile) (string, bool) {
	return "", false
}

func (limitedMedia) SearchHelp() string { return "" }

func (limitedMedia) Search(
	[]core.InputFile, string, fetch.Cache,
) ([]core.Candidate, error) {
	return nil, fmt.Errorf("can't ask: %w", fetch.ErrDayLimit)
}

func (l limitedMedia) Fetch(id string, _ fetch.Cache) (core.Entry, error) {
	if *l.asked++; *l.asked > 1 {
		return core.Entry{}, fmt.Errorf("can't ask: %w", fetch.ErrDayLimit)
	}
	return core.Entry{ID: id, Fields: core.Fields{"title": core.Text("New")},
		Parts: []core.Part{{Key: "story"}}}, nil
}

func (limitedMedia) Assign(
	files []core.InputFile, _ []core.Part, _ fetch.Cache,
) ([]int, []string, error) {
	return make([]int, len(files)), nil, nil
}

// What was fetched before the limit is still applied, and nothing more is asked.
func TestUpdateStopsAtTheLimitOfADay(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Chdir(t.TempDir())
	asked := 0
	kinds["limited"] = limitedMedia{asked: &asked}
	t.Cleanup(func() { delete(kinds, "limited") })

	run := func(want int, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := Run(args, os.Stdin, &stdout, &stderr)
		assert.Equal(t, want, code, "%s%s", stdout.String(), stderr.String())
		return stdout.String() + stderr.String()
	}
	run(0, "init", "limited")
	for _, name := range []string{"A", "B", "C"} {
		input := filepath.Join(t.TempDir(), "input")
		assert.NoError(t, os.Mkdir(input, 0o755))
		assert.NoError(t, os.WriteFile(filepath.Join(input, "in.story"),
			[]byte(name+"\n\nChapter "+name+"\n"), 0o644))
		run(0, "import", "--keep-tags", "--yes", input)
		lock := filepath.Join(name, ".jeeves/lock.toml")
		text, err := os.ReadFile(lock)
		assert.NoError(t, err)
		text = bytes.Replace(text, []byte("'none'"), []byte("'limited:1'"), 1)
		assert.NoError(t, os.WriteFile(lock, text, 0o644))
		assert.NoError(t, os.Remove(filepath.Join(name, ".jeeves/overrides.toml")))
	}
	out := run(1, "update", "--yes")
	assert.Equal(t, 2, asked)
	assert.Contains(t, out, "error: can't ask: its limit for the day is "+
		"reached, which leaves 2 items unchecked\n")
	assert.Contains(t, out, "updated 1 item\n")
	_, err := os.Stat("New/New.story")
	assert.NoError(t, err)
}
