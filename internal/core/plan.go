package core

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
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
	// Warnings are about what the changes don't settle.
	Warnings []string
	// Unused is what lost to a file that is added.
	Unused []Unused

	// asked is what the metadata source gave for this plan.
	asked asked

	// content has the bytes of the Data that the changes add.
	content Content

	// What the changes were worked out from, and what they lead to. after
	// holds a new lockfile and overrides to save, if there are any.
	texts   texts
	after   *texts
	desired Item
	files   []foundFile // in the order of desired's
	// names are the overrides for templates.
	names nameOverrides
}

// texts are an item's lockfile and overrides as they are on disk.
type texts struct {
	lock, overrides []byte // overrides is nil if there are none
}

func (t texts) equal(other texts) bool {
	return bytes.Equal(t.lock, other.lock) &&
		bytes.Equal(t.overrides, other.overrides) &&
		(t.overrides == nil) == (other.overrides == nil)
}

func overridesPath(item string) string {
	return filepath.Join(item, dir, "overrides.toml")
}

// readItem reads the lockfile and overrides of an item that isn't interrupted.
func (l *Library) readItem(item string) (texts, error) {
	folder := filepath.Join(l.Root, item)
	g, err := shareItem(folder)
	if err != nil {
		return texts{}, err
	}
	defer g.Close()
	if err := checkInterrupted(folder, item); err != nil {
		return texts{}, err
	}
	return readTexts(folder)
}

func checkInterrupted(folder, item string) error {
	interrupted, err := exists(pendingPath(folder))
	if err == nil && !interrupted {
		interrupted, err = exists(nextPath(folder))
	}
	if err != nil {
		return invalid(folder, errors.Unwrap(err))
	}
	if interrupted {
		return &InterruptedError{Item: item}
	}
	return nil
}

// parseLock reads the text of an item's lockfile.
func (l *Library) parseLock(item string, text []byte) (lock, lockFile, error) {
	top, err := parseSection(lockPath(filepath.Join(l.Root, item)), text)
	if err != nil {
		return lock{}, lockFile{}, err
	}
	return parseLock(top, item, l.Kind.Schema())
}

// foundFile is a managed file as it was when read.
type foundFile struct {
	key  FileKey
	path string
	stat fileStat
	hash ContentHash // the lockfile's, unless the file was edited
	slow bool        // whether the hash is worth caching
	// recalled is set if the hash came from the cache.
	recalled bool
	identity FileIdentity
}

func readTexts(folder string) (texts, error) {
	var out texts
	var err error
	if out.lock, err = os.ReadFile(lockPath(folder)); err != nil {
		return out, invalid(lockPath(folder), err)
	}
	path := overridesPath(folder)
	if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if out.overrides, err = os.ReadFile(path); err != nil {
		return out, invalid(path, err)
	}
	return out, nil
}

// Plan works out the changes to an item. It only writes to the cache. Several
// items can be planned at once.
func (l *Library) Plan(item string) (*Plan, error) {
	g, err := shareItem(filepath.Join(l.Root, item))
	if err != nil {
		return nil, err
	}
	defer g.Close()
	return l.plan(item)
}

// plan does the work of Plan for a caller that has the item's guard.
func (l *Library) plan(item string) (*Plan, error) {
	return l.planWith(item, nil, asked{})
}

// planWith plans as if the item's lockfile and overrides were after, unless
// that is nil, with what the metadata source gave, if it was asked.
func (l *Library) planWith(
	item string, after *texts, got asked,
) (*Plan, error) {
	folder := filepath.Join(l.Root, item)
	if err := checkInterrupted(folder, item); err != nil {
		return nil, err
	}
	schema := l.Kind.Schema()
	read, err := readTexts(folder)
	if err != nil {
		return nil, err
	}
	use := read
	if after != nil {
		if err := checkPlain(folder); err != nil {
			return nil, err
		}
		use = *after
	}
	locked, raw, err := l.parseLock(item, use.lock)
	if err != nil {
		return nil, err
	}
	overridden, err := readOverrides(
		overridesPath(folder), use.overrides, locked, schema)
	if err != nil {
		return nil, err
	}
	current, files, others, err := l.read(locked)
	if err != nil {
		return nil, err
	}
	saved := locked.hashes
	if after != nil {
		onDisk, _, err := l.parseLock(item, read.lock)
		if err != nil {
			return nil, err
		}
		saved = onDisk.hashes
	}
	if text := l.renew(locked, raw, files); text != nil {
		if err := checkPlain(folder); err != nil {
			return nil, err
		}
		after = &texts{lock: text, overrides: use.overrides}
	}
	desired, warnings, err := l.desired(locked.item, overridden)
	if err != nil {
		return nil, invalid(item, err)
	}
	desired.Path, err = settle(l.Root, item, desired.Path)
	if err != nil {
		return nil, err
	}
	unmanaged := slices.Sorted(maps.Keys(others))
	if err := l.checkFree(item, &desired, unmanaged); err != nil {
		return nil, invalid(item, err)
	}
	var paths []string
	var identities []FileIdentity
	for _, file := range files {
		identities = append(identities, file.identity)
		paths = append(paths, file.path)
	}
	settings := schema.settings(l.normalize, overridden.normalize)
	completion, err := l.complete(&desired, item, Folder{
		Current: current.Files, Paths: paths, Identities: identities, Others: others,
		Offered: got.offer, Unavailable: got.err != nil,
	}, settings)
	if err != nil {
		return nil, err
	}

	changes := append(diff(schema, &current, &desired),
		editedFiles(saved, files)...)
	if err := l.checkWritable(changes, &desired, files); err != nil {
		return nil, err
	}
	for _, file := range completion.Files {
		changes = append(changes, Add(file))
	}
	plan := &Plan{
		Item:     item,
		Changes:  changes,
		Warnings: append(warnings, completion.Warnings...),
		Unused:   completion.Unused,
		asked:    got,
		content:  completion.Content,
		texts:    read,
		after:    after,
		desired:  desired,
		files:    files,
		names:    overridden.names,
	}
	for _, name := range unmanaged {
		if l.Kind.IsMedia(name) {
			plan.Unmanaged = append(plan.Unmanaged, name)
		}
	}
	return plan, nil
}

