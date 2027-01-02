package cli

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/dustin/go-humanize"
	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

// keepTags is the answer to the search prompt that means --keep-tags.
const keepTags = "tags"

func (a *app) importCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("import", parent), &options{}
	flags.metadata(o)
	flags.BoolVar(&o.keepTags, 0, "keep-tags",
		"use no metadata source, and keep the files' tags as overrides")
	flags.BoolVar(&o.refresh, 0, "refresh",
		"ask for metadata again, instead of using what was fetched in the last day")
	flags.text(&o.cover, "cover", "FILE",
		"the JPEG or PNG to use as the cover", errors.New("empty file name"))
	flags.text(&o.to, "to", "ITEM",
		"the item to add the files to, such as a series", errNoFolder)
	flags.review(o)
	flags.showAll(o)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves import [FLAGS] INPUT",
		ShortHelp: "add a folder of files, or a book, to the library",
		LongHelp: "Copies the folder INPUT into the library that the current folder is in. INPUT\n" +
			"itself is never changed. It can also be a single book, whatever its name. New books of a series that is in the library are added\n" +
			"to it. Use --to for those that no metadata source has.",
	}, func() error {
		switch {
		case len(o.args) != 1:
			return errors.New("import needs one folder or book")
		case o.keepTags && o.metadata != "":
			return errors.New("--keep-tags and --metadata can't be used together")
		case o.keepTags && o.refresh:
			return errors.New("--keep-tags and --refresh can't be used together")
		case o.to != "" && o.metadata != "":
			return errors.New("--to and --metadata can't be used together")
		}
		return nil
	}, a.importItem)
}

