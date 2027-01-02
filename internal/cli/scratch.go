package cli

import (
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
)

// scratch is a folder for clean copies of an input. They can be large, and the
// review waits for the user, so SIGINT and SIGTERM remove it too.
type scratch struct {
	dir     string
	signals chan os.Signal
	done    chan struct{}
	// editing leaves the signals to the editor's watch, which removes it.
	editing atomic.Bool
}

func (a *app) makeScratch() error {
	dir, err := os.MkdirTemp("", "jeeves-import-*")
	if err != nil {
		return err
	}
	s := &scratch{dir: dir,
		signals: make(chan os.Signal, 1), done: make(chan struct{})}
	a.scratch = s
	signal.Notify(s.signals, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		for {
			select {
			case <-s.done:
				return
			case got := <-s.signals:
				if s.editing.Load() {
					continue
				}
				_ = os.RemoveAll(s.dir)
				number, _ := got.(syscall.Signal)
				os.Exit(128 + int(number))
			}
		}
	}()
	return nil
}

func (a *app) removeScratch() {
	signal.Stop(a.scratch.signals)
	close(a.scratch.done)
	_ = os.RemoveAll(a.scratch.dir)
	a.scratch = nil
}
