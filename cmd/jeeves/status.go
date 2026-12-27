package main

import (
	"fmt"

	"github.com/belak/jeeves/internal/core"
)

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
