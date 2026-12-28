//go:build testhooks

package e2e

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

const (
	lockPath      = album + "/.jeeves/lock.toml"
	overridesPath = album + "/.jeeves/overrides.toml"
	configPath    = ".jeeves/library.toml"
)

func TestProcessExitCodes(t *testing.T) {
	t.Parallel()
	l := settled(t)
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"status"}, 0},
		{[]string{"fix", "--yes"}, 0},
		{[]string{"fix"}, 0}, // Nothing to approve.
		{[]string{"fix", "--dry-run", "--", "-x"}, 1},
	} {
		out := l.jeeves(c.args...)
		assert.Equal(t, c.code, out.code, "%v: %s", c.args, out.stderr)
	}
}
