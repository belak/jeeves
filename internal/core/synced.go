package core

// Synced libraries: their settings, and making them.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/creachadair/tomledit"
	"github.com/creachadair/tomledit/parser"
	"golang.org/x/text/unicode/norm"
)

// Synced holds what a library that is synced from another one says about it.
type Synced struct {
	From             string // the root of the other library
	Convert          string // "" if files are copied
	Include, Exclude []string
	// settings are the kind's ones in [sync].
	settings map[string]any
}

// Writable refuses a synced library, in which only sync and status work.
func (l *Library) Writable() error {
	if l.Synced == nil {
		return nil
	}
	return invalid(l.Root, fmt.Errorf(
		"is synced from %s, so only `sync` and `status` work here",
		l.Synced.From))
}

// syncSettings reads sync_from and what goes with it. It returns nil for any
// other library.
func syncSettings(top section, kind Kind) (*Synced, *Target, error) {
	if _, ok := top.table["sync_from"]; !ok {
		if _, ok := top.table["convert"]; ok {
			return nil, nil, top.error("convert needs sync_from")
		}
		if _, ok := top.table["sync"]; ok {
			return nil, nil, top.error("[sync] needs sync_from")
		}
		return nil, nil, nil
	}
	out := &Synced{settings: map[string]any{}}
	var err error
	if out.From, err = top.string("sync_from"); err != nil {
		return nil, nil, err
	}
	if !filepath.IsAbs(out.From) {
		return nil, nil, top.error("sync_from must be an absolute path")
	}
	if _, ok := top.table["normalize"]; ok {
		return nil, nil, top.error("[normalize] can't be used with sync_from, " +
			"since the values are normalized already")
	}
	if _, ok := top.table["convert"]; ok {
		if out.Convert, err = top.string("convert"); err != nil {
			return nil, nil, err
		}
	}
	table, ok, err := top.sub("sync")
	if err != nil {
		return nil, nil, err
	}
	if ok {
		for _, name := range table.keys() {
			switch name {
			case "include":
				out.Include, err = table.folders(name)
				if err == nil && len(out.Include) == 0 {
					err = table.error("include is empty, so leave it out " +
						"to sync everything")
				}
			case "exclude":
				out.Exclude, err = table.folders(name)
			default:
				out.settings[name] = table.table[name]
			}
			if err != nil {
				return nil, nil, err
			}
		}
	}

	if _, ok := kind.(Writer); !ok {
		return nil, nil, top.error("this kind of library can't be synced yet")
	}
	var target Target
	if syncer, ok := kind.(Syncer); ok {
		target, err = syncer.Syncing(out.Convert, out.settings)
		if err != nil {
			return nil, nil, top.error("%w", err)
		}
	} else if out.Convert != "" || len(out.settings) > 0 {
		return nil, nil, top.error("this kind of library has no conversion or custom sync settings")
	}
	return out, &target, nil
}

// folders reads a list of folders of the library synced from.
func (s section) folders(key string) ([]string, error) {
	list, ok := stringList(s.table[key])
	if !ok {
		return nil, s.error("%s must be a list of folders", key)
	}
	out := make([]string, len(list))
	for i, folder := range list {
		out[i] = norm.NFC.String(path.Clean(folder))
		if folder == "" || out[i] == "." || out[i] == ".." ||
			path.IsAbs(out[i]) || strings.HasPrefix(out[i], "../") {
			return nil, s.error("%s must be folders inside the library: %q",
				key, folder)
		}
	}
	return out, nil
}

// within says whether path is folder, or below it.
func within(path, folder string) bool {
	return path == folder || strings.HasPrefix(path, folder+"/")
}

// holds says whether folder is at or above the folder at path, however they
// are spelled.
func holds(folder, path string) bool {
	for ; ; path = filepath.Dir(path) {
		if same(path, folder) {
			return true
		}
		if path == filepath.Dir(path) {
			return false
		}
	}
}

// checkApart refuses two roots that share files.
func checkApart(root, from string) error {
	if holds(from, root) || holds(root, from) {
		return invalid(root,
			fmt.Errorf("overlaps the library it syncs from, %s", from))
	}
	return nil
}

