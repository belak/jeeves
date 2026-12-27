// Command jeeves keeps folders of media matching their metadata.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/kinds/books"
	"github.com/belak/jeeves/internal/kinds/music"
)

var kinds = map[string]core.Kind{
	"books": books.Kind{},
	"music": music.Kind{},
}

const usage = `usage: jeeves [-C DIR] COMMAND

  init KIND       make this folder a library of music or books
  init --from DIR make this folder a library that is synced from another
  status [PATH...]
                  list the items that are out of date
  fix [--dry-run|--yes] [--all] [PATH...]
                  make files match their lockfile and overrides
  import [--metadata ID] [--keep-tags] [--cover FILE] [--dry-run|--yes]
         [--all] INPUT
                  add a folder of files to the library

  edit [--dry-run|--yes] [--all] [ITEM]
                  change an item's overrides in your editor
  update [--metadata ID] [--dry-run|--yes] [--all] [PATH...]
                  fetch metadata again, and make files match it
  rm [--dry-run|--yes] FILE...
                  remove files, with their lockfile entries and overrides

  sync [--from DIR] [--dry-run|--yes] [--all]
                  update a synced library from the one it is from

  -C DIR     run as if started in DIR
  --dry-run  stop after showing the changes
  --yes      make the changes without asking
  --all      show every change, including IDs and sort names
  --metadata ID
             the release to use, as an ID or URL
  --keep-tags
             use no release, and keep the files' tags as overrides
  --cover FILE
             the JPEG or PNG to use as the cover
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

type options struct {
	command, dir string
	dryRun, yes  bool
	all          bool
	keepTags     bool
	metadata     string
	cover        string
	from         string
	// args is the kind for init, the input for import, the files for rm, and
	// otherwise the paths to look in.
	args []string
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
	o.command, args = args[0], args[1:]
	set := flags(o.command)
	switch o.command {
	case "status":
	case "init", "fix", "import", "edit", "update", "rm", "sync":
		if o.command == "init" || o.command == "sync" {
			set.Func("from", "", func(dir string) error {
				if dir == "" {
					return errors.New("empty folder name")
				}
				o.from = dir
				return nil
			})
		}
		if o.command == "init" {
			break
		}
		if o.command == "import" {
			set.BoolVar(&o.keepTags, "keep-tags", false, "")
			set.Func("cover", "", func(file string) error {
				if file == "" {
					return errors.New("empty file name")
				}
				o.cover = file
				return nil
			})
		}
		if o.command == "import" || o.command == "update" {
			set.Func("metadata", "", func(id string) error {
				if id == "" {
					return errors.New("empty ID")
				}
				o.metadata = id
				return nil
			})
		}
		set.BoolVar(&o.dryRun, "dry-run", false, "")
		set.BoolVar(&o.yes, "yes", false, "")
		if o.command != "rm" {
			set.BoolVar(&o.all, "all", false, "")
		}
	default:
		return o, fmt.Errorf("unknown command: %s", o.command)
	}

	// Everything after "--" is a path.
	var last []string
	if i := slices.Index(args, "--"); i >= 0 {
		args, last = args[:i], args[i+1:]
	}
	// The flag package stops at the first path, so parse again after each.
	for {
		if err := set.Parse(args); err != nil {
			return o, err
		}
		if set.NArg() == 0 {
			break
		}
		o.args = append(o.args, set.Arg(0))
		args = set.Args()[1:]
	}
	o.args = append(o.args, last...)

	switch {
	case o.dryRun && o.yes:
		return o, errors.New("--dry-run and --yes can't be used together")
	// The same goes for paths, which would mean the current folder.
	case slices.Contains(o.args, ""):
		return o, errors.New("empty path")
	case o.command == "init" && o.from == "" && len(o.args) != 1:
		return o, errors.New("init needs one kind: music or books")
	case o.command == "init" && o.from != "" && len(o.args) != 0:
		return o, errors.New("init takes a kind or --from, not both")
	case o.command == "sync" && len(o.args) != 0:
		return o, errors.New("sync takes no paths")
	case o.command == "import" && len(o.args) != 1:
		return o, errors.New("import needs one folder")
	case o.command == "edit" && len(o.args) > 1:
		return o, errors.New("edit needs one item")
	case o.command == "rm" && len(o.args) == 0:
		return o, errors.New("rm needs files")
	case o.keepTags && o.metadata != "":
		return o, errors.New(
			"--keep-tags and --metadata can't be used together")
	case o.command != "init" && o.command != "sync" && len(o.args) == 0:
		o.args = []string{"."}
	}
	return o, nil
}

// app is where a command reads and writes.
type app struct {
	stdin          *os.File
	stdout, stderr io.Writer
	lines          *bufio.Reader // of stdin, once something is asked
	editor         *editor       // holds text that isn't saved yet
	progress       *progress
	previews       *core.Previews // nil if the terminal can't draw
}

func run(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	o, err := parse(args)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(stdout, usage)
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "error: %s\n%s", core.Printable(err.Error()), usage)
		return 2
	}
	a := &app{stdin: stdin, stdout: stdout, stderr: stderr,
		progress: newProgress(stderr), previews: newPreviews(stdout)}
	ok, err := a.run(o)
	a.progress.clear()
	if err != nil {
		a.report(err)
	}
	if err != nil || !ok {
		return 1
	}
	return 0
}

// run returns whether every item went well. The errors of single items are
// reported as they happen.
func (a *app) run(o options) (bool, error) {
	if o.dir != "" {
		if err := os.Chdir(o.dir); err != nil {
			return false, err
		}
	}
	switch o.command {
	case "init":
		return a.init(o)
	case "status":
		return a.status(o)
	case "import":
		return a.importItem(o)
	case "edit":
		return a.edit(o)
	case "update":
		return a.update(o)
	case "rm":
		return a.rm(o)
	case "sync":
		return a.sync(o)
	}
	return a.fix(o)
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

func (a *app) report(err error) {
	message, help := core.Describe(err)
	fmt.Fprintf(a.stderr, "error: %s\n", message)
	if help != "" {
		fmt.Fprintf(a.stderr, "help: %s\n", help)
	}
}
