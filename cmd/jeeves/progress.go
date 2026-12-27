package main

import (
	"fmt"
	"io"
	"os"
	"sync"

	"golang.org/x/term"
)

// progress is one line of stderr about slow work, which is only shown in a
// terminal.
type progress struct {
	mu    sync.Mutex
	out   io.Writer
	width func() int // nil if nothing is shown
	shown bool
}

func newProgress(out io.Writer) *progress {
	p := &progress{out: out}
	if file, ok := out.(*os.File); ok && term.IsTerminal(int(file.Fd())) {
		p.width = func() int {
			width, _, err := term.GetSize(int(file.Fd()))
			if err != nil || width <= 0 {
				return 80
			}
			return width
		}
	}
	return p
}

// show replaces the line. A longer one than the terminal would leave traces.
func (p *progress) show(message string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.width == nil {
		return
	}
	line := []rune(message)
	line = line[:min(len(line), p.width()-1)]
	fmt.Fprintf(p.out, "\r\x1b[K%s", string(line))
	p.shown = true
}

// clear removes the line, before anything else is printed.
func (p *progress) clear() {
	p.during(func() {})
}

// during prints something while the line is gone.
func (p *progress) during(print func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.shown {
		fmt.Fprint(p.out, "\r\x1b[K")
		p.shown = false
	}
	print()
}
