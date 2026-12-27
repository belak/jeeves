// Command jeeves keeps folders of media matching their metadata.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/kinds/books"
	"github.com/belak/jeeves/internal/kinds/music"
)

var kinds = map[string]core.Kind{
	"books": books.Kind{},
	"music": music.Kind{},
}

const usage = `usage: jeeves [-C DIR] fix --dry-run [--all] [PATH...]

Shows the changes that would make files match their lockfile and overrides.
  -C DIR     run as if started in DIR
  --dry-run  stop after showing the changes
  --all      show every change, including IDs and sort names
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type options struct {
	dir    string
	dryRun bool
	all    bool
	paths  []string
}

func parse(args []string) (options, error) {
	var o options
	flags := func(name string) *flag.FlagSet {
		set := flag.NewFlagSet(name, flag.ContinueOnError)
		set.SetOutput(io.Discard)
		// An empty one is likely an unset variable.
		set.Func("C", "", func(dir string) error {
			if dir == "" {
				return errors.New("empty folder name")
			}
			o.dir = dir
			return nil
		})
		return set
	}
	global := flags("jeeves")
	if err := global.Parse(args); err != nil {
		return o, err
	}
	args = global.Args()
	if len(args) == 0 {
		return o, errors.New("no command given")
	}
	if args[0] != "fix" {
		return o, fmt.Errorf("unknown command: %s", args[0])
	}
	args = args[1:]

	// Everything after "--" is a path.
	var last []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, last = args[:i], args[i+1:]
	}
	fix := flags("fix")
	fix.BoolVar(&o.dryRun, "dry-run", false, "")
	fix.BoolVar(&o.all, "all", false, "")
	// The flag package stops at the first path, so parse again after each.
	for {
		if err := fix.Parse(args); err != nil {
			return o, err
		}
		if fix.NArg() == 0 {
			break
		}
		o.paths = append(o.paths, fix.Arg(0))
		args = fix.Args()[1:]
	}
	o.paths = append(o.paths, last...)
	// The same goes for paths, which would mean the current folder.
	if slices.Contains(o.paths, "") {
		return o, errors.New("empty path")
	}
	if len(o.paths) == 0 {
		o.paths = []string{"."}
	}
	return o, nil
}

func run(args []string, stdout, stderr io.Writer) int {
	o, err := parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, usage)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "error: %s\n%s", core.Printable(err.Error()), usage)
		return 2
	}
	ok, err := fix(o, stdout, stderr)
	if err != nil {
		report(stderr, err)
	}
	if err != nil || !ok {
		return 1
	}
	return 0
}

func report(stderr io.Writer, err error) {
	message, help := core.Describe(err)
	fmt.Fprintf(stderr, "error: %s\n", message)
	if help != "" {
		fmt.Fprintf(stderr, "help: %s\n", help)
	}
}

// fix returns whether every item went well. The errors of single items are
// reported here.
func fix(o options, stdout, stderr io.Writer) (bool, error) {
	if o.dir != "" {
		if err := os.Chdir(o.dir); err != nil {
			return false, err
		}
	}
	if !o.dryRun {
		return false, errors.New("fixing isn't implemented yet, only --dry-run")
	}
	library, err := core.Open(o.paths[0], kinds)
	if err != nil {
		return false, err
	}
	found, err := library.Items(o.paths)
	if err != nil {
		return false, err
	}
	warn := func(message, path string) {
		fmt.Fprintf(stderr, "warning: %s: %s\n", message, core.Printable(path))
	}
	for _, path := range found.Unreadable {
		warn("left out, since it can't be read", path)
	}
	for _, path := range found.Unlocked {
		warn("left out, since its .jeeves folder has no lock.toml", path)
	}

	ok := true
	var plans []*core.Plan
	for _, item := range found.Items {
		plan, err := library.Plan(item)
		if err != nil {
			report(stderr, err)
			ok = false
			continue
		}
		for _, name := range plan.Unmanaged {
			warn("not in the lockfile", filepath.Join(plan.Item, name))
		}
		if len(plan.Changes) > 0 {
			plans = append(plans, plan)
		}
	}

	total := 0
	for _, plan := range plans {
		total += len(plan.Changes)
		fmt.Fprintln(stdout, core.Render(
			library.Kind.Schema(), plan.Item, plan.Changes, o.all))
	}
	switch {
	case len(plans) == 0:
		fmt.Fprintln(stdout, "no changes")
	case len(plans) > 1:
		fmt.Fprintf(stdout, "%s to %s\n",
			core.Count(total, "change"), core.Count(len(plans), "item"))
	}
	return ok, nil
}
