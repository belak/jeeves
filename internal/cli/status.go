package cli

import (
	"fmt"

	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) statusCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("status", parent), &options{}
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves status [PATH...]",
		ShortHelp: "list the items that are out of date",
		LongHelp: "Lists the items in each PATH, or in the current folder, whose files don't match\n" +
			"their metadata and overrides. Nothing is changed.",
	}, o.orHere, a.status)
}

func (a *app) status(o options) (bool, error) {
	first, err := core.Open(o.args[0], kinds)
	if err != nil {
		return false, err
	}
	if first.Synced != nil {
		return a.statusSynced(first, o.args)
	}
	library, items, err := a.find(o.args)
	if err != nil {
		return false, err
	}
	outdated, failed := 0, 0
	next := 0
	a.planAll(library, items, func(plan *core.Plan, err error) {
		item := items[next]
		next++
		switch {
		case err != nil:
			a.report(err)
			failed++
		case len(plan.Changes) > 0:
			fmt.Fprintf(a.stdout, "%s: %s\n", core.Printable(item),
				core.Count(len(plan.Changes), "change"))
			outdated++
		}
	})
	summary := core.Count(len(items), "item")
	if outdated > 0 {
		summary += fmt.Sprintf(", %d out of date", outdated)
	}
	if failed > 0 {
		summary += ", " + core.Count(failed, "error")
	}
	fmt.Fprintln(a.stdout, summary)
	return failed == 0, nil
}