func (a *app) importItem(o options) (bool, error) {
	library, err := a.open(".")
	if err != nil {
		return false, err
	}
	library.Progress = a.progress.show
	// Checked before anything else.
	var cover *core.Offer
	if o.cover != "" {
		editable := !o.dryRun && !o.yes && a.isTerminal()
		chooser, ok := library.Kind.(core.Chooser)
		if !ok {
			return false, fmt.Errorf("%s: this kind of library has no covers",
				core.Escape(o.cover))
		}
		cover, err = library.ReadChoice(chooser, o.cover, editable)
		if err != nil {
			return false, err
		}
	}
	var source core.Source
	id := ""
	if o.metadata != "" {
		source, err = library.Source()
		if err != nil {
			return false, err
		}
		if id, err = source.ParseID(o.metadata); err != nil {
			return false, err
		}
	}
	if _, ok := library.Kind.(core.Cleaner); ok {
		if err := a.makeScratch(); err != nil {
			return false, err
		}
		defer a.removeScratch()
		library.Scratch = a.scratch.dir
	}
	input, err := library.ReadInput(o.args[0])
	if err != nil {
		return false, err
	}
	input.Choose(cover)
	if o.to != "" {
		if err := a.addTo(o, library, input); err != nil {
			return false, err
		}
		id = input.EntryID()
		if id == "" && !o.keepTags {
			return false, fmt.Errorf("%s has no entry, so use --keep-tags too",
				core.Escape(o.to))
		}
	}

	keep := o.keepTags
	if !keep && source == nil {
		source, err = library.Source()
		if err != nil {
			return false, err
		}
	}
	if !keep && id == "" {
		var found bool
		if id, found = source.Identify(input.Files()); !found {
			if id, keep, err = a.choose(o, library, source, input); err != nil {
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
		if entry, err = source.Fetch(id, library.Responses(o.refresh)); err != nil {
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

// addTo finds the item that the user named, and makes the import add to it.
func (a *app) addTo(
	o options, library *core.Library, input *core.Input,
) error {
	found, err := library.Items([]string{o.to})
	if err != nil {
		return err
	}
	item, err := only(o.to, found.Items)
	if err != nil {
		return err
	}
	if item, err = a.settle(o, library, item); err != nil {
		return err
	}
	return library.AddTo(input, item)
}

// choose asks which entry the input is. It returns no ID if the user wants to
// keep the tags, or gives up.
func (a *app) choose(
	o options, library *core.Library, source core.Source, input *core.Input,
) (id string, keep bool, err error) {
	if o.yes || !a.isTerminal() {
		return "", false, errors.New("the files don't say what they are, " +
			"so use --metadata ID or --keep-tags")
	}
	fmt.Fprintln(a.stdout, "searching for a match")
	cache := library.Responses(o.refresh)
	found, err := source.Search(input.Files(), "", cache)
	for {
		if errors.Is(err, fetch.ErrDayLimit) {
			return "", false, err
		}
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
			found, err = source.Search(input.Files(), answer, cache)
		case number >= 1 && number <= len(found):
			return found[number-1].ID, false, nil
		case len(found) == 0:
			// Otherwise more likely a slip than an album called "12".
			found, err = source.Search(input.Files(), answer, cache)
		default:
			err = nil
		}
	}
}

// review shows what an import would do, and asks about it, again after each
// time that the user edits the overrides.
func (a *app) review(
	o options, library *core.Library, draft *core.Draft,
) (bool, error) {
	asking := !o.dryRun && !o.yes && a.isTerminal()
	for {
		plan, err := draft.Plan()
		var overridable *core.OverridableError
		switch {
		case errors.As(err, &overridable) && asking:
			a.report(err)
			if a.decide("Edit the overrides?", "[Y/n]", yes) == yes {
				if err := a.editDraft(draft); err != nil {
					return false, a.keepEdits(draft, err)
				}
				continue
			}
			if draft.Edited() {
				if err := a.hold(draft.Overrides); err != nil {
					return false, err
				}
				return false, a.editor.kept()
			}
			return false, nil
		case err != nil:
			return false, a.keepEdits(draft, err)
		}

		a.show(o, library, plan)
		if o.dryRun {
			return true, nil
		}
		changed, done, err := a.agree(o, draft, plan)
		if err != nil {
			return false, a.keepEdits(draft, err)
		}
		if changed {
			continue
		}
		if done {
			return true, nil
		}
		item, err := plan.Run()
		if err != nil {
			return false, a.keepEdits(draft, err)
		}
		a.discard()
		if plan.Adds {
			fmt.Fprintf(a.stdout, "added %s to %s\n",
				core.Count(plan.Files(), "file"), core.Escape(item))
		} else {
			fmt.Fprintf(a.stdout, "imported %s\n", core.Escape(item))
		}
		if plan.Saved > 0 {
			fmt.Fprintf(a.stdout, "saved %s\n",
				humanize.Bytes(uint64(plan.Saved)))
		}
		return true, nil
	}
}

// agree asks about an import that was shown. changed means that the overrides
// were edited, and done that the answer was no.
func (a *app) agree(
	o options, draft *core.Draft, plan *core.Import,
) (changed, done bool, err error) {
	if o.yes {
		return false, false, nil
	}
	if !a.isTerminal() {
		return false, false, errNoTerminal
	}
	for {
		switch a.decide("Import this?", "[Y/n/e]", yes) {
		case yes:
			return false, false, nil
		case no:
			fmt.Fprintln(a.stdout, "nothing was changed")
			if o.cover == "" && plan.AddsFiles() {
				fmt.Fprintln(a.stdout,
					"help: choose another cover with --cover FILE")
			}
			if draft.Edited() {
				if err := a.hold(draft.Overrides); err != nil {
					return false, false, err
				}
				a.sayKept(a.editor)
			}
			return false, true, nil
		}
		before := string(draft.Overrides)
		if err := a.editDraft(draft); err != nil {
			return false, false, err
		}
		// Otherwise the review still holds.
		if string(draft.Overrides) != before {
			return true, false, nil
		}
	}
}

// editDraft opens a new item's overrides in the editor. Once they were edited,
// the editor's file keeps them until the item is imported.
func (a *app) editDraft(draft *core.Draft) error {
	text, err := draft.EditorText()
	if err != nil {
		return err
	}
	changed := false
	edited, err := a.editText(text, func(saved []byte) (err error) {
		changed, err = draft.Edit(text, saved)
		return err
	})
	if err != nil {
		return err
	}
	if edited && !changed {
		fmt.Fprintln(a.stdout, "no changes to the overrides")
	}
	if draft.Edited() {
		return a.hold(draft.Overrides)
	}
	a.discard()
	return nil
}

// keepEdits saves the overrides that the user edited for an import which err
// stops.
func (a *app) keepEdits(draft *core.Draft, err error) error {
	// An editor that was refused has kept the newer text already.
	var kept *keptError
	if !draft.Edited() || errors.As(err, &kept) {
		return err
	}
	a.report(err)
	if err := a.hold(draft.Overrides); err != nil {
		return err
	}
	return a.editor.kept()
}

func (a *app) warnLengths(gaps []core.LengthGap) {
	for _, gap := range gaps {
		fmt.Fprintf(a.stderr, "warning: %s is %s long, but should be %s\n",
			core.Escape(string(gap.Key)),
			core.Clock(gap.File), core.Clock(gap.Entry))
	}
}

func (a *app) show(o options, library *core.Library, plan *core.Import) {
	warn := func(message string) {
		fmt.Fprintf(a.stderr, "warning: %s\n", core.Escape(message))
	}
	for _, warning := range plan.Warnings {
		warn(warning)
	}
	a.warnLengths(plan.Lengths)
	if len(plan.Absent) > 0 {
		keys := make([]string, len(plan.Absent))
		for i, key := range plan.Absent {
			keys[i] = string(key)
		}
		warn("no file for " + strings.Join(keys, ", "))
	}
	if plan.Adds {
		fmt.Fprintln(a.stdout, "adding to an item that exists")
	}
	if plan.Having != "" {
		fmt.Fprintf(a.stdout, "%s\n\n", plan.Having)
	}
	fmt.Fprintln(a.stdout, core.Render(
		library.Kind.Schema(), plan.Target, plan.Changes, plan.Unused, o.all))
	for _, transform := range plan.Transforms {
		files := transform.Files
		if len(files) == plan.Files() {
			fmt.Fprintf(a.stdout, "%s will be %s\n",
				core.Count(len(files), "file"), transform.Description)
			continue
		}
		// The others are kept as they are, so say which these are.
		fmt.Fprintf(a.stdout, "%d of %s will be %s:\n", len(files),
			core.Count(plan.Files(), "file"), transform.Description)
		for _, name := range files {
			fmt.Fprintf(a.stdout, "  %s\n", core.Printable(name))
		}
	}
	fmt.Fprint(a.stdout, a.previews.Import(plan), a.previews.Rest())
}
