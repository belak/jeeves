//go:build testhooks

package e2e

import (
	"os"
	"path/filepath"
	"strings"
)

// taglib runs Python's TagLib on a file.
func (l library) taglib(command, path string, args ...string) []string {
	l.t.Helper()
	script := []string{"-I", filepath.Join(scripts, "taglib.py"), command, l.path(path)}
	out := run(l.t, "python3", append(script, args...)...)
	if out == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(out, "\n"), "\n")
}

func (l library) setTags(path string, tags []tag) {
	l.t.Helper()
	var pairs []string
	for _, tag := range tags {
		pairs = append(pairs, tag.name+"="+tag.value)
	}
	l.taglib("set", path, pairs...)
}

// jeevesEnv runs a command with more in its environment.
func (l library) jeevesEnv(env []string, args ...string) (string, error) {
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}
