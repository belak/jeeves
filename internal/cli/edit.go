package cli

import (
	"errors"
	"fmt"

	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) editCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("edit", parent), &options{}
	flags.review(o)
	flags.showAll(o)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves edit [FLAGS] [ITEM]",
		ShortHelp: "change an item's overrides in your editor",
		LongHelp:  "Opens the overrides in $VISUAL or $EDITOR, and then makes the files match them.",
	}, func() error {
		if len(o.args) > 1 {
			return errors.New("edit needs one item")
		}
		return o.orHere()
	}, a.edit)
}

func (a *app) edit(o options) (bool, error) {
	library, items, err := a.find(o.args)
	if err != nil {
		return false, err
	}
	// Saving would otherwise stop halfway, at the first file.
	if _, ok := library.Kind.(core.Writer); !ok && !o.dryRun {
		return false, errors.New(
			"this kind of library can't be written yet, only --dry-run")
	}
	item, err := only(o.args[0], items)
	if err == nil {
		item, err = a.settle(o, library, item)
	}
	if err != nil {
		return false, err
	}
	edit, err := library.Edit(item)
	if err != nil {
		return false, err
	}

	var plan *core.Plan
	edited, err := a.editText(edit.Text, func(saved []byte) (err error) {
		plan, err = edit.Plan(saved)
		return err
	})
	if err != nil || !edited {
		return false, err
	}
	if plan == nil {
		fmt.Fprintln(a.stdout, "no changes")
		a.discard()
		return true, nil
	}
	a.warnPlan(plan)
	// Overrides that change nothing else were seen in the editor.
	settled := len(plan.Changes) == 0
	if settled {
		fmt.Fprintln(a.stdout, "no changes to the files")
	} else {
		fmt.Fprintln(a.stdout, core.Render(
			library.Kind.Schema(), plan.Item, plan.Changes, plan.Unused, o.all))
		a.draw(plan)
		fmt.Fprint(a.stdout, a.previews.Rest())
	}
	if o.dryRun {
		a.sayKept(a.editor)
		return true, nil
	}

	agreed := true
	if !settled && !o.yes {
		agreed, err = a.approve("Make these changes?", false)
	}
	if err == nil && !agreed {
		a.sayKept(a.editor)
		return true, nil
	}
	if err == nil {
		item, err = library.Apply(plan)
	}
	if err != nil {
		a.report(err)
		var saved *core.SavedError
		if errors.As(err, &saved) {
			a.discard()
			return false, nil
		}
		return false, a.editor.kept()
	}
	a.discard()
	fmt.Fprintf(a.stdout, "edited %s\n", core.Escape(item))
	return true, nil
}
