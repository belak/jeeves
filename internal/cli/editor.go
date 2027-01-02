package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sync/atomic"
	"syscall"

	"github.com/belak/jeeves/internal/core"
)

// editor is the file that holds what the user types, until it is saved or they
// are told where it is. Until then, SIGINT and SIGTERM say where that is, or
// are left to the editor while it runs.
type editor struct {
	dir     string
	running atomic.Bool
	signals chan os.Signal
	done    chan struct{}
}

// hold puts the text in the editor's file, which is made if there is none.
func (a *app) hold(text []byte) error {
	if a.editor == nil {
		dir, err := os.MkdirTemp("", "jeeves-*")
		if err != nil {
			return err
		}
		a.editor = &editor{dir: dir}
		a.watch(a.editor)
	}
	return a.editor.write(text)
}

func (a *app) watch(e *editor) {
	e.signals, e.done = make(chan os.Signal, 1), make(chan struct{})
	// Not Ignore, which the editor would inherit.
	signal.Notify(e.signals, syscall.SIGINT, syscall.SIGTERM)
	scratch := a.scratch
	if scratch != nil {
		scratch.editing.Store(true)
	}
	go func() {
		for {
			select {
			case <-e.done:
				return
			case got := <-e.signals:
				if e.running.Load() {
					continue
				}
				fmt.Fprintln(a.stdout)
				a.sayKept(e)
				if scratch != nil {
					_ = os.RemoveAll(scratch.dir)
				}
				// Like a kill, which everything recovers from.
				number, _ := got.(syscall.Signal)
				os.Exit(128 + int(number))
			}
		}
	}()
}

// release leaves the file where it is, once the user was told.
func (a *app) release() {
	if a.editor != nil {
		signal.Stop(a.editor.signals)
		close(a.editor.done)
		a.editor = nil
		if a.scratch != nil {
			a.scratch.editing.Store(false)
		}
	}
}

// discard removes the file, as best it can.
func (a *app) discard() {
	if e := a.editor; e != nil {
		a.release()
		_ = os.RemoveAll(e.dir)
	}
}

func (e *editor) path() string { return filepath.Join(e.dir, "overrides.toml") }

func (e *editor) write(text []byte) error {
	return os.WriteFile(e.path(), text, 0o600)
}

func (e *editor) kept() error { return &keptError{e.path()} }

// keptError says where the text is that wasn't saved.
type keptError struct{ path string }

func (e *keptError) Error() string { return "not saved, but kept in " + e.path }

func (a *app) sayKept(e *editor) {
	fmt.Fprintf(a.stdout, "your edit is kept in %s\n",
		core.Printable(e.path()))
}

// runEditor opens the file in the user's editor.
func (a *app) runEditor(e *editor) error {
	name := os.Getenv("VISUAL")
	if name == "" {
		name = os.Getenv("EDITOR")
	}
	if name == "" {
		name = "vi"
	}
	// The variable can hold arguments too, as in "code --wait".
	cmd := exec.Command("sh", "-c", name+` "$@"`, name, e.path())
	cmd.Stdin, cmd.Stdout, cmd.Stderr = a.stdin, a.stdout, a.stderr
	e.running.Store(true)
	defer e.running.Store(false)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("the editor failed: %s: %w", name, err)
	}
	return nil
}

// editText lets the user edit text until take accepts it or they give up. It
// returns false if the editor failed. The file then has the text until it is
// discarded.
func (a *app) editText(
	text []byte, take func(saved []byte) error,
) (bool, error) {
	if err := a.hold(text); err != nil {
		return false, err
	}
	e := a.editor
	refused := false
	for {
		failed := a.runEditor(e)
		saved, err := os.ReadFile(e.path())
		if err != nil {
			// A deleted file is written again, with what it was opened with.
			if errors.Is(err, fs.ErrNotExist) {
				err = errors.Join(
					errors.New("the editor removed the file"), e.write(text))
			}
			a.report(err)
			return false, e.kept()
		}
		if failed != nil {
			a.report(failed)
			if refused {
				return false, e.kept()
			}
			// Nothing to lose, unless it saved something first.
			if string(saved) == string(text) {
				a.discard()
			} else {
				a.sayKept(e)
				a.release()
			}
			return false, nil
		}
		if err = take(saved); err == nil {
			return true, nil
		}
		a.report(err)
		if !a.isTerminal() || a.decide("Edit it again?", "[Y/n]", yes) != yes {
			return false, e.kept()
		}
		text, refused = saved, true
	}
}
