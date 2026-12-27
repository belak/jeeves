package main

import (
	"fmt"
	"path/filepath"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) warn(message, path string) {
	fmt.Fprintf(a.stderr, "warning: %s: %s\n", message, core.Printable(path))
}

// find returns the library that holds the paths, and the items in them.
func (a *app) find(paths []string) (*core.Library, []string, error) {
	library, err := core.Open(paths[0], kinds)
	if err != nil {
		return nil, nil, err
	}
	found, err := library.Items(paths)
	if err != nil {
		return nil, nil, err
	}
	for _, path := range found.Unreadable {
		a.warn("left out, since it can't be read", path)
	}
	for _, path := range found.Unlocked {
		a.warn("left out, since its .jeeves folder has no lock.toml", path)
	}
	return library, found.Items, nil
}

// plan works out an item's changes, and warns about what it leaves alone.
func (a *app) plan(library *core.Library, item string) (*core.Plan, error) {
	plan, err := library.Plan(item)
	if err != nil {
		return nil, err
	}
	for _, name := range plan.Unmanaged {
		a.warn("not in the lockfile", filepath.Join(plan.Item, name))
	}
	return plan, nil
}
