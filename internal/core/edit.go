package core

// Editing an item's overrides. The editor shows what every field is on lines
// that start with "#=", below the table that would override it. Tables that
// aren't there get a heading that ends in a "#=" comment, and a blank line
// above it. Saving takes them out again, except for the headings that were used.

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/creachadair/tomledit"
	"github.com/creachadair/tomledit/parser"
	"github.com/pelletier/go-toml/v2/unstable"
)

const mark = "#="

const editHelp = `#= Lines like this one show what each field is now, and are removed when you
#= save. Take the "#= " off one to override that field. An empty value, "",
#= clears a field, and removing an override goes back to the metadata source.
`

// Edit is an item's overrides while they are being edited.
type Edit struct {
	library *Library
	item    string
	before  texts
	// Text is what to show in the editor.
	Text []byte
}

// Edit starts editing an item's overrides.
func (l *Library) Edit(item string) (*Edit, error) {
	read, err := l.readItem(item)
	if err != nil {
		return nil, err
	}
	locked, raw, err := l.parseLock(item, read.lock)
	if err != nil {
		return nil, err
	}
	// Before anything is typed that couldn't be saved.
	if err := checkPlain(filepath.Join(l.Root, item)); err != nil {
		return nil, err
	}
	out := &Edit{library: l, item: item, before: read, Text: read.overrides}
	o, err := readOverrides(
		overridesPath(filepath.Join(l.Root, item)), read.overrides,
		locked, l.Kind.Schema())
	// Editing is how to fix wrong overrides, so they are shown as they are.
	if err != nil {
		return out, nil
	}
	// Missing or replaced files can't be fixed by editing.
	_, _, _, err = l.read(locked)
	var mismatch *MismatchError
	var content *WrongContentError
	if errors.As(err, &mismatch) || errors.As(err, &content) {
		return nil, err
	}
	names := map[FileKey]string{}
	for _, file := range locked.item.Files {
		names[file.Key] = file.Name
	}
	out.Text, err = l.annotate(
		read.overrides, raw.metadata, locked.item, o, names)
	if err != nil {
		return nil, invalid(item, err)
	}
	return out, nil
}

// Plan works out the changes for the text that the user saved. It returns nil
// if the overrides are what they were.
func (e *Edit) Plan(saved []byte) (*Plan, error) {
	folder := filepath.Join(e.library.Root, e.item)
	text, changed, err := edited(overridesPath(folder), e.Text, saved)
	if err != nil || !changed {
		return nil, err
	}
	g, err := shareItem(folder)
	if err != nil {
		return nil, err
	}
	defer g.Close()
	plan, err := e.library.planWith(
		e.item, &texts{lock: e.before.lock, overrides: text}, asked{})
	if err != nil {
		return nil, err
	}
	if !plan.texts.equal(e.before) {
		return nil, &ChangedError{e.item}
	}
	return plan, nil
}

// reference is what the editor shows for one table.
type reference struct {
	key   []string // the table's name
	label string
	lines []string // each starts with a field's name
}

func (r reference) heading() string {
	if len(r.key) == 1 {
		return "[" + r.key[0] + "]"
	}
	return "[" + r.key[0] + "." + tomlValue(r.key[1]) + "]"
}

// annotate adds what every field is to the overrides, which have to be valid.
// source holds the metadata source's values, and names labels the files.
func (l *Library) annotate(
	text []byte, metadata string, source Item, o overrides,
	names map[FileKey]string,
) ([]byte, error) {
	normalized, now, err := l.resolve(source, o)
	if err != nil {
		return nil, err
	}
	from, _, _ := strings.Cut(metadata, ":")
	return addReferences(text,
		references(l.Kind.Schema(), from, normalized, now, o, names))
}

