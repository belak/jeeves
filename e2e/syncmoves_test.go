//go:build testhooks

package e2e

// What the sync tests of the core package leave: real audio, and the command
// line.

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"testing"
)

// rename gives an album another name in the archive.
func (s synced) rename(folder, old, name string) {
	s.t.Helper()
	s.src.edit("src/"+folder+"/.jeeves/lock.toml",
		"album = \""+old+"\"", "album = \""+name+"\"", 1)
}

// swap swaps the names of two albums.
func (s synced) swap(a, b string) {
	s.t.Helper()
	s.rename(a, a, "swapping")
	s.rename(b, b, a)
	s.rename(a, "swapping", b)
}

// sameTitle gives the only tracks of albums the same title, so that their
// files have the same names.
func sameTitle(src library, folders ...string) {
	for _, folder := range folders {
		src.write("src/"+folder+"/.jeeves/overrides.toml",
			"[file.\"1-01\"]\ntitle = \"Same\"\n")
	}
}

// run runs a command with something set in the environment.
func (l library) run(t *testing.T, env string, args ...string) output {
	t.Helper()
	cmd := jeevesCommand(args...)
	cmd.Dir = l.root
	cmd.Env = append(os.Environ(), env)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}
