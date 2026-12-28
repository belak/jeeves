package core

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// patience is how long a run that changes an item waits for others to finish
// reading it.
const patience = 5 * time.Second

// guard keeps other runs away from an item until it is closed. It is a lock on
// the .jeeves folder, so it holds when the item moves and leaves nothing
// behind.
type guard struct{ folder *os.File }

// Close also unlocks, since a program that is just being started has a copy of
// the open folder, which would hold the lock for a moment longer.
func (g guard) Close() {
	_ = unix.Flock(int(g.folder.Fd()), unix.LOCK_UN)
	_ = g.folder.Close()
}

func openGuard(item string) (guard, error) {
	path := filepath.Join(item, dir)
	folder, err := os.Open(path)
	if err != nil {
		return guard{}, invalid(path, err)
	}
	return guard{folder}, nil
}

// lock returns false if another run has a lock that conflicts. Not every
// filesystem has locks.
func (g guard) lock(how int) (bool, error) {
	err := refusedByFAT(g.folder.Name(),
		unix.Flock(int(g.folder.Fd()), how|unix.LOCK_NB))
	switch {
	case err == nil || unsupported(err):
		return true, nil
	case errors.Is(err, unix.EWOULDBLOCK):
		return false, nil
	}
	return false, invalid(g.folder.Name(), err)
}

func working(item string) error {
	return invalid(item, errors.New("another run of jeeves is working on it"))
}

// shareItem keeps away runs that would change the item, for one that reads it.
func shareItem(item string) (guard, error) {
	g, err := openGuard(item)
	if err != nil {
		return guard{}, err
	}
	free, err := g.lock(unix.LOCK_SH)
	if err == nil && !free {
		err = working(item)
	}
	if err != nil {
		g.Close()
		return guard{}, err
	}
	return g, nil
}

// takeItem gets the item alone, to change it. It waits a little for runs that
// only read it.
func takeItem(item string) (guard, error) {
	// A link could lead to another item's folder, or another disk.
	info, err := os.Lstat(filepath.Join(item, dir))
	if err == nil && !info.IsDir() {
		err = errors.New(".jeeves isn't a folder")
	}
	if err != nil {
		return guard{}, invalid(item, err)
	}
	g, err := openGuard(item)
	if err != nil {
		return guard{}, err
	}
	if err := g.waitAlone(item, patience); err != nil {
		g.Close()
		return guard{}, err
	}
	return g, nil
}

func (g guard) waitAlone(item string, timeout time.Duration) error {
	for start := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		alone, err := g.lock(unix.LOCK_EX)
		if err != nil || alone {
			return err
		}
		// Sharing only works while nobody holds it alone.
		shared, err := g.lock(unix.LOCK_SH)
		if err != nil {
			return err
		}
		if !shared {
			return working(item)
		}
		if err := unix.Flock(int(g.folder.Fd()), unix.LOCK_UN); err != nil {
			return invalid(item, err)
		}
		if time.Since(start) >= timeout {
			return invalid(item, errors.New("another run of jeeves is still "+
				"reading it, so try again when that is done"))
		}
	}
}
