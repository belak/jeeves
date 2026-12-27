package music

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// runProgram runs a program on stdin, and gives what it prints to read, if
// that is set. An error names the program.
func runProgram(
	stdin io.Reader, read func(io.Reader) error, name string, args ...string,
) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = stdin
	return run(cmd, read)
}

// run is runProgram for a command that needs more set up.
func run(cmd *exec.Cmd, read func(io.Reader) error) error {
	name := cmd.Args[0]
	// A caller that reads stderr itself gives a buffer for it.
	stderr, ok := cmd.Stderr.(*bytes.Buffer)
	if !ok {
		stderr = &bytes.Buffer{}
		cmd.Stderr = stderr
	}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		return fmt.Errorf("can't run %s: %w", name, err)
	}
	var readErr error
	if read != nil {
		readErr = read(out)
	}
	// It has to get rid of everything to exit.
	_, drainErr := io.Copy(io.Discard, out)
	if err := cmd.Wait(); err != nil {
		var exit *exec.ExitError
		switch {
		case !errors.As(err, &exit):
			return fmt.Errorf("running %s: %w", name, err)
		case !exit.Exited():
			return fmt.Errorf("%s was stopped: %w", name, err)
		}
		return fmt.Errorf("%s failed: %w: %s",
			name, err, strings.TrimSpace(stderr.String()))
	}
	return errors.Join(readErr, drainErr)
}