// checkWritable asks the kind whether it can write the files that change.
func (l *Library) checkWritable(
	changes []Change, desired *Item, files []foundFile,
) error {
	checker, ok := l.Kind.(Checker)
	if !ok {
		return nil
	}
	written := rewritten(changes, desired.Files)
	for i, file := range files {
		if !written[file.key] {
			continue
		}
		err := checker.Check(file.path,
			effective(l.Kind.Schema(), desired, i))
		if err != nil {
			return invalid(file.path, err)
		}
	}
	return nil
}

// read reads the files that the lockfile names, and also returns everything
// else in the folder, by name.
func (l *Library) read(
	locked lock,
) (Item, []foundFile, map[string]string, error) {
	item := locked.item
	found, err := list(filepath.Join(l.Root, item.Path))
	if err != nil {
		return Item{}, nil, nil, err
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
	if len(missing) > 0 {
		unmanaged := slices.Sorted(maps.Keys(found))
		return Item{}, nil, nil, &MismatchError{item.Path, missing, unmanaged}
	}

	current := Item{Path: norm.NFC.String(item.Path), Fields: Fields{}}
	var files []foundFile
	folder := filepath.Join(l.Root, item.Path)
	known := l.cache.load(folder)
	// Kept even if a later file fails, since they were slow to calculate.
	calculated := false
	defer func() {
		if calculated {
			l.cache.save(folder, known)
		}
	}()
	for i, file := range item.Files {
		// Taken first, so that a change while reading is noticed.
		stat, err := statFile(paths[i])
		if err != nil {
			return Item{}, nil, nil, err
		}
		data, err := l.Kind.Read(paths[i])
		if err != nil {
			return Item{}, nil, nil, invalid(paths[i], err)
		}
		expected := locked.hashes[file.Key]
		slow := data.HashType == HashSlow
		recalled := false
		if slow {
			name := norm.NFC.String(filepath.Base(paths[i]))
			// One that would be an error is calculated again.
			data.Hash, recalled = known.get(name, stat)
			if recalled = recalled && data.Hash == expected; !recalled {
				if data.Hash, err = l.Kind.Hash(paths[i]); err != nil {
					return Item{}, nil, nil, invalid(paths[i], err)
				}
				known.set(name, stat, data.Hash)
				calculated = true
			}
		}
		hash := expected
		if data.HashType != HashUnstable && data.Hash != expected {
			hash = data.Hash
		}
		files = append(files, foundFile{
			file.Key, paths[i], stat, hash, slow, recalled, data.identity()})
		if hash != expected &&
			!l.Kind.Schema().sameID(data.Fields, file.Fields) {
			return Item{}, nil, nil, &WrongContentError{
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
	return current, files, found, nil
}

// readFile reads a file, with its hash unless that is unstable.
func (l *Library) readFile(path string) (FileData, error) {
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

// resolve applies the tidy-up rules and overrides to the metadata source's
// values. It returns the values after the rules alone too, and what the rules
// warn about.
func (l *Library) resolve(
	item Item, o overrides,
) (source, now Item, warnings []Warning, err error) {
	ids := l.Kind.Schema().ids(item)
	normalizer, ok := l.Kind.(Normalizer)
	if ok {
		settings := l.Kind.Schema().settings(l.normalize, o.normalize)
		item, warnings, err = normalizer.Normalize(item, settings)
		if err != nil {
			return Item{}, Item{}, nil, err
		}
	}
	source = item
	item = clone(item)
	overrideFields(&item, o)
	if ok {
		item = normalizer.Derive(item)
		// Derive can raise the source's values, but not the user's.
		overrideFields(&item, o)
	}
	l.Kind.Schema().keepIDs(&item, ids)
	return source, item, warnings, nil
}

// desired is what an item should be, from the metadata source's values, and
// warnings about those that no override replaces.
func (l *Library) desired(item Item, o overrides) (Item, []string, error) {
	schema := l.Kind.Schema()
	_, item, found, err := l.resolve(item, o)
	if err != nil {
		return Item{}, nil, err
	}
	var warnings []string
	for _, w := range found {
		_, above := o.item[w.Field]
		_, here := o.files[w.File][w.Field]
		switch {
		case above || here:
		case w.File == "":
			warnings = append(warnings, w.Text)
		default:
			warnings = append(warnings, string(w.File)+": "+w.Text)
		}
	}

	for _, def := range schema.Fields {
		if !def.Required {
			continue
		}
		for i := range item.Files {
			if item.Value(&item.Files[i], def.Name) == nil {
				return Item{}, nil, fmt.Errorf("%s: %s is missing",
					item.Files[i].Key, def.Name)
			}
		}
	}
	err = l.names.apply(&item, o.names)
	return item, warnings, err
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

	if err := checkParents(l.Root, desired.Path); err != nil {
		return err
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