// references lists every field's value and where it is from.
func references(
	schema *Schema, from string, source, now Item, o overrides,
	names map[FileKey]string,
) []reference {
	item := reference{key: []string{"item"}, label: "the whole item"}
	for _, def := range schema.Fields {
		_, here := o.item[def.Name]
		if def.Scope != ScopeItem && !here {
			continue
		}
		// Files can have a value of their own for a field set for them all.
		var value Value
		for i := range source.Files {
			own := source.Value(&source.Files[i], def.Name)
			if i > 0 && !valuesEqual(own, value) {
				value = nil
				break
			}
			value = own
		}
		current := now.Fields[def.Name]
		if isEmpty(current) {
			current = nil
		}
		item.lines = appendLine(
			item.lines, def, from, value, current, here, false)
	}

	out := []reference{item}
	for i := range now.Files {
		file := &now.Files[i]
		table := reference{
			key:   []string{"file", string(file.Key)},
			label: names[file.Key],
		}
		for _, def := range schema.Fields {
			if def.Scope == ScopeItem {
				continue
			}
			_, here := o.files[file.Key][def.Name]
			_, above := o.item[def.Name]
			table.lines = appendLine(table.lines, def, from,
				source.Value(&source.Files[i], def.Name),
				now.Value(file, def.Name), here, above)
		}
		out = append(out, table)
	}
	return out
}

// appendLine adds the line for a field. here is whether this table overrides
// it, and above whether the item's does.
func appendLine(
	lines []string, def FieldDef, from string, source, now Value,
	here, above bool,
) []string {
	shown := func(v Value) string { return tomlValue(tomlAny(v)) }
	switch {
	case def.Role == RoleSource || def.Role == RoleID:
		return lines
	case def.Role != RoleStored:
		if now == nil {
			return lines
		}
		return append(lines, fmt.Sprintf("%s is %s, which is calculated",
			def.Name, shown(now)))
	case here && source != nil:
		return append(lines, fmt.Sprintf("%s is overridden here, and is %s in %s",
			def.Name, shown(source), from))
	case here:
		return append(lines, def.Name+" is only set here")
	case now == nil:
		return append(lines, def.Name+` = ""   # not set`)
	}
	origin := "calculated"
	switch {
	case above:
		origin = "from [item]"
	case source != nil && valuesEqual(source, now):
		origin = "from " + from
	}
	return append(lines,
		fmt.Sprintf("%s = %s   # %s", def.Name, shown(now), origin))
}

// addReferences puts each reference below its table's heading. Tables that
// can't have a heading, such as inline ones, are shown with dotted keys at the
// top, and the others are added at the end.
func addReferences(text []byte, refs []reference) ([]byte, error) {
	found, err := readLayout(text)
	if err != nil {
		return nil, err
	}
	headings := map[int]reference{} // by the heading's line
	var loose, missing []reference
	for _, ref := range refs {
		i := slices.IndexFunc(found.headings,
			func(h heading) bool { return slices.Equal(h.key, ref.key) })
		switch {
		case i >= 0:
			headings[found.headings[i].line] = ref
		case found.definedByKeys(ref.key):
			loose = append(loose, ref)
		default:
			missing = append(missing, ref)
		}
	}

	var out bytes.Buffer
	out.WriteString(editHelp)
	push := func(prefix string, ref reference) {
		for _, line := range ref.lines {
			out.WriteString(mark + " " + prefix + line + "\n")
		}
	}
	endLine := func() {
		if !bytes.HasSuffix(out.Bytes(), []byte("\n")) {
			out.WriteString("\n")
		}
	}
	for _, ref := range loose {
		fmt.Fprintf(&out, "\n%s %s, set below:\n", mark, ref.heading())
		push(strings.Trim(ref.heading(), "[]")+".", ref)
	}
	if len(text) > 0 {
		out.WriteString("\n")
	}
	number := 0
	for line := range strings.Lines(string(text)) {
		out.WriteString(line)
		number++
		if ref, ok := headings[number]; ok {
			endLine()
			push("", ref)
		}
	}
	endLine()
	for _, ref := range missing {
		label := strings.Map(func(c rune) rune {
			if c < ' ' || c == 0x7f {
				return ' '
			}
			return c
		}, ref.label)
		fmt.Fprintf(&out, "\n%s   %s %s\n", ref.heading(), mark, label)
		push("", ref)
	}
	return out.Bytes(), nil
}

