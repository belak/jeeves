//go:build testhooks

package core_test

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/belak/jeeves/internal/core"
)

// notes is a small kind that core is tested with. A note is a text file with
// a "name: value" line for each field, an empty line, and its body.
type notes struct {
	conversions atomic.Int64
	broken      bool   // whether converting fails
	ids         bool   // whether files hold IDs
	midway      func() // runs while a conversion is half done
	reading     func() // runs before a note is read
}

var (
	_ core.Kind   = &notes{}
	_ core.Writer = &notes{}
	_ core.Syncer = &notes{}

	_ core.Normalizer = &notes{}
)

func (n *notes) Schema() *core.Schema {
	schema := &core.Schema{Fields: []core.FieldDef{
		{Name: "shelf", Required: true},
		{Name: "book", Required: true},
		// Where it is kept, which notes don't say.
		{Name: "room", Role: core.RoleUnwritten},
		{Name: "genre"},
		{Name: "written", Type: core.TypeDate},
		{Name: "finished", Type: core.TypeBool},
		{Name: "title", Scope: core.ScopeFile, Required: true},
		{Name: "author", Scope: core.ScopeShared},
		{Name: "pages", Type: core.TypeInt, Scope: core.ScopeShared},
		{Name: "topics", Type: core.TypeList, Scope: core.ScopeShared},
	}, Settings: []core.Setting{
		{Name: "titles", Choices: []string{"kept", "upper"}},
	}}
	if n.ids {
		schema.Fields = append(schema.Fields, core.FieldDef{
			Name: "id", Scope: core.ScopeFile, Role: core.RoleID})
	}
	return schema
}

func (*notes) Normalize(
	item core.Item, settings core.Settings,
) (core.Item, []core.Warning, error) {
	var warnings []core.Warning
	if item.Fields["genre"] == core.Text("none") {
		delete(item.Fields, "genre")
		warnings = append(warnings,
			core.Warning{Field: "genre", Text: "none isn't a genre"})
	}
	item.Files = slices.Clone(item.Files)
	for i := range item.Files {
		file := &item.Files[i]
		if file.Fields["author"] == core.Text("?") {
			delete(file.Fields, "author")
			warnings = append(warnings, core.Warning{
				File: file.Key, Field: "author", Text: "? isn't an author"})
		}
		if settings["titles"] != "upper" {
			continue
		}
		file.Fields = maps.Clone(file.Fields)
		title := fmt.Sprint(file.Fields["title"])
		file.Fields["title"] = core.Text(strings.ToUpper(title))
	}
	return item, warnings, nil
}

func (*notes) Derive(item core.Item) core.Item { return item }

// separator is between the values of a list in a file.
const separator = "; "

func shown(value core.Value) string {
	if list, ok := value.(core.List); ok {
		return strings.Join(list, separator)
	}
	return fmt.Sprint(value)
}

func parsed(def *core.FieldDef, text string) (core.Value, error) {
	switch def.Type {
	case core.TypeInt:
		n, err := strconv.ParseInt(text, 10, 64)
		return core.Int(n), err
	case core.TypeBool:
		b, err := strconv.ParseBool(text)
		return core.Bool(b), err
	case core.TypeList:
		return core.List(strings.Split(text, separator)), nil
	}
	return core.Text(text), nil
}

func (*notes) DefaultConfig() string {
	return `version = 1
kind = "notes"

[names]
path = ["{{ shelf }}", "{{ book }}"]
file = "{{ title }}"
`
}

func (*notes) IsMedia(name string) bool {
	return filepath.Ext(name) == ".note" || filepath.Ext(name) == ".memo"
}

func (n *notes) Read(path string) (core.FileData, error) {
	if n.reading != nil {
		n.reading()
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return core.FileData{}, err
	}
	head, body, ok := bytes.Cut(content, []byte("\n\n"))
	if !ok {
		return core.FileData{}, errors.New("not a note")
	}
	out := core.FileData{Fields: core.Fields{}, Hash: core.NewData(body, "").Hash}
	for line := range strings.Lines(string(head)) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), ": ")
		if def := n.Schema().Field(name); def != nil && def.InFiles() {
			if out.Fields[name], err = parsed(def, value); err != nil {
				return core.FileData{}, err
			}
		} else if name != "" {
			out.Extra = append(out.Extra,
				core.Extra{Name: name, Value: core.Text(value)})
		}
	}
	return out, nil
}

func (n *notes) Hash(path string) (core.ContentHash, error) {
	data, err := n.Read(path)
	return data.Hash, err
}

func (*notes) Write(
	path string, fields core.Fields, extra []core.Extra, _ core.Content,
) error {
	content, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	_, body, _ := bytes.Cut(content, []byte("\n\n"))
	var out strings.Builder
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		fmt.Fprintf(&out, "%s: %s\n", name, shown(fields[name]))
	}
	for _, e := range extra {
		fmt.Fprintf(&out, "%s: %s\n", e.Name, shown(e.Value))
	}
	return os.WriteFile(path, []byte(out.String()+"\n"+string(body)), 0o644)
}

func (*notes) SyncFormats() []string { return []string{"memo"} }

func (*notes) SyncSettings() []core.SyncSetting {
	return []core.SyncSetting{
		{Name: "index", Example: "true", Help: "also writes an index.txt"},
	}
}

func (n *notes) Syncing(
	convert string, settings map[string]any,
) (core.Target, error) {
	var out core.Target
	if convert != "" {
		out.Conversion = memo{n}
	}
	if settings["index"] == true {
		out.Adapt = addIndex
	}
	return out, nil
}

// addIndex puts a file that depends on the fields beside the notes.
func addIndex(
	item *core.Item, content core.Content, _ core.Notes,
) ([]core.NewFile, core.Content, error) {
	text := []byte(fmt.Sprint("genre: ", item.Fields["genre"]))
	index := core.NewData(text, "an index")
	return []core.NewFile{{Name: "index.txt", Data: index}},
		func(data core.Data) ([]byte, error) {
			if data.Hash == index.Hash {
				return text, nil
			}
			return content(data)
		}, nil
}

// memo converts a note into one with another extension and body.
type memo struct{ kind *notes }

func (memo) Extension(name string) (string, bool) {
	return ".memo", filepath.Ext(name) == ".note"
}

func (memo) Ready() error { return nil }

func (memo) Check(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (m memo) Convert(from, to string) error {
	content, err := os.ReadFile(from)
	if err != nil {
		return err
	}
	half := content[:len(content)/2]
	if err := os.WriteFile(to, half, 0o644); err != nil {
		return err
	}
	if m.kind.midway != nil {
		m.kind.midway()
	}
	if m.kind.broken {
		return errors.New("the converter is broken")
	}
	m.kind.conversions.Add(1)
	_, body, _ := bytes.Cut(content, []byte("\n\n"))
	return os.WriteFile(to, append([]byte("\n\nmemo of "), body...), 0o644)
}
