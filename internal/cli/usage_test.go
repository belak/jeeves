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
		{"import", "a", "--yes", "--dry-run"},
		{"import", "--metadata=", "a"},
		{"import", "--metadata"},
		{"fix", "-yes"},
		{"nothing"},
		{"nothing", "--yes"},
	} {
		var stdout, stderr bytes.Buffer
		code := Run(args, nil, &stdout, &stderr)
		assert.Equal(t, 2, code, "%q: %s", args, stderr.String())
		assert.Equal(t, "", stdout.String(), "%q", args)
		assert.Contains(t, stderr.String(), "USAGE\n  jeeves", "%q", args)
	}
}

func TestHelp(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want []string
	}{
		{[]string{"--help"}, []string{"jeeves [-C DIR] COMMAND", "\n  import "}},
		{[]string{"fix", "-h"}, []string{"jeeves fix [FLAGS]", "--dry-run", "-C DIR"}},
		{[]string{"import", "a", "--help"}, []string{"--metadata ID", "--cover FILE"}},
	} {
		var stdout, stderr bytes.Buffer
		assert.Equal(t, 0, Run(c.args, nil, &stdout, &stderr))
		for _, want := range c.want {
			assert.Contains(t, stdout.String(), want)
		}
		assert.Equal(t, "", stderr.String())
	}
}

// Flags can be anywhere, and never take a path for their value.
func TestFlagsAndPathsInAnyOrder(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		args []string
		want options
	}{
		{[]string{"a", "--dry-run", "b"},
			options{dryRun: true, args: []string{"a", "b"}}},
		{[]string{"--dry-run", "0"}, options{dryRun: true, args: []string{"0"}}},
		{[]string{"--yes", "false"}, options{yes: true, args: []string{"false"}}},
		{[]string{"--yes=false", "a"}, options{args: []string{"a"}}},
		{[]string{"a", "--", "--yes", "--"},
			options{args: []string{"a", "--yes", "--"}}},
		{[]string{"-", "--all"}, options{all: true, args: []string{"-"}}},
		{[]string{"a", "--metadata", "x", "b"},
			options{metadata: "x", args: []string{"a", "b"}}},
		{[]string{"a", "--metadata=x=y"},
			options{metadata: "x=y", args: []string{"a"}}},
		{[]string{"--metadata", "--yes", "a"},
			options{metadata: "--yes", args: []string{"a"}}},
		{nil, options{args: []string{}}},
	} {
		var o options
		flags := newFlags("test", nil)
		flags.review(&o)
		flags.showAll(&o)
		flags.metadata(&o)
		assert.NoError(t, flags.Parse(c.args), "%q", c.args)
		o.args = flags.GetArgs()
		assert.Equal(t, c.want, o, "%q", c.args)
	}
}

func TestTheFolderCanComeLast(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"init", "music", "-C"}, {"init", "-C", "", "music"},
	} {
		dir := t.TempDir()
		for i, arg := range args {
			if arg == "" {
				args[i] = dir
			}
		}
		if args[len(args)-1] == "-C" {
			args = append(args, dir)
		}
		parsed := &app{}
		assert.NoError(t, parsed.rootCommand().Parse(args))
		assert.Equal(t, dir, parsed.dir)
	}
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