// layout is where the parts of a text are. tomledit's line numbers are wrong
// after a long literal string, so go-toml finds them.
type layout struct {
	headings []heading
	keys     []definedKey
	// quoted are the lines of long strings, which can hold anything.
	quoted map[int]bool
}

type heading struct {
	key  []string
	line int
	used bool // whether any key is below it
}

type definedKey struct {
	key    []string // with the table's
	table  int      // how much of it is the table's
	inline bool     // whether its value is an inline table
}

// definedByKeys says whether a table is set by dotted keys or inline, so that
// it can't have a heading.
func (l layout) definedByKeys(table []string) bool {
	begins := func(key, prefix []string) bool {
		return len(key) >= len(prefix) && slices.Equal(key[:len(prefix)], prefix)
	}
	return slices.ContainsFunc(l.keys, func(k definedKey) bool {
		// Not for [item.path], which can have an [item] beside it.
		return begins(k.key, table) && k.table < len(table) ||
			k.inline && begins(table, k.key)
	})
}

// readLayout finds the parts of a text, whose syntax has to be right.
func readLayout(text []byte) (layout, error) {
	out := layout{quoted: map[int]bool{}}
	var parser unstable.Parser
	parser.Reset(text)
	line := func(offset uint32) int {
		return bytes.Count(text[:offset], []byte("\n")) + 1
	}
	var quote func(node *unstable.Node)
	quote = func(node *unstable.Node) {
		if node.Kind == unstable.String {
			first := line(node.Raw.Offset)
			for i := range bytes.Count(parser.Raw(node.Raw), []byte("\n")) {
				out.quoted[first+i+1] = true
			}
		}
		for it := node.Children(); it.Next(); {
			quote(it.Node())
		}
	}
	var table []string
	for parser.NextExpression() {
		node := parser.Expression()
		var key []string
		var first uint32
		for it := node.Key(); it.Next(); {
			if key == nil {
				first = it.Node().Raw.Offset
			}
			key = append(key, string(it.Node().Data))
		}
		if node.Kind != unstable.KeyValue {
			table = key
			out.headings = append(out.headings,
				heading{key: key, line: line(first)})
			continue
		}
		if n := len(out.headings); n > 0 {
			out.headings[n-1].used = true
		}
		value := node.Value()
		out.keys = append(out.keys, definedKey{
			slices.Concat(table, key), len(table),
			value.Kind == unstable.InlineTable,
		})
		quote(value)
	}
	return out, parser.Error()
}

// edited returns the overrides that the user saved, and whether they differ
// from what the editor was shown.
func edited(path string, shown, saved []byte) ([]byte, bool, error) {
	if bytes.Equal(shown, saved) {
		return nil, false, nil
	}
	text, err := removeReferences(saved)
	if err != nil {
		// go-toml says better what is wrong.
		if _, better := parseSection(path, saved); better != nil {
			return nil, false, better
		}
		return nil, false, invalid(path, err)
	}
	old, err := removeReferences(shown)
	if err == nil && bytes.Equal(
		bytes.TrimRight(old, "\r\n\t "), bytes.TrimRight(text, "\r\n\t ")) {
		return nil, false, nil
	}
	return text, true, nil
}

