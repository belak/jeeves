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
	a.warnUnmanaged(plan)
	return plan, nil
}

// warnUnmanaged warns about the media that a plan leaves alone.
func (a *app) warnUnmanaged(plan *core.Plan) {
	for _, name := range plan.Unmanaged {
		a.warn("not in the lockfile", filepath.Join(plan.Item, name))
	}
}

// only returns the one item that a path names.
func only(path string, items []string) (string, error) {
	if len(items) != 1 {
		return "", fmt.Errorf("%s: holds %s, so name one", path,
			core.Count(len(items), "item"))
	}
	return items[0], nil
}

// settle finishes what an interrupted run left in an item, and returns where it
// then is. A dry run changes nothing.
func (a *app) settle(
	o options, library *core.Library, item string,
) (string, error) {
	if o.dryRun {
		return item, nil
	}
	item, finished, err := library.Recover(item)
	if err == nil && finished {
		fmt.Fprintf(a.stdout, "finished interrupted renames: %s\n",
			core.Printable(item))
	}
	return item, err
}

// apply makes the changes of each plan, and returns how many went well.
func (a *app) apply(library *core.Library, plans []*core.Plan) int {
	done := 0
	for _, plan := range plans {
		if _, err := library.Apply(plan); err != nil {
			a.report(err)
			continue
		}
		done++
	}
	return done
}
