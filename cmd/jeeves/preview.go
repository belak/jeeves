package main

import (
	"fmt"
	"io"
	"os"

	"golang.org/x/term"

	"github.com/belak/jeeves/internal/core"
)

// newPreviews returns nil unless stdout is a terminal that draws images sent
// with the Kitty graphics protocol. This only goes by TERM, since programs
// started from such a terminal inherit its other variables.
func newPreviews(stdout io.Writer) *core.Previews {
	file, ok := stdout.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return nil
	}
	switch os.Getenv("TERM") {
	case "xterm-ghostty", "xterm-kitty":
	default:
		return nil
	}
	// These can be set up to keep the outer terminal's TERM.
	for _, name := range []string{"TMUX", "STY", "ZELLIJ"} {
		if os.Getenv(name) != "" {
			return nil
		}
	}
	columns, rows, err := term.GetSize(int(file.Fd()))
	if err != nil || columns <= 0 || rows <= 0 {
		columns, rows = 80, 24
	}
	return &core.Previews{Rows: rows, Columns: columns}
}

// draw draws the new images of a plan below its review.
func (a *app) draw(plan *core.Plan) {
	a.progress.clear()
	fmt.Fprint(a.stdout, a.previews.Plan(plan))
}
