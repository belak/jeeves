package cli

import (
	"fmt"
	"io"
	"sync"
)

// progress says on stderr what slow work is being done, a line for each step.
type progress struct {
	mu  sync.Mutex
	out io.Writer
}

// show prints a line. Files are worked on at the same time, so it can be
// called from several goroutines.
func (p *progress) show(message string) {
	p.during(func() { fmt.Fprintln(p.out, message) })
}

// during prints something between the lines.
func (p *progress) during(print func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	print()
}