// removeReferences takes out what addReferences added, and leaves the rest as
// it is.
func removeReferences(text []byte) ([]byte, error) {
	found, err := readLayout(text)
	if err != nil {
		return nil, err
	}
	// Whether each table was used, by its heading's line.
	tables := map[int]bool{}
	for _, h := range found.headings {
		tables[h.line] = h.used
	}

	var out bytes.Buffer
	number := 0
	// What the line before was: one of ours, or a blank one that was kept.
	reference, blank := false, 0
	for line := range strings.Lines(string(text)) {
		number++
		used, table := tables[number]
		below, above := reference, blank
		reference, blank = false, 0
		// The headings that were added end in a comment of their own.
		added := table && strings.Contains(line, "]   "+mark+" ")
		if added {
			out.Truncate(out.Len() - above)
		}
		switch {
		case found.quoted[number]:
		case added && !used:
			continue
		case added:
			if out.Len() > 0 && !bytes.HasSuffix(out.Bytes(), []byte("\n\n")) {
				out.WriteString("\n")
			}
			line = strings.Replace(line, mark, "#", 1)
		case isReference(line):
			reference = true
			continue
		case strings.TrimSpace(line) == "":
			// Above the user's text, where only ours follow a reference.
			if below && out.Len() == 0 {
				continue
			}
			blank = len(line)
		}
		out.WriteString(line)
	}
	return out.Bytes(), nil
}

// isReference says whether a line is one that the editor was given. A comment
// such as "#=====" is the user's.
func isReference(line string) bool {
	line = strings.TrimSpace(line)
	return line == mark || strings.HasPrefix(line, mark+" ")
}

// removeKeys removes a key or table and all that is in it, keeping comments
// that aren't about it. The text has to be valid, and is returned as it is if
// it doesn't have the key.
func removeKeys(text []byte, gone ...string) ([]byte, error) {
	doc, err := tomledit.Parse(bytes.NewReader(text))
	if err != nil {
		return nil, err
	}
	removed := false

	sections := doc.Sections
	doc.Sections = nil
	for i, section := range sections {
		if !parser.Key(gone).IsPrefixOf(section.TableName()) {
			doc.Sections = append(doc.Sections, section)
			continue
		}
		removed = true
		last := doc.Global
		if n := len(doc.Sections); n > 0 {
			last = doc.Sections[n-1]
		}
		// A comment at the top of the file is likely about all of it.
		if i == 0 && len(doc.Global.Items) == 0 && len(section.Block) > 0 {
			last.Items = append(last.Items, section.Block)
		}
		for _, item := range section.Items {
			if comments, ok := item.(parser.Comments); ok {
				last.Items = append(last.Items, comments)
			}
		}
	}

	var found []*tomledit.Entry
	doc.Scan(func(key parser.Key, e *tomledit.Entry) bool {
		if e.IsMapping() && parser.Key(gone).IsPrefixOf(key) {
			found = append(found, e)
		}
		return true
	})
	for _, e := range found {
		removed = e.Remove() || removed
	}
	if !removed {
		return text, nil
	}

	var out bytes.Buffer
	if err := tomledit.Format(&out, doc); err != nil {
		return nil, err
	}
	return out.Bytes(), checkRemoved(text, out.Bytes(), gone)
}

// checkRemoved makes sure that the new text says what the old one did, apart
// from what was removed.
func checkRemoved(old, new []byte, gone []string) error {
	var values [2]map[string]any
	for i, text := range [][]byte{old, new} {
		top, err := parseSection("overrides.toml", text)
		if err != nil {
			return err
		}
		values[i] = top.table
		remove(values[i], gone)
	}
	if !reflect.DeepEqual(values[0], values[1]) {
		return errors.New("can't remove " + strings.Join(gone, ".") +
			" without changing other overrides, so edit them by hand")
	}
	return nil
}

// remove deletes a key, and the tables that are then empty.
func remove(table map[string]any, key []string) {
	if len(key) > 0 {
		if below, ok := table[key[0]].(map[string]any); ok && len(key) > 1 {
			remove(below, key[1:])
		} else if len(key) == 1 {
			delete(table, key[0])
		}
	}
	maps.DeleteFunc(table, func(_ string, v any) bool {
		below, ok := v.(map[string]any)
		if ok {
			remove(below, nil)
		}
		return ok && len(below) == 0
	})
}

// clone copies an item's fields, which overrides change.
func clone(item Item) Item {
	item.Fields = maps.Clone(item.Fields)
	item.Files = slices.Clone(item.Files)
	for i := range item.Files {
		item.Files[i].Fields = maps.Clone(item.Files[i].Fields)
	}
	return item
}
