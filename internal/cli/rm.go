package cli

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) rmCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("rm", parent), &options{}
	flags.review(o)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves rm [FLAGS] FILE...",
		ShortHelp: "remove files, with their metadata and overrides",
		LongHelp:  "Removes files of items from the disk and from the library.",
	}, func() error {
		if len(o.args) == 0 {
			return errors.New("rm needs files")
		}
		return nil
	}, a.rm)
}

func (a *app) rm(o options) (bool, error) {
	var library *core.Library
	names := map[string][]string{} // by item
	for _, path := range o.args {
		folder, name := filepath.Split(path)
		if folder == "" {
			folder = "."
		}
		if library == nil {
			var err error
			if library, err = a.open(folder); err != nil {
				return false, err
			}
		}
		item, found, err := library.ItemAt(folder)
		if err != nil {
			return false, err
		}
		info, err := os.Stat(path)
		if !found || name == "" || name == "." || name == ".." ||
			err == nil && info.IsDir() {
			return false, fmt.Errorf("%s: not a file of an item", path)
		}
		if !slices.Contains(names[item], name) {
			names[item] = append(names[item], name)
		}
	}

	items := slices.Sorted(maps.Keys(names))
	// A name can be another file's once interrupted renames are finished.
	renamed := false
	for _, item := range items {
		if o.dryRun {
			break
		}
		now, finished, err := library.Recover(item)
		if err != nil {
			return false, err
		}
		if finished {
			fmt.Fprintf(a.stdout, "finished interrupted renames: %s\n",
				core.Printable(now))
			renamed = true
		}
	}
	if renamed {
		return false, errors.New("nothing was removed, since the names may " +
			"have changed: check them, and run `jeeves rm` again")
	}
	var removals []*core.Removal
	for _, item := range items {
		removal, err := library.Removal(item, names[item])
		if err != nil {
			return false, err
		}
		removals = append(removals, removal)
	}
	for _, removal := range removals {
		fmt.Fprintln(a.stdout, core.Printable(removal.Item))
		for _, file := range removal.Files {
			gone := ""
			if file.Gone {
				gone = " (already gone)"
			}
			fmt.Fprintf(a.stdout, "  %s removed:\n    - %s%s\n",
				core.Escape(string(file.Key)), core.Escape(file.Name), gone)
		}
	}
	fmt.Fprintln(a.stdout)
	if o.dryRun {
		return true, nil
	}
	if !o.yes {
		agreed, err := a.approve("Remove these files?", false)
		if err != nil || !agreed {
			return true, err
		}
	}
	var deleted []string
	count := 0
	for _, removal := range removals {
		files, err := removal.Run()
		deleted = append(deleted, files...)
		if err != nil {
			for _, path := range deleted {
				fmt.Fprintf(a.stdout, "removed %s\n", core.Escape(path))
			}
			return false, err
		}
		count += len(removal.Files)
	}
	fmt.Fprintf(a.stdout, "removed %s\n", core.Count(count, "file"))
	return true, nil
}
