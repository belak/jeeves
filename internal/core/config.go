package core

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"golang.org/x/text/unicode/norm"
)

// dir is the folder that holds Jeeves's own files.
const dir = ".jeeves"

func libraryPath(root string) string {
	return filepath.Join(root, dir, "library.toml")
}

func lockPath(item string) string {
	return filepath.Join(item, dir, "lock.toml")
}

// Library is a root folder holding one kind of item.
type Library struct {
	Root      string
	Kind      Kind
	kindName  string
	normalize map[string]string
	names     *names
	cache     cache
	// notes remembers a kind's work between planning and verification.
	notes *sync.Map
	// spool holds downloads until they are written.
	spool *spool

	// Synced is nil unless the library is synced from another one.
	Synced *Synced
	// readOnly is set for the library that another one is synced from.
	readOnly bool
	target   *Target // settings of a synced library

	// Progress is told about slow work as it starts, if set. It can be called
	// from several goroutines.
	Progress func(string)
	// Scratch is a folder for clean copies of what is imported, which whoever
	// sets it removes after the import. It is the system's if empty.
	Scratch string
}

// Open finds the library holding the folder start, looking upward from it.
func Open(start string, kinds map[string]Kind) (*Library, error) {
	resolved, err := resolve(start)
	if err != nil {
		return nil, err
	}
	for root := resolved; ; root = filepath.Dir(root) {
		info, err := os.Stat(libraryPath(root))
		if err == nil && info.Mode().IsRegular() {
			return load(root, kinds)
		}
		if root == filepath.Dir(root) {
			return nil, invalid(resolved, errors.New("not inside a library"))
		}
	}
}

// resolve returns the absolute path of something, without symlinks.
func resolve(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", invalid(path, err)
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	var pathError *fs.PathError
	if errors.As(err, &pathError) {
		err = pathError.Err
	}
	if err != nil {
		return "", invalid(path, err)
	}
	return resolved, nil
}

func load(root string, kinds map[string]Kind) (*Library, error) {
	top, err := readSection(libraryPath(root))
	if err != nil {
		return nil, err
	}
	if err := top.checkVersion(); err != nil {
		return nil, err
	}
	err = top.only("version", "kind", "sync_from", "convert", "sync",
		"normalize", "names")
	if err != nil {
		return nil, err
	}
	name, err := top.string("kind")
	if err != nil {
		return nil, err
	}
	kind, ok := kinds[name]
	if !ok {
		return nil, top.error("unknown kind: %s", name)
	}
	synced, target, err := syncSettings(top, kind)
	if err != nil {
		return nil, err
	}

	table, ok, err := top.sub("names")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, top.error("names is missing")
	}
	if err := table.only("path", "file", "ascii"); err != nil {
		return nil, err
	}
	folders, ok := stringList(table.table["path"])
	if !ok || len(folders) == 0 {
		return nil, table.error("path must be a list of templates")
	}
	file, err := table.string("file")
	if err != nil {
		return nil, err
	}
	ascii := false
	if value, ok := table.table["ascii"]; ok {
		if ascii, ok = value.(bool); !ok {
			return nil, table.error("ascii must be true or false")
		}
	}
	compiled, err := newNames(folders, file, ascii, kind.Schema())
	if err != nil {
		return nil, table.error("%w", err)
	}

	normalize, err := normalizeSettings(top, kind.Schema())
	if err != nil {
		return nil, err
	}
	return &Library{
		Root: root, Kind: kind, kindName: name, normalize: normalize,
		names: compiled, cache: userCache(),
		notes:  &sync.Map{},
		spool:  &spool{},
		Synced: synced,
		target: target,
	}, nil
}

func normalizeSettings(
	top section, schema *Schema,
) (map[string]string, error) {
	out := map[string]string{}
	table, ok, err := top.sub("normalize")
	if err != nil || !ok {
		return out, err
	}
	for _, name := range table.keys() {
		value, err := table.string(name)
		if err != nil {
			return nil, err
		}
		if err := schema.checkSetting(name, value); err != nil {
			return nil, table.error("%w", err)
		}
		out[name] = value
	}
	return out, nil
}

// lock is what an item's lock.toml says.
type lock struct {
	item   Item // the metadata source's values, before normalizing
	hashes map[FileKey]ContentHash
}

