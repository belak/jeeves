//go:build testhooks

package e2e

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// withoutMD5 removes the audio MD5 from a FLAC's header, as some encoders
// leave it out.
func (l library) withoutMD5(path string) {
	l.t.Helper()
	flac := []byte(l.read(path))
	// STREAMINFO's MD5 follows the marker, the block header, and 18 bytes.
	copy(flac[4+4+18:], make([]byte, 16))
	l.write(path, string(flac))
}

func (l library) md5(path string) string {
	l.t.Helper()
	return strings.TrimSpace(run(l.t, "metaflac", "--show-md5sum", l.path(path)))
}

// script makes a folder with a flac that runs these shell commands.
func script(t *testing.T, commands string) string {
	t.Helper()
	return fake(t, "flac", commands)
}

// fake makes a folder with a program of this name, which runs these shell
// commands.
func fake(t *testing.T, program, commands string) string {
	t.Helper()
	folder := t.TempDir()
	assert.NoError(t, os.WriteFile(filepath.Join(folder, program),
		[]byte("#!/bin/sh\n"+commands+"\n"), 0o755))
	return folder
}

func TestASignalWhileHashingLeavesNoTemporaryFile(t *testing.T) {
	t.Parallel()
	real, err := exec.LookPath("flac")
	assert.NoError(t, err)
	sleep, err := exec.LookPath("sleep")
	assert.NoError(t, err)
	for signal := range signals {
		// The second flac stops jeeves, which started it.
		path := script(t, fmt.Sprintf(`case "$*" in *--decode*) exec %s "$@";; `+
			`esac; kill -%d "$PPID"; exec %s 1`, real, int(signal), sleep))
		l := settled(t)
		l.withoutMD5(first)
		folder := t.TempDir()
		out, err := l.jeevesEnv(
			[]string{"PATH=" + path, "TMPDIR=" + folder}, "status")
		assert.Error(t, err, "%s", out)
		// TagLib also keeps a cache there.
		left, err := filepath.Glob(filepath.Join(folder, "jeeves-*"))
		assert.NoError(t, err)
		assert.Equal(t, 0, len(left), "%s", signal)
	}
}
