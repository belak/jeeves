package main

import (
	"errors"
	"fmt"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) fix(o options) (bool, error) {
	library, items, err := a.find(o.args)
	if err != nil {
		return false, err
	}
	if _, ok := library.Kind.(core.Writer); !ok && !o.dryRun {
		return false, errors.New(
			"this kind of library can't be written yet, only --dry-run")
	}

	ok := true
	var plans []*core.Plan
	for _, item := range items {
		var finished bool
		var err error
		if !o.dryRun {
			item, finished, err = library.Recover(item)
		}
		if err == nil && finished {
			fmt.Fprintf(a.stdout, "finished interrupted renames: %s\n",
				core.Printable(item))
		}
		var plan *core.Plan
		if err == nil {
			plan, err = a.plan(library, item)
		}
		if err != nil {
			a.report(err)
			ok = false
			continue
		}
		if len(plan.Changes) > 0 {
			plans = append(plans, plan)
		}
	}

	total := 0
	for _, plan := range plans {
		total += len(plan.Changes)
		fmt.Fprintln(a.stdout, core.Render(
			library.Kind.Schema(), plan.Item, plan.Changes, o.all))
	}
	switch {
	case len(plans) == 0:
		fmt.Fprintln(a.stdout, "no changes")
		return ok, nil
	case len(plans) > 1:
		fmt.Fprintf(a.stdout, "%s to %s\n",
			core.Count(total, "change"), core.Count(len(plans), "item"))
	}
	if o.dryRun {
		return ok, nil
	}
	if !o.yes {
		agreed, err := a.approve("Make these changes?", false)
		if err != nil || !agreed {
			return ok, err
		}
	}

	done := 0
	for _, plan := range plans {
		if _, err := library.Apply(plan); err != nil {
			a.report(err)
			continue
		}
		done++
	}
	fmt.Fprintf(a.stdout, "fixed %s\n", core.Count(done, "item"))
	return ok && done == len(plans), nil
}
