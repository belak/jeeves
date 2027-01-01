package cli

import (
	"errors"
	"fmt"

	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) fixCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("fix", parent), &options{}
	flags.review(o)
	flags.showAll(o)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves fix [FLAGS] [PATH...]",
		ShortHelp: "make files match their metadata and overrides",
		LongHelp:  "Covers the items in each PATH, or in the current folder.",
	}, o.orHere, a.fix)
}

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
	// Renames are finished first, one at a time, since they can move folders.
	var settled []string
	for _, item := range items {
		item, err := a.settle(o, library, item)
		if err != nil {
			a.report(err)
			ok = false
			continue
		}
		settled = append(settled, item)
	}
	a.planAll(library, settled, func(plan *core.Plan, err error) {
		switch {
		case err != nil:
			a.report(err)
			ok = false
		case len(plan.Changes) > 0:
			plans = append(plans, plan)
		}
	})

	total := 0
	for _, plan := range plans {
		total += len(plan.Changes)
		fmt.Fprintln(a.stdout, core.Render(
			library.Kind.Schema(), plan.Item, plan.Changes, plan.Unused, o.all))
		a.draw(plan)
	}
	fmt.Fprint(a.stdout, a.previews.Rest())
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

	done := a.apply(library, plans)
	fmt.Fprintf(a.stdout, "fixed %s\n", core.Count(done, "item"))
	return ok && done == len(plans), nil
}
