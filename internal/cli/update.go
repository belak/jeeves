package cli

import (
	"errors"
	"fmt"

	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

func (a *app) updateCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("update", parent), &options{}
	flags.metadata(o)
	flags.review(o)
	flags.showAll(o)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves update [FLAGS] [PATH...]",
		ShortHelp: "fetch metadata again, and make files match it",
		LongHelp: "Covers the items in each PATH, or in the current folder. Overrides are kept.\n" +
			"--metadata switches one item to another release.",
	}, o.orHere, a.update)
}

func (a *app) update(o options) (bool, error) {
	library, items, err := a.find(o.args)
	if err != nil {
		return false, err
	}
	id := ""
	if o.metadata != "" {
		if _, err := only(o.args[0], items); err != nil || len(o.args) > 1 {
			return false, errors.New("--metadata needs one item")
		}
		source, err := library.Source()
		if err != nil {
			return false, err
		}
		if id, err = source.ParseID(o.metadata); err != nil {
			return false, err
		}
	}

	ok := true
	var plans []*core.Plan
fetching:
	for i, item := range items {
		item, err := a.settle(o, library, item)
		var update *core.Update
		if err == nil {
			update, err = library.Update(item, id)
		}
		var gone *core.NoEntryError
		switch {
		// What was fetched before still works.
		case errors.As(err, &gone) && id == "":
			a.warn(core.Escape(gone.Error()), item)
			continue
		case errors.Is(err, fetch.ErrDayLimit):
			// What was fetched so far can still be applied.
			a.report(fmt.Errorf("%w, which leaves %s unchecked",
				err, core.Count(len(items)-i, "item")))
			ok = false
			break fetching
		case err != nil:
			a.report(err)
			ok = false
			continue
		}
		for _, warning := range update.Warnings {
			a.warn(core.Escape(warning), item)
		}
		plan := update.Plan
		if plan == nil {
			continue
		}
		a.warnPlan(plan)
		a.warnLengths(update.Lengths)
		if len(plan.Changes) == 0 {
			fmt.Fprintf(a.stdout, "%s\n  only its lockfile\n",
				core.Printable(plan.Item))
		} else {
			fmt.Fprint(a.stdout, core.Render(
				library.Kind.Schema(), plan.Item, plan.Changes, plan.Unused,
				o.all))
		}
		fmt.Fprintln(a.stdout, core.RenderMasked(update.Masked))
		a.draw(plan)
		plans = append(plans, plan)
	}
	fmt.Fprint(a.stdout, a.previews.Rest())
	if len(plans) == 0 {
		fmt.Fprintln(a.stdout, "no changes")
		return ok, nil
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
	fmt.Fprintf(a.stdout, "updated %s\n", core.Count(done, "item"))
	return ok && done == len(plans), nil
}
