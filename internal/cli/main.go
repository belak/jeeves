// Package cli runs the Jeeves command line.
package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/peterbourgon/ff/v4"
	"github.com/peterbourgon/ff/v4/ffhelp"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/kinds/books"
	"github.com/belak/jeeves/internal/kinds/music"
)

var kinds = map[string]core.Kind{
	"books": books.Kind{},
	"music": music.Kind{},
}

// app is where a command reads and writes.
type app struct {
	stdin          *os.File
	stdout, stderr io.Writer
	lines          *bufio.Reader // of stdin, once something is asked
	editor         *editor       // holds text that isn't saved yet
	scratch        *scratch      // has copies of what is imported, if set
	progress       *progress
	previews       *core.Previews // nil if the terminal can't draw
	dir            string         // what -C names
}

// Run executes a CLI invocation and returns its exit code.
func Run(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	a := &app{stdin: stdin, stdout: stdout, stderr: stderr,
		progress: &progress{out: stderr}, previews: newPreviews(stdout)}
	root := a.rootCommand()
	err := root.Parse(args)
	if errors.Is(err, ff.ErrHelp) {
		fmt.Fprint(stdout, ffhelp.Command(root))
		return 0
	}
	if err != nil {
		err = usageError{err}
	} else {
		err = root.Run(context.Background())
	}
	var misused usageError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &misused):
		fmt.Fprintf(stderr, "error: %s\n\n%s",
			core.Printable(err.Error()), ffhelp.Command(root))
		return 2
	case !errors.Is(err, errReported):
		a.report(err)
	}
	return 1
}

func (a *app) report(err error) {
	message, help := core.Describe(err)
	fmt.Fprintf(a.stderr, "error: %s\n", message)
	if help != "" {
		fmt.Fprintf(a.stderr, "help: %s\n", help)
	}
}
