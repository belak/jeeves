package core

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/text/unicode/norm"
)

// Plan is what would make an item match its lockfile and overrides.
type Plan struct {
	Item    string // the folder, relative to the library
	Changes []Change
	// Unmanaged is the media in the folder that isn't in the lockfile.
	Unmanaged []string
}

// Plan works out the changes to an item. It writes nothing.
func (l *Library) Plan(item string) (*Plan, error) {
	folder := filepath.Join(l.Root, item)
	interrupted, err := exists(filepath.Join(folder, dir, "pending.toml"))
	if err != nil {
		return nil, invalid(folder, errors.Unwrap(err))
	}
	if interrupted {
		return nil, &InterruptedError{Item: item}
	}
	schema := l.Kind.Schema()
	locked, err := readLock(l.Root, item, schema)
	if err != nil {
		return nil, err
	}
	overridden, err := readOverrides(l.Root, locked, schema)
	if err != nil {
		return nil, err
	}
	current, unmanaged, err := l.read(locked)
	if err != nil {
		return nil, err
	}
	desired, err := l.desired(locked.item, overridden)
	if err != nil {
		return nil, invalid(item, err)
	}
	if err := l.checkFree(item, &desired, unmanaged); err != nil {
		return nil, invalid(item, err)
	}
	keepMeasured(schema, &current, &desired)

	plan := &Plan{Item: item, Changes: diff(schema, &current, &desired)}
	for _, name := range unmanaged {
		if l.Kind.IsMedia(name) {
			plan.Unmanaged = append(plan.Unmanaged, name)
		}
	}
	return plan, nil
}

// keepMeasured takes what the files hold of measured fields as desired, since
// nothing measures them yet.
func keepMeasured(schema *Schema, current, desired *Item) {
	for _, def := range schema.Fields {
		if def.Role != RoleMeasured {
			continue
		}
		delete(desired.Fields, def.Name)
		for i := range desired.Files {
			value := current.Value(&current.Files[i], def.Name)
			desired.Files[i].Fields[def.Name] = value
		}
	}
}

// read reads the files that the lockfile names, and also returns the names of
// everything else in the folder.
func (l *Library) read(locked lock) (Item, []string, error) {
	item := locked.item
	found, err := list(filepath.Join(l.Root, item.Path))
	if err != nil {
		return Item{}, nil, err
	}

	var paths []string
	var missing []MissingFile
	for _, file := range item.Files {
		name := norm.NFC.String(file.Name)
		if path, ok := found[name]; ok {
			paths = append(paths, path)
			delete(found, name)
		} else {
			missing = append(missing, MissingFile{file.Key, file.Name})
		}
	}
	unmanaged := slices.Sorted(maps.Keys(found))
	if len(missing) > 0 {
		return Item{}, nil, &MismatchError{item.Path, missing, unmanaged}
	}

	current := Item{Path: norm.NFC.String(item.Path), Fields: Fields{}}
	for i, file := range item.Files {
		data, err := l.readFile(paths[i])
		if err != nil {
			return Item{}, nil, err
		}
		expected := locked.hashes[file.Key]
		if data.HashType != HashUnstable && data.Hash != expected {
			return Item{}, nil, &WrongContentError{
				Path:     filepath.Join(item.Path, file.Name),
				Key:      file.Key,
				Expected: expected,
				Found:    data.Hash,
			}
		}
		current.Files = append(current.Files, File{
			Key:    file.Key,
			Name:   file.Name,
			Fields: data.Fields,
			Extra:  data.Extra,
		})
	}
	return current, unmanaged, nil
}

// readFile reads one managed file, with its hash unless that is unstable.
func (l *Library) readFile(path string) (FileData, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return FileData{}, invalid(path, err)
	}
	// A link is never replaced by a copy of what it points to.
	if !info.Mode().IsRegular() {
		return FileData{}, invalid(path, errors.New("not a regular file"))
	}
	data, err := l.Kind.Read(path)
	if err == nil && data.HashType == HashSlow {
		data.Hash, err = l.Kind.Hash(path)
	}
	if err != nil {
		return FileData{}, invalid(path, err)
	}
	return data, nil
}

// list returns what is in an item's folder by name, apart from Jeeves's own
// folder. The names are in NFC, since some filesystems return them in NFD.
func list(folder string) (map[string]string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, invalid(folder, err)
	}
	found := map[string]string{}
	for _, entry := range entries {
		if entry.Name() != dir {
			path := filepath.Join(folder, entry.Name())
			found[norm.NFC.String(entry.Name())] = path
		}
	}
	return found, nil
}

// desired is what an item should be, from the metadata source's values.
func (l *Library) desired(item Item, o overrides) (Item, error) {
	schema := l.Kind.Schema()
	normalizer, ok := l.Kind.(Normalizer)
	if ok {
		var err error
		settings := schema.settings(l.normalize, o.normalize)
		if item, err = normalizer.Normalize(item, settings); err != nil {
			return Item{}, err
		}
	}
	overrideFields(&item, o)
	if ok {
		item = normalizer.Derive(item)
		// Derive can raise the source's values, but not the user's.
		overrideFields(&item, o)
	}

	for _, def := range schema.Fields {
		if !def.Required {
			continue
		}
		for i := range item.Files {
			if item.Value(&item.Files[i], def.Name) == nil {
				return Item{}, fmt.Errorf("%s: %s is missing",
					item.Files[i].Key, def.Name)
			}
		}
	}
	return item, l.names.apply(&item, o.names)
}

// overrideFields applies the overrides. Those for the item win over the
// lockfile's values for single files, and those for a file win over both.
func overrideFields(item *Item, o overrides) {
	for name, value := range o.item {
		item.Fields[name] = value
		for _, file := range item.Files {
			delete(file.Fields, name)
		}
	}
	for _, file := range item.Files {
		maps.Copy(file.Fields, o.files[file.Key])
	}
}

// checkFree checks that nothing else has the names an item is about to get.
func (l *Library) checkFree(
	item string, desired *Item, unmanaged []string,
) error {
	for _, file := range desired.Files {
		for _, other := range unmanaged {
			if fold(other) == fold(file.Name) {
				return fmt.Errorf("%s needs a name that is taken: %s",
					file.Key, other)
			}
		}
	}

	target := filepath.Join(l.Root, desired.Path)
	taken, err := exists(target)
	if err != nil {
		return err
	}
	if taken && !same(target, filepath.Join(l.Root, item)) {
		return fmt.Errorf("the folder it needs already exists: %s",
			desired.Path)
	}
	for above := parent(desired.Path); above != ""; above = parent(above) {
		if above == item {
			return fmt.Errorf("its folder can't move inside itself: %s",
				desired.Path)
		}
		inside, err := exists(lockPath(filepath.Join(l.Root, above)))
		if err != nil {
			return err
		}
		if inside {
			return fmt.Errorf("the folder it needs is inside another item: %s",
				desired.Path)
		}
	}
	return nil
}