// InitFrom makes start the root of a new library that is synced from the one
// whose root is from, with the same kind and names. It returns the path of its
// library.toml, and says whether its kind can convert.
func InitFrom(start, from string, kinds map[string]Kind) (string, bool, error) {
	source, err := openRoot(from, kinds)
	if err != nil {
		return "", false, err
	}
	root, err := newRoot(start)
	if err != nil {
		return "", false, err
	}
	if err := checkApart(root, source.Root); err != nil {
		return "", false, err
	}
	text, err := os.ReadFile(libraryPath(source.Root))
	if err != nil {
		return "", false, invalid(libraryPath(source.Root), err)
	}

	if _, ok := source.Kind.(Writer); !ok {
		return "", false, invalid(source.Root,
			errors.New("this kind of library can't be synced yet"))
	}
	var formats []string
	var settings []SyncSetting
	if syncer, ok := source.Kind.(Syncer); ok {
		formats, settings = syncer.SyncFormats(), syncer.SyncSettings()
	}
	var offer strings.Builder
	if len(formats) > 0 {
		fmt.Fprintf(&offer, "# Files are copied as they are unless this is "+
			"set to one of:\n# %s\n# convert = %s\n",
			strings.Join(formats, ", "), tomlValue(formats[0]))
	}
	if len(settings) > 0 {
		offer.WriteString("\n# [sync]\n")
		for _, s := range settings {
			fmt.Fprintf(&offer, "# %s = %s   # %s\n", s.Name, s.Example, s.Help)
		}
	}
	names, err := copyNames(text)
	if err != nil {
		return "", false, invalid(libraryPath(source.Root), err)
	}

	var out tomlWriter
	out.value("version", int64(version))
	out.value("kind", source.kindName)
	out.value("sync_from", source.Root)
	out.WriteString(offer.String())
	out.WriteString("\n")
	out.WriteString(names)
	path, err := create(root, out.String())
	return path, len(formats) > 0, err
}

// openRoot opens the library whose root is at path, and not one above it.
func openRoot(path string, kinds map[string]Kind) (*Library, error) {
	root, err := resolve(path)
	if err != nil {
		return nil, err
	}
	found, err := exists(libraryPath(root))
	if err != nil && !isNotFolder(err) {
		return nil, invalid(root, err)
	}
	if !found {
		return nil, invalid(root, errors.New("not the root of a library"))
	}
	return load(root, kinds)
}

// copyNames returns [names] of a library.toml as text, with its comments.
func copyNames(text []byte) (string, error) {
	doc, err := tomledit.Parse(bytes.NewReader(text))
	if err != nil {
		return "", err
	}
	out := &tomledit.Document{}
	for _, section := range doc.Sections {
		if section.TableName().Equals(parser.Key{"names"}) {
			out.Sections = append(out.Sections, section)
		}
	}
	// Written as names = {...} or names.path, outside any table.
	if doc.Global != nil {
		global := &tomledit.Section{}
		for _, item := range doc.Global.Items {
			if kv, ok := item.(*parser.KeyValue); ok && kv.Name[0] == "names" {
				global.Items = append(global.Items, kv)
			}
		}
		if len(global.Items) > 0 {
			out.Global = global
		}
	}
	var b bytes.Buffer
	if err := tomledit.Format(&b, out); err != nil {
		return "", err
	}
	return b.String(), nil
}

// newRoot resolves the folder of a new library, which can't be in another one.
func newRoot(start string) (string, error) {
	root, err := resolve(start)
	if err != nil {
		return "", err
	}
	for above := root; ; above = filepath.Dir(above) {
		is, err := exists(libraryPath(above))
		if err != nil {
			return "", invalid(above, err)
		}
		if is {
			return "", invalid(root,
				fmt.Errorf("already in the library %s", above))
		}
		if above == filepath.Dir(above) {
			return root, nil
		}
	}
}

// create writes the library.toml of a new library.
func create(root, text string) (string, error) {
	folder, path := filepath.Join(root, dir), libraryPath(root)
	err := os.Mkdir(folder, 0o755)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return "", invalid(folder, err)
	}
	if err := writeNew(path, text); err != nil {
		return "", err
	}
	return path, errors.Join(flush(folder), flush(root))
}

// LockSynced keeps others out of a synced library: all of them with
// exclusive, and otherwise those that change it. The result lets go of it.
func (l *Library) LockSynced(exclusive bool) (func(), error) {
	if !exclusive {
		g, err := shareItem(l.Root)
		return func() { g.Close() }, err
	}
	g, err := takeItem(l.Root)
	return func() { g.Close() }, err
}
