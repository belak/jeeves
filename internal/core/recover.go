package core

import "path/filepath"

// Recover finishes what an interrupted run left behind in an item. It returns
// the item's path afterwards, and whether there were renames to finish.
func (l *Library) Recover(item string) (string, bool, error) {
	folder := filepath.Join(l.Root, item)
	left := func() (renaming, adding, staged bool, err error) {
		renaming, err = exists(pendingPath(folder))
		if err == nil {
			adding, err = exists(nextPath(folder))
		}
		if err == nil {
			staged, err = exists(stagingDir(folder))
		}
		if err != nil {
			err = invalid(folder, err)
		}
		return renaming, adding, staged, err
	}
	renaming, adding, staged, err := left()
	if err != nil || !renaming && !adding && !staged {
		return item, false, err
	}
	g, err := takeItem(folder)
	if err != nil {
		return item, false, err
	}
	defer g.Close()
	// Another run may have finished before letting go of the item.
	if renaming, adding, _, err = left(); err != nil {
		return item, false, err
	}
	if adding {
		if err := l.finishAdding(item); err != nil {
			return item, false, err
		}
	}
	if renaming {
		renames, err := readPending(l.Root, item, l.Kind.Schema())
		if err != nil {
			return item, false, err
		}
		if err := createStaging(folder); err != nil {
			return item, false, err
		}
		if item, err = renames.finish(l.Root, item, l.Kind.Schema()); err != nil {
			return item, false, err
		}
	}
	return item, renaming, clearStaging(filepath.Join(l.Root, item))
}
