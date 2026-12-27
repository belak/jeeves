package cli

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestUsageErrors(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		nil,
		{"fix", "--yes", "--dry-run"},
		{"init"},
		{"init", "music", "books"},
		{"-x", "fix"},
		{"fix", "--dry-run", ""},
		{"fix", "--dry-run", "album", ""},
		{"fix", "--dry-run", "--", ""},
		{"-C", "", "fix", "--dry-run"},
		{"edit", "a", "b"},
		{"rm"},
		{"rm", ""},
		{"rm", "--all", "x"},
		{"update", "--metadata", "", "a"},
		{"edit", "--keep-tags"},
		{"import"},
		{"import", "a", "b"},
		{"import", ""},
		{"import", "--keep-tags", "--metadata", "release-id", "a"},
		{"import", "--metadata", "", "a"},
		{"import", "--yes", "--dry-run", "a"},
	} {
		var stdout, stderr bytes.Buffer
		code := Run(args, nil, &stdout, &stderr)
		assert.Equal(t, 2, code, "%q: %s", args, stderr.String())
		assert.Equal(t, "", stdout.String(), "%q", args)
		assert.Contains(t, stderr.String(), "usage: jeeves", "%q", args)
	}
}

func TestHelp(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 0, Run([]string{"fix", "-h"}, nil, &stdout, &stderr))
	assert.Contains(t, stdout.String(), "usage: jeeves")
	assert.Equal(t, "", stderr.String())
}

func TestMissingWorkingDirectory(t *testing.T) {
	t.Parallel()
	missing := filepath.Join(t.TempDir(), "nowhere")
	var stdout, stderr bytes.Buffer
	assert.Equal(t, 1, Run([]string{"-C", missing, "fix", "--dry-run"},
		nil, &stdout, &stderr))
	assert.Equal(t, "", stdout.String())
	assert.Contains(t, stderr.String(), "nowhere")
}
