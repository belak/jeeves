package cli

// What the commands share: their flags, and how they are parsed and run.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/peterbourgon/ff/v4"
)

// usageError is a command line that makes no sense, which gets the help.
type usageError struct{ error }

// errReported is for a command that has reported what went wrong itself.
var errReported = errors.New("not every item went well")

var errNoFolder = errors.New("empty folder name")

// options are the values of every command's flags. Each command only has some.
type options struct {
	dryRun, yes bool
	all         bool
	keepTags    bool
	refresh     bool
	metadata    string
	cover       string
	to          string
	from        string
	// args is the kind for init, the input for import, the files for rm, and
	// otherwise the paths to look in.
	args []string
}

func (a *app) rootCommand() *ff.Command {
	flags := newFlags("jeeves", nil)
	flags.text(&a.dir, "C", "DIR", "run as if started in DIR", errNoFolder)
	root := flags.FlagSet
	return &ff.Command{
		Name:      "jeeves",
		Usage:     "jeeves [-C DIR] COMMAND [FLAGS] [ARGS]",
		ShortHelp: "keep folders of media matching their metadata",
		LongHelp:  "Run `jeeves COMMAND --help` for more about a command.",
		// Not the wrapper, since what follows the command is the command's.
		Flags: root,
		Subcommands: []*ff.Command{
			a.initCommand(root), a.importCommand(root), a.editCommand(root),
			a.statusCommand(root), a.fixCommand(root), a.updateCommand(root),
			a.rmCommand(root), a.syncCommand(root),
		},
		Exec: func(_ context.Context, args []string) error {
			if len(args) == 0 {
				return usageError{errors.New("no command given")}
			}
			return usageError{fmt.Errorf("unknown command: %s", args[0])}
		},
	}
}

// command fills in how a command runs. check refuses wrong arguments, and run
// returns whether every item went well, having reported what didn't.
func (a *app) command(
	flags flagSet, o *options, out *ff.Command,
	check func() error, run func(options) (bool, error),
) *ff.Command {
	out.Name, out.Flags = flags.GetName(), flags
	out.Exec = func(_ context.Context, args []string) error {
		o.args = args
		if o.dryRun && o.yes {
			return usageError{
				errors.New("--dry-run and --yes can't be used together")}
		}
		// Likely an unset variable, and it would mean the current folder.
		if slices.Contains(args, "") {
			return usageError{errors.New("empty path")}
		}
		if err := check(); err != nil {
			return usageError{err}
		}
		if a.dir != "" {
			if err := os.Chdir(a.dir); err != nil {
				return err
			}
		}
		ok, err := run(*o)
		if err == nil && !ok {
			return errReported
		}
		return err
	}
	return out
}

// orHere makes the current folder the path if none is given.
func (o *options) orHere() error {
	if len(o.args) == 0 {
		o.args = []string{"."}
	}
	return nil
}

// flagSet lets flags come after paths too, where ff stops at the first path.
type flagSet struct{ *ff.FlagSet }

func newFlags(name string, parent *ff.FlagSet) flagSet {
	return flagSet{ff.NewFlagSet(name).SetParent(parent)}
}

func (f flagSet) Parse(args []string) error {
	ordered, err := f.order(args)
	if err != nil {
		return err
	}
	return f.FlagSet.Parse(ordered)
}

// order puts the flags first, and the paths after "--". So ff can't take a path
// for the value of a flag without one, as in "--dry-run 0".
func (f flagSet) order(args []string) ([]string, error) {
	var flags, paths []string
	for len(args) > 0 {
		arg := args[0]
		args = args[1:]
		if arg == "--" {
			paths = append(paths, args...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			paths = append(paths, arg)
			continue
		}
		flags = append(flags, arg)
		name, value, given := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		if short, ok := strings.CutPrefix(name, "-"); ok {
			_, size := utf8.DecodeRuneInString(short)
			name, given = short[:size], len(arg) > 1+size
		} else if given && value == "" {
			// ff would take the next argument.
			return nil, fmt.Errorf("--%s: empty value", name)
		}
		found, ok := f.GetFlag(name)
		// Only those that take a value have a placeholder.
		if ok && found.GetPlaceholder() != "" && !given && len(args) > 0 {
			flags = append(flags, args[0])
			args = args[1:]
		}
	}
	return slices.Concat(flags, []string{"--"}, paths), nil
}

// text adds a flag that takes a value, which can't be empty, since that is
// likely an unset variable.
func (f flagSet) text(
	to *string, name, placeholder, usage string, empty error,
) {
	config := ff.FlagConfig{LongName: name, Placeholder: placeholder,
		Usage: usage, NoDefault: true, Value: &text{to, empty}}
	if r, size := utf8.DecodeRuneInString(name); size == len(name) {
		config.LongName, config.ShortName = "", r
	}
	if _, err := f.AddFlag(config); err != nil {
		panic(err)
	}
}

type text struct {
	to    *string
	empty error
}

func (t *text) String() string {
	if t.to == nil {
		return ""
	}
	return *t.to
}

func (t *text) Set(value string) error {
	if value == "" {
		return t.empty
	}
	*t.to = value
	return nil
}

// review adds the flags of a command that shows changes and asks.
func (f flagSet) review(o *options) {
	f.BoolVar(&o.dryRun, 0, "dry-run", "stop after showing the changes")
	f.BoolVar(&o.yes, 0, "yes", "make the changes without asking")
}

func (f flagSet) showAll(o *options) {
	f.BoolVar(&o.all, 0, "all",
		"show every change, including IDs and sort names")
}

func (f flagSet) metadata(o *options) {
	f.text(&o.metadata, "metadata", "ID",
		"the release, book, or series to use, as an ID or URL", errors.New("empty ID"))
}
