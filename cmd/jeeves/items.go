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
	library, err := a.open(paths[0])
	if err != nil {
		return nil, nil, err
	}
	library.Progress = a.progress.show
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

// warnPlan warns about what a plan leaves as it is.
func (a *app) warnPlan(plan *core.Plan) {
	for _, warning := range plan.Warnings {
		a.warn(core.Escape(warning), plan.Item)
	}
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
			a.progress.clear()
			a.report(err)
			continue
		}
		done++
	}
	return done
}

// open returns the library that holds path, which can't be a synced one.
func (a *app) open(path string) (*core.Library, error) {
	library, err := core.Open(path, kinds)
	if err != nil {
		return nil, err
	}
	return library, library.Writable()
}
