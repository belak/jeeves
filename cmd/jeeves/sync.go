package main

import (
	"fmt"

	"github.com/belak/jeeves/internal/core"
)

// planSync compares a synced library with where it is from, and reports what
// is wrong with single items.
func (a *app) planSync(
	library *core.Library, from string, exclusive bool, folders []string,
) (*core.Sync, func(), error) {
	library.Progress = a.progress.show
	unlock, err := library.LockSynced(exclusive)
	if err != nil {
		return nil, nil, err
	}
	plan, err := library.PlanSync(from, kinds)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	a.progress.clear()
	for _, warning := range plan.Warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", core.Escape(warning))
	}
	for _, err := range plan.ErrorsIn(folders) {
		a.report(err)
	}
	return plan, unlock, nil
}

func (a *app) sync(o options) (bool, error) {
	library, err := core.Open(".", kinds)
	if err != nil {
		return false, err
	}
	plan, unlock, err := a.planSync(library, o.from, !o.dryRun, nil)
	if err != nil {
		return false, err
	}
	defer unlock()
	if !o.dryRun {
		if err := plan.Ready(); err != nil {
			return false, err
		}
	}
	ok := len(plan.Errors) == 0
	review := plan.Review(o.all)
	fmt.Fprint(a.stdout, review)
	if review == "" {
		fmt.Fprintln(a.stdout, "no changes")
	}
	if o.dryRun {
		return ok, nil
	}
	if review != "" {
		removed, items := plan.Removals()
		if o.yes && 2*removed > items {
			return false, fmt.Errorf("%d of %d items would be removed, which "+
				"--yes doesn't allow, so run it without", removed, items)
		}
		if !o.yes {
			agreed, err := a.approve("\nMake these changes?", false)
			if err != nil || !agreed {
				return ok, err
			}
		}
	}
	synced, removed, err := plan.Run(func(err error) {
		a.progress.during(func() { a.report(err) })
		ok = false
	})
	a.progress.clear()
	if synced > 0 {
		fmt.Fprintf(a.stdout, "synced %s\n", core.Count(synced, "item"))
	}
	if removed > 0 {
		fmt.Fprintf(a.stdout, "removed %s\n", core.Count(removed, "item"))
	}
	return ok, err
}

func (a *app) statusSynced(
	library *core.Library, paths []string,
) (bool, error) {
	var folders []string
	for _, path := range paths {
		folder, err := library.Relative(path)
		if err != nil {
			return false, err
		}
		folders = append(folders, folder)
	}
	plan, unlock, err := a.planSync(library, "", false, folders)
	if err != nil {
		return false, err
	}
	defer unlock()
	lines, outdated, items := plan.Outdated(folders)
	summary := core.Count(items, "item")
	if outdated > 0 {
		summary += fmt.Sprintf(", %d out of date", outdated)
	}
	errs := len(plan.ErrorsIn(folders))
	if errs > 0 {
		summary += ", " + core.Count(errs, "error")
	}
	fmt.Fprintf(a.stdout, "%s%s\n", lines, summary)
	return errs == 0, nil
}