// parseLock reads a lockfile's table. item is the folder that it belongs to,
// relative to the root.
func parseLock(
	top section, item string, schema *Schema,
) (lock, lockFile, error) {
	var raw lockFile
	out := lock{
		item:   Item{Path: item, Fields: Fields{}},
		hashes: map[FileKey]ContentHash{},
	}
	fail := func(err error) (lock, lockFile, error) { return out, raw, err }
	if err := top.checkVersion(); err != nil {
		return fail(err)
	}
	err := top.only("version", "metadata", "fetched", "item", "file")
	if err != nil {
		return fail(err)
	}
	if raw.metadata, err = top.string("metadata"); err != nil {
		return fail(err)
	}
	if err := top.checkDate("fetched"); err != nil {
		return fail(err)
	}
	raw.fetched = top.table["fetched"]

	files, err := top.files()
	if err != nil {
		return fail(err)
	}
	if len(files) == 0 {
		return fail(top.error("no files are listed"))
	}
	seen := map[string]bool{}
	for _, file := range files {
		name, err := file.string("name")
		if err != nil {
			return fail(err)
		}
		if !isFileName(name) {
			return fail(file.error("name must be a plain file name"))
		}
		if seen[norm.NFC.String(name)] {
			return fail(file.error("another file has the same name"))
		}
		seen[norm.NFC.String(name)] = true
		text, err := file.string("hash")
		if err != nil {
			return fail(err)
		}
		hash, ok := parseContentHash(text)
		if !ok {
			return fail(file.error("hash isn't valid"))
		}
		out.hashes[file.key] = hash
		if _, ok := file.table["metadata_id"]; ok {
			if _, err := file.string("metadata_id"); err != nil {
				return fail(err)
			}
		}
		fields, err := lockFields(
			file.section, schema, "name", "hash", "metadata_id")
		if err != nil {
			return fail(err)
		}
		out.item.Files = append(out.item.Files,
			File{Key: file.key, Name: name, Fields: fields})
		raw.files = append(raw.files, lockEntry{file.key, file.table})
	}

	table, ok, err := top.sub("item")
	if err != nil || !ok {
		return fail(err)
	}
	raw.item = table.table
	if out.item.Fields, err = lockFields(table, schema); err != nil {
		return fail(err)
	}
	return fail(table.noFileFields(schema, out.item.Fields))
}

func lockFields(s section, schema *Schema, skip ...string) (Fields, error) {
	fields, err := s.fields(schema,
		[]Role{RoleStored, RoleSource, RoleID, RoleUnwritten}, skip...)
	maps.DeleteFunc(fields, func(_ string, v Value) bool { return isEmpty(v) })
	return fields, err
}

// isFileName says whether a name stays inside the folder it is joined to, and
// isn't Jeeves's own in any letter case.
func isFileName(name string) bool {
	return !slices.Contains([]string{"", ".", ".."}, name) &&
		!strings.EqualFold(name, dir) &&
		!strings.ContainsAny(name, "/\\\x00")
}

// overrides is what an item's overrides.toml says. An empty value clears the
// field.
type overrides struct {
	item      Fields
	files     map[FileKey]Fields
	normalize map[string]string
	names     nameOverrides
}

// nameOverrides are values that only the name templates see.
type nameOverrides struct {
	item  Fields
	files map[FileKey]Fields // these win over the item's
}

// nameRoles are the roles of the fields that templates see.
var nameRoles = []Role{
	RoleStored, RoleDerived, RoleNameOnly, RoleUnwritten,
}

// readOverrides reads the overrides of the item that the lock belongs to. The
// text is nil if it has none.
func readOverrides(
	path string, text []byte, l lock, schema *Schema,
) (overrides, error) {
	out := overrides{
		files: map[FileKey]Fields{},
		names: nameOverrides{files: map[FileKey]Fields{}},
	}
	if text == nil {
		return out, nil
	}
	top, err := parseSection(path, text)
	if err != nil {
		return out, err
	}
	if err := top.only("item", "file", "normalize"); err != nil {
		return out, err
	}
	if out.normalize, err = normalizeSettings(top, schema); err != nil {
		return out, err
	}
	item, ok, err := top.sub("item")
	if err != nil {
		return out, err
	}
	if ok {
		out.item, out.names.item, err = item.overrides(schema)
		if err != nil {
			return out, err
		}
		if err := item.noFileFields(schema, out.item); err != nil {
			return out, err
		}
		if err := item.noFileFields(schema, out.names.item); err != nil {
			return out, err
		}
	}

	files, err := top.files()
	if err != nil {
		return out, err
	}
	for _, file := range files {
		if _, ok := l.hashes[file.key]; !ok {
			return out, file.error("no such file in the lockfile")
		}
		fields, names, err := file.overrides(schema)
		if err != nil {
			return out, err
		}
		out.files[file.key] = fields
		if names != nil {
			out.names.files[file.key] = names
		}
	}
	return out, nil
}

// overrides reads the table of an item or a file, and the path table in it,
// whose values only the name templates see.
func (s section) overrides(schema *Schema) (fields, names Fields, err error) {
	path, ok, err := s.sub("path")
	if err != nil {
		return nil, nil, err
	}
	if ok {
		if names, err = path.fields(schema, nameRoles); err != nil {
			return nil, nil, err
		}
	}
	fields, err = s.fields(schema, []Role{RoleStored, RoleUnwritten}, "path")
	return fields, names, err
}
