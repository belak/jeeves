package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

// keepTags is the answer to the search prompt that means --keep-tags.
const keepTags = "tags"

func (a *app) importItem(o options) (bool, error) {
	library, err := core.Open(".", kinds)
	if err != nil {
		return false, err
	}
	source, err := library.Source()
	if err != nil {
		return false, err
	}
	id := ""
	if o.metadata != "" {
		if id, err = source.ParseID(o.metadata); err != nil {
			return false, err
		}
	}
	input, err := library.ReadInput(o.args[0])
	if err != nil {
		return false, err
	}

	keep := o.keepTags
	if !keep && id == "" {
		var found bool
		if id, found = source.Identify(input.Files()); !found {
			if id, keep, err = a.choose(o, source, input); err != nil {
				return false, err
			}
		}
	}
	var draft *core.Draft
	switch {
	case keep:
		draft, err = library.Unmatched(input)
	case id == "":
		fmt.Fprintln(a.stdout, "nothing was imported")
		return true, nil
	default:
		var entry core.Entry
		if entry, err = source.Fetch(id); err != nil {
			return false, err
		}
		fmt.Fprintf(a.stdout, "%s\n%s\n\n",
			core.Escape(entry.ID), core.Escape(entry.Description))
		draft, err = library.Match(input, entry)
	}
	if err != nil {
		return false, err
	}
	return a.review(o, library, draft)
}

// choose asks which entry the input is. It returns no ID if the user wants to
// keep the tags, or gives up.
func (a *app) choose(
	o options, source core.Source, input *core.Input,
) (id string, keep bool, err error) {
	if o.yes || !a.isTerminal() {
		return "", false, errors.New("the files don't say what they are, " +
			"so use --metadata ID or --keep-tags")
	}
	fmt.Fprintln(a.stdout, "searching for a match")
	found, err := source.Search(input.Files(), "")
	for {
		if err != nil {
			a.report(err)
			found = nil
		}
		if len(found) == 0 {
			fmt.Fprintln(a.stdout, "found nothing")
		}
		for i, candidate := range found {
			fmt.Fprintf(a.stdout, "  %d. %s\n",
				i+1, core.Escape(candidate.Description))
		}
		fmt.Fprintf(a.stdout, "Enter a number, %s, \"%s\" to keep the files' "+
			"tags, or nothing to stop.\n> ", source.SearchHelp(), keepTags)
		answer, ok := a.readLine()
		if !ok || answer == "" {
			return "", false, nil
		}
		if strings.EqualFold(answer, keepTags) {
			return "", true, nil
		}
		if id, err := source.ParseID(answer); err == nil {
			return id, false, nil
		}
		number, notNumber := strconv.Atoi(answer)
		switch {
		case notNumber != nil:
			found, err = source.Search(input.Files(), answer)
		case number >= 1 && number <= len(found):
			return found[number-1].ID, false, nil
		case len(found) == 0:
			// Otherwise more likely a slip than an album called "12".
			found, err = source.Search(input.Files(), answer)
		default:
			err = nil
		}
	}
}

// review shows what an import would do, and does it if that is approved.
func (a *app) review(
	o options, library *core.Library, draft *core.Draft,
) (bool, error) {
	plan, err := draft.Plan()
	if err != nil {
		return false, err
	}
	a.show(o, library, plan)
	if o.dryRun {
		return true, nil
	}
	if !o.yes {
		agreed, err := a.approve("Import this?", true)
		if err != nil || !agreed {
			return true, err
		}
	}
	item, err := plan.Run()
	if err != nil {
		return false, err
	}
	fmt.Fprintf(a.stdout, "imported %s\n", core.Escape(item))
	return true, nil
}

func (a *app) show(o options, library *core.Library, plan *core.Import) {
	warn := func(message string) {
		fmt.Fprintf(a.stderr, "warning: %s\n", core.Escape(message))
	}
	for _, warning := range plan.Warnings {
		warn(warning)
	}
	for _, gap := range plan.Lengths {
		warn(fmt.Sprintf("%s is %s long, but should be %s",
			gap.Key, core.Clock(gap.File), core.Clock(gap.Entry)))
	}
	if len(plan.Absent) > 0 {
		keys := make([]string, len(plan.Absent))
		for i, key := range plan.Absent {
			keys[i] = string(key)
		}
		warn("no file for " + strings.Join(keys, ", "))
	}
	fmt.Fprintln(a.stdout, core.Render(
		library.Kind.Schema(), plan.Target, plan.Changes, o.all))
}
