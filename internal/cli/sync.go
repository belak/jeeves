package cli

import (
	"errors"
	"fmt"

	"github.com/dustin/go-humanize"
	"github.com/peterbourgon/ff/v4"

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
	release := func() {
		plan.Close()
		unlock()
	}
	for _, warning := range plan.Warnings {
		fmt.Fprintf(a.stderr, "warning: %s\n", core.Escape(warning))
	}
	for _, err := range plan.ErrorsIn(folders) {
		a.report(err)
	}
	return plan, release, nil
}

func (a *app) syncCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("sync", parent), &options{}
	flags.text(&o.from, "from", "DIR",
		"the library to sync from, this time only", errNoFolder)
	flags.review(o)
	flags.showAll(o)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves sync [FLAGS]",
		ShortHelp: "update a synced library from the one it is from",
		LongHelp: "Fills the library in the current folder from the one that its library.toml names.\n" +
			"The other library is never changed.",
	}, func() error {
		if len(o.args) != 0 {
			return errors.New("sync takes no paths")
		}
		return nil
	}, a.sync)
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
	a.showSpace(plan)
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
	if synced > 0 {
		fmt.Fprintf(a.stdout, "synced %s\n", core.Count(synced, "item"))
	}
	if removed > 0 {
		fmt.Fprintf(a.stdout, "removed %s\n", core.Count(removed, "item"))
	}
	return ok, err
}

// showSpace says how much room the changes need, and warns if there isn't.
func (a *app) showSpace(plan *core.Sync) {
	needed, free, known := plan.Space()
	if !known || needed <= 0 {
		return
	}
	fmt.Fprintf(a.stdout, "needs about %s of space, %s free\n",
		humanize.Bytes(uint64(needed)), humanize.Bytes(uint64(max(free, 0))))
	if needed > free {
		fmt.Fprintln(a.stderr, "warning: the disk may not have room for this")
	}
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
