package core

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
	"unicode"
)

// Each Error method here escapes what it includes, so that a name or a tag
// can't drive the terminal or forge a line.

// MismatchError means that a folder doesn't hold the files that the lockfile
// names.
type MismatchError struct {
	Item      string
	Missing   []MissingFile
	Unmanaged []string
}

// MissingFile is a file in the lockfile that isn't in the folder.
type MissingFile struct {
	Key  FileKey
	Name string
}

func (e *MismatchError) Error() string {
	var out strings.Builder
	out.WriteString("files don't match the lockfile: " + escape(e.Item))
	for _, file := range e.Missing {
		fmt.Fprintf(&out, "\n  missing: %s (%s)",
			escape(file.Name), escape(string(file.Key)))
	}
	for _, name := range e.Unmanaged {
		out.WriteString("\n  unmanaged: " + escape(name))
	}
	return out.String()
}

// WrongContentError means that a file's content isn't what the lockfile
// recorded.
type WrongContentError struct {
	Path            string
	Key             FileKey
	Expected, Found ContentHash
}

func (e *WrongContentError) Error() string {
	return fmt.Sprintf(
		"content doesn't match the lockfile: %s (%s)\n"+
			"  expected: %s\n  found: %s",
		escape(e.Path), escape(string(e.Key)),
		escape(string(e.Expected)), escape(string(e.Found)))
}

// InterruptedError means that renames, or adding files, were cut short.
type InterruptedError struct{ Item string }

func (e *InterruptedError) Error() string {
	return escape(e.Item) + ": an earlier run was interrupted"
}

// UnmatchedError means that some files of an input are no part of the entry.
type UnmatchedError struct {
	Item  string // empty for an input
	ID    string
	Files []string
}

func (e *UnmatchedError) Error() string {
	var out strings.Builder
	if e.Item != "" {
		out.WriteString(escape(e.Item) + ": ")
	}
	out.WriteString("files don't match " + escape(e.ID))
	for _, name := range e.Files {
		out.WriteString("\n  no match: " + escape(name))
	}
	return out.String()
}

// NoEntryError means that the metadata source has no entry with this ID.
type NoEntryError struct{ ID string }

func (e *NoEntryError) Error() string {
	return escape(e.ID) + " doesn't exist"
}

// OverridableError is a problem with a new item that overrides could solve.
type OverridableError struct{ Err error }

func (e *OverridableError) Error() string { return e.Err.Error() }

func (e *OverridableError) Unwrap() error { return e.Err }

// SavedError means that a change stopped after new texts were saved.
type SavedError struct {
	Saved string // what was, as in "overrides are"
	Err   error
}

func (e *SavedError) Error() string { return e.Err.Error() }

func (e *SavedError) Unwrap() error { return e.Err }

// ChangedError means that an item or file changed after it was read.
type ChangedError struct{ Path string }

func (e *ChangedError) Error() string {
	return escape(e.Path) + ": changed since it was read"
}

// InvalidError is a problem with one file or folder.
type InvalidError struct {
	Path string
	Err  error
}

func (e *InvalidError) Error() string {
	return escape(e.Path) + ": " + escape(e.Err.Error())
}

func (e *InvalidError) Unwrap() error { return e.Err }

func invalid(path string, err error) error {
	// The path is already given, so leave the system's copy of it out.
	var pathError *fs.PathError
	if errors.As(err, &pathError) && pathError.Path == path {
		err = pathError.Err
	}
	return &InvalidError{Path: path, Err: err}
}

// Describe returns the message of an error, safe to print, and fixed advice
// for the user if there is any.
func Describe(err error) (message, help string) {
	switch e := err.(type) {
	case *OverridableError:
		return Describe(e.Err)
	case *SavedError:
		message, _ = Describe(e.Err)
		return message, "the " + e.Saved +
			" saved, and `jeeves fix` finishes the rest"
	case *MismatchError:
		help = "restore missing files, or remove them with `jeeves rm`"
	case *WrongContentError:
		help = "check whether two files were swapped"
	case *InterruptedError:
		help = "run `jeeves fix` to finish it"
	case *ChangedError:
		help = "run it again to see what is needed now"
	case *UnmatchedError:
		help = "choose another entry with --metadata"
		if e.Item == "" {
			help += ", or use none with --keep-tags"
		}
	case *InvalidError:
	default:
		return escape(err.Error()), ""
	}
	return err.Error(), help
}

// escape replaces control characters, and those that reorder text, with their
// escapes.
func escape(s string) string {
	var out strings.Builder
	for _, c := range s {
		switch {
		case c == '\t':
			out.WriteString(`\t`)
		case c == '\r':
			out.WriteString(`\r`)
		case c == '\n':
			out.WriteString(`\n`)
		// Those that reorder text can make a name look like another one.
		case unicode.IsControl(c),
			c >= '\u202a' && c <= '\u202e', c >= '\u2066' && c <= '\u2069':
			fmt.Fprintf(&out, `\u{%x}`, c)
		default:
			out.WriteRune(c)
		}
	}
	return out.String()
}

// Escape replaces every control character, for text that has to stay on one
// line.
func Escape(s string) string { return escape(s) }

// Clock formats a length as minutes and seconds, as in "4:05".
func Clock(d time.Duration) string {
	seconds := int((d + time.Second/2) / time.Second)
	return fmt.Sprintf("%d:%02d", seconds/60, seconds%60)
}

// Printable escapes control characters, but keeps the lines of text that has
// several, indented.
func Printable(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = escape(line)
	}
	return strings.Join(lines, "\n      ")
}
