package cli

import (
	"errors"
	"fmt"

	"github.com/peterbourgon/ff/v4"

	"github.com/belak/jeeves/internal/core"
)

func (a *app) initCommand(parent *ff.FlagSet) *ff.Command {
	flags, o := newFlags("init", parent), &options{}
	flags.text(&o.from, "from", "DIR",
		"sync this library from the one in DIR", errNoFolder)
	return a.command(flags, o, &ff.Command{
		Usage:     "jeeves init KIND\n  jeeves init --from DIR",
		ShortHelp: "make this folder a library",
		LongHelp: "Makes the current folder a library of KIND, which is music or books. With\n" +
			"--from, it is a library that `jeeves sync` fills from another one.",
	}, func() error {
		switch {
		case o.from == "" && len(o.args) != 1:
			return errors.New("init needs one kind: music or books")
		case o.from != "" && len(o.args) != 0:
			return errors.New("init takes a kind or --from, not both")
		}
		return nil
	}, a.init)
}

func (a *app) init(o options) (bool, error) {
	if o.from != "" {
		path, converts, err := core.InitFrom(".", o.from, kinds)
		if err != nil {
			return false, err
		}
		fmt.Fprintf(a.stdout, "created %s\n", core.Printable(path))
		if converts {
			fmt.Fprintln(a.stdout, "files are copied as they are unless "+
				"`convert` is set in library.toml")
		}
		return true, nil
	}
	path, err := core.Init(".", o.args[0], kinds)
	if err != nil {
		return false, err
	}
	fmt.Fprintf(a.stdout, "created %s\n", core.Printable(path))
	return true, nil
}
