package core

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// entry is one change as drawn, for every file that has it.
type entry struct {
	files         []string // empty when the change is to the whole item
	name          string
	before, after []string
}

// Render draws the changes to one item: those to all of it, then those that
// several files share, then the rest by file. Bookkeeping is only counted,
// unless all is set or a value would be lost. What lost to a new file is listed
// below them.
func Render(
	schema *Schema, item string, changes []Change, unused []Unused, all bool,
) string {
	var entries []entry
	hidden := 0
	for _, change := range changes {
		e := newEntry(change)
		def := schema.Field(e.name)
		if def != nil && def.Role == RoleID {
			e.before, e.after = nil, []string{"added"}
		}
		// A field that holds one value loses the others of several, but not
		// copies of the same one.
		several := len(slices.Compact(slices.Clone(e.before))) > 1
		loses := len(e.after) == 0 ||
			several && def != nil && def.Type != TypeList
		if def != nil && def.Detail && !all && !loses {
			hidden++
			continue
		}
		i := slices.IndexFunc(entries, func(other entry) bool {
			return len(other.files) > 0 && len(e.files) > 0 &&
				other.name == e.name &&
				slices.Equal(other.before, e.before) &&
				slices.Equal(other.after, e.after)
		})
		if i < 0 {
			entries = append(entries, e)
		} else {
			entries[i].files = append(entries[i].files, e.files...)
		}
	}
	// Whole item, then shared by several files, then single files.
	rank := func(e entry) int {
		switch len(e.files) {
		case 0:
			return 0
		case 1:
			return 2
		}
		return 1
	}
	slices.SortStableFunc(entries, func(a, b entry) int {
		return cmp.Compare(rank(a), rank(b))
	})

	var out strings.Builder
	out.WriteString(Printable(item) + "\n")
	for _, e := range entries {
		out.WriteString("  ")
		if len(e.files) > 0 {
			keys := make([]string, len(e.files))
			for i, key := range e.files {
				keys[i] = Printable(key)
			}
			out.WriteString(strings.Join(keys, ", ") + " ")
		}
		out.WriteString(Printable(e.name) + ":\n")
		for _, value := range e.before {
			out.WriteString("    - " + Printable(value) + "\n")
		}
		for _, value := range e.after {
			out.WriteString("    + " + Printable(value) + "\n")
		}
	}
	renderUnused(&out, changes, unused, all)
	out.WriteString("\n" + Count(len(changes), "change"))
	if hidden > 0 {
		fmt.Fprintf(&out, ", %d not shown (use --all)", hidden)
	}
	out.WriteString("\n")
	return out.String()
}

// unusedShown is how many of what lost are listed without all.
const unusedShown = 5

// renderUnused also says what was used instead, unless a change does.
func renderUnused(
	out *strings.Builder, changes []Change, unused []Unused, all bool,
) {
	shown := unused
	if !all {
		shown = unused[:min(len(unused), unusedShown)]
	}
	name := ""
	for _, u := range shown {
		if u.Name != name {
			name = u.Name
			if !slices.ContainsFunc(changes, func(c Change) bool {
				add, ok := c.(Add)
				return ok && add.Data.Hash == u.To.Hash
			}) {
				out.WriteString("  " + Printable(name) + " used:\n    " +
					Printable(u.To.Label) + "\n")
			}
			out.WriteString("  " + Printable(name) + " not used:\n")
		}
		out.WriteString("    " + Printable(u.Data.Label) +
			", from " + Printable(u.From) + "\n")
	}
	if more := len(unused) - len(shown); more > 0 {
		fmt.Fprintf(out, "    %d more (use --all)\n", more)
	}
}

// RenderMasked draws the changes in the metadata source that overrides hide.
func RenderMasked(masked []Masked) string {
	var out strings.Builder
	for _, change := range masked {
		out.WriteString("  ")
		if change.File != "" {
			out.WriteString(Printable(string(change.File)) + " ")
		}
		out.WriteString(change.Field + ": ")
		if change.Removed {
			out.WriteString(
				"override removed, since the new metadata says the same\n")
			continue
		}
		out.WriteString("override kept, though the metadata changed to\n")
		for _, value := range change.Source {
			shown := lines(value)
			if value == nil {
				shown = []string{"(none)"}
			}
			for _, line := range shown {
				out.WriteString("      " + Printable(line) + "\n")
			}
		}
	}
	return out.String()
}

// Count formats a number of things, as in "1 change" or "2 changes".
func Count(n int, noun string) string {
	if n != 1 {
		noun += "s"
	}
	return strconv.Itoa(n) + " " + noun
}

func newEntry(change Change) entry {
	files := func(key FileKey) []string {
		if key == "" {
			return nil
		}
		return []string{string(key)}
	}
	switch c := change.(type) {
	case Set:
		return entry{files(c.File), c.Field, lines(c.Before), lines(c.After)}
	case Drop:
		return entry{files(c.File), c.Name, lines(c.Value), nil}
	case Add:
		return entry{nil, c.Name, nil, lines(c.Data)}
	case Edited:
		return entry{files(c.File), "content", nil,
			[]string{"edited outside jeeves"}}
	case Rename:
		name := "folder"
		if c.File != "" {
			name = "filename"
		}
		return entry{files(c.File), name, []string{c.From}, []string{c.To}}
	}
	panic(fmt.Sprintf("unknown change: %T", change))
}

// lines returns a line for each value.
func lines(value Value) []string {
	switch v := value.(type) {
	case Text:
		return []string{string(v)}
	case Int:
		return []string{strconv.FormatInt(int64(v), 10)}
	case Bool:
		return []string{strconv.FormatBool(bool(v))}
	case List:
		return v
	case Data:
		return []string{v.Label}
	}
	return nil
}
