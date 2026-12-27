package core

// Adding new items. One is put together in a staging folder in the library's
// .jeeves, checked there, and then moved into place in one step.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// noMetadata is the lockfile's metadata for an item without an entry.
const noMetadata = "none"

// lengthTolerance is how far a file's length may be from its part's without a
// warning.
const lengthTolerance = 3 * time.Second

// importDir holds the items that are being imported, relative to the library.
var importDir = filepath.Join(dir, "import")

// Draft is an input with its values, from which an import can be planned as
// often as the overrides change.
type Draft struct {
	library *Library
	input   *Input
	// lock has no real hashes, and names its files after their keys.
	lock  lockFile
	order []int // which input file each of the lockfile's is
	// Overrides is the text of the new item's overrides.toml, or nil.
	Overrides []byte

	edited   bool
	lengths  []LengthGap
	absent   []FileKey
	warnings []string
}

// LengthGap is a file whose length differs from its part's.
type LengthGap struct {
	Key         FileKey
	File, Entry time.Duration
}

// Import is an item to be added, for review.
type Import struct {
	// Target is where the item goes, relative to the library.
	Target string
	// Changes lead from what the input holds to what the item will.
	Changes  []Change
	Lengths  []LengthGap
	Absent   []FileKey // parts of the entry that no file is
	Warnings []string

	library   *Library
	input     *Input
	lock      lockFile
	order     []int
	overrides []byte
	desired   Item
}

// Match drafts the import of an input as an entry of the metadata source.
func (l *Library) Match(input *Input, entry Entry) (*Draft, error) {
	source, err := l.Source()
	if err != nil {
		return nil, err
	}
	assigned, doubts := source.Assign(input.files, entry.Parts)
	fileOf := map[int]int{}
	var unmatched []string
	for file, part := range assigned {
		_, taken := fileOf[part]
		switch {
		case part < 0:
			unmatched = append(unmatched, input.files[file].Name)
		case taken:
			return nil, invalid(input.dir, errors.New(
				"two files were matched to one part of the entry"))
		default:
			fileOf[part] = file
		}
	}
	if len(unmatched) > 0 {
		return nil, &UnmatchedError{ID: entry.ID, Files: unmatched}
	}

	year, month, day := time.Now().UTC().Date()
	draft := &Draft{library: l, input: input, warnings: doubts, lock: lockFile{
		metadata: entry.ID,
		fetched:  toml.LocalDate{Year: year, Month: int(month), Day: day},
		item:     tomlFields(entry.Fields),
	}}
	for p, part := range entry.Parts {
		file, ok := fileOf[p]
		if !ok {
			draft.absent = append(draft.absent, part.Key)
			continue
		}
		draft.add(file, part.Key, part.ID, part.Fields)
		length := input.files[file].Length
		switch {
		case part.Length == 0:
			draft.checkCut(file)
		case length != 0 &&
			max(length-part.Length, part.Length-length) > lengthTolerance:
			draft.lengths = append(draft.lengths,
				LengthGap{part.Key, length, part.Length})
		}
	}
	return draft, nil
}

// Unmatched drafts the import of an input without an entry. The values of its
// files become overrides.
func (l *Library) Unmatched(input *Input) (*Draft, error) {
	source, err := l.Source()
	if err != nil {
		return nil, err
	}
	described, err := source.Describe(input.files)
	if err != nil {
		return nil, invalid(input.dir, err)
	}
	schema := l.Kind.Schema()
	item := Fields{}
	for _, def := range schema.Fields {
		// A value of the wrong type can't be kept, which the review shows.
		for _, file := range described {
			value := file.Fields[def.Name]
			ok := def.Role == RoleStored && !isEmpty(value)
			if ok {
				_, err := def.parse(tomlAny(value))
				ok = err == nil
			}
			if !ok {
				delete(file.Fields, def.Name)
			}
		}
		if def.Scope == ScopeFile || len(described) == 0 {
			continue
		}
		first, shared := described[0].Fields[def.Name]
		for _, file := range described {
			shared = shared && valuesEqual(file.Fields[def.Name], first)
		}
		if shared {
			item[def.Name] = first
			for _, file := range described {
				delete(file.Fields, def.Name)
			}
		}
	}

	draft := &Draft{
		library: l, input: input, lock: lockFile{metadata: noMetadata},
	}
	var text tomlWriter
	write := func(fields Fields, table string, key ...string) {
		if len(fields) == 0 {
			return
		}
		text.table(table, key...)
		for _, def := range schema.Fields {
			if value, ok := fields[def.Name]; ok {
				text.value(def.Name, tomlAny(value))
			}
		}
	}
	write(item, "item")
	for i, file := range described {
		draft.add(i, file.Key, "", nil)
		draft.checkCut(i)
		write(file.Fields, "file", string(file.Key))
	}
	draft.Overrides = []byte(strings.TrimPrefix(text.String(), "\n"))
	return draft, nil
}

// add lists an input file in the lockfile.
func (d *Draft) add(file int, key FileKey, id string, fields Fields) {
	table := tomlFields(fields)
	// The real name and hash are those of the copy.
	table["name"] = string(key) + extension(d.input.files[file].Name)
	table["hash"] = "none:00"
	if id != "" {
		table["metadata_id"] = id
	}
	d.lock.files = append(d.lock.files, lockEntry{key, table})
	d.order = append(d.order, file)
}

// checkCut warns about a file that could be cut short, if no length of an
// entry would show it.
func (d *Draft) checkCut(file int) {
	if d.input.media[file].maybeCut {
		d.warnings = append(d.warnings, fmt.Sprintf(
			"can't tell whether %s is complete", d.input.files[file].Name))
	}
}

// tomlAny is a value as go-toml decodes it.
func tomlAny(value Value) any {
	switch v := value.(type) {
	case Text:
		return string(v)
	case Int:
		return int64(v)
	case Bool:
		return bool(v)
	case List:
		out := make([]any, len(v))
		for i, s := range v {
			out[i] = s
		}
		return out
	}
	panic(fmt.Sprintf("unknown value: %T", value))
}

func tomlFields(fields Fields) map[string]any {
	out := map[string]any{}
	for name, value := range fields {
		out[name] = tomlAny(value)
	}
	return out
}

// EditorText is the overrides as Edit shows them.
func (d *Draft) EditorText() ([]byte, error) {
	locked, o, err := d.read()
	if err != nil {
		return nil, err
	}
	// Files are labelled with their new names, if they can be named yet.
	names := map[FileKey]string{}
	for i, file := range locked.item.Files {
		names[file.Key] = d.input.files[d.order[i]].Name
	}
	if _, now, err := d.library.resolve(clone(locked.item), o); err == nil &&
		d.library.names.apply(&now, o.names) == nil {
		for _, file := range now.Files {
			names[file.Key] = file.Name
		}
	}
	text, err := d.library.annotate(
		d.Overrides, d.lock.metadata, locked.item, o, names)
	if err != nil {
		return nil, invalid(d.input.dir, err)
	}
	return text, nil
}

// Edit takes what the user saved, where shown is what the editor had. It
// returns false if the overrides are what they were.
func (d *Draft) Edit(shown, saved []byte) (bool, error) {
	text, changed, err := edited("overrides.toml", shown, saved)
	if err != nil || !changed {
		return false, err
	}
	before := d.Overrides
	d.Overrides = text
	if len(bytes.TrimSpace(text)) == 0 {
		d.Overrides = nil
	}
	if _, _, err := d.read(); err != nil {
		d.Overrides = before
		return false, err
	}
	d.edited = true
	return true, nil
}

// Edited says whether the user changed the overrides.
func (d *Draft) Edited() bool { return d.edited }

// read reads the lockfile and overrides as fix will read them.
func (d *Draft) read() (lock, overrides, error) {
	schema := d.library.Kind.Schema()
	top, err := parseSection("lock.toml", d.lock.encode(schema))
	if err != nil {
		return lock{}, overrides{}, err
	}
	locked, _, err := parseLock(top, importDir, schema)
	if err != nil {
		return lock{}, overrides{}, err
	}
	o, err := readOverrides("overrides.toml", d.Overrides, locked, schema)
	return locked, o, err
}

// Plan works out the new item, from the input as it was read and the overrides
// as they are now. It writes nothing.
func (d *Draft) Plan() (*Import, error) {
	l := d.library
	schema := l.Kind.Schema()
	locked, o, err := d.read()
	if err != nil {
		return nil, err
	}
	desired, err := l.desired(locked.item, o)
	if err != nil {
		return nil, &OverridableError{invalid(d.input.dir, err)}
	}
	desired.Path, err = settle(l.Root, importDir, desired.Path)
	if err != nil {
		return nil, err
	}
	// Names that the other files of the input take.
	var beside []string
	for _, other := range d.input.others {
		name, _, _ := strings.Cut(other.name, "/")
		beside = append(beside, name)
	}
	if err := l.checkFree(importDir, &desired, beside); err != nil {
		return nil, &OverridableError{invalid(d.input.dir, err)}
	}
	if err := l.checkTarget(desired.Path); err != nil {
		return nil, err
	}

	current := Item{Path: desired.Path, Fields: Fields{}}
	for i, file := range d.order {
		current.Files = append(current.Files, File{
			Key:    desired.Files[i].Key,
			Name:   d.input.files[file].Name,
			Fields: d.input.files[file].Fields,
			Extra:  d.input.media[file].extra,
		})
	}
	keepMeasured(schema, &current, &desired)

	var warnings []string
	for _, name := range d.input.hidden {
		warnings = append(warnings, "not copied, since it is hidden: "+name)
	}
	warnings = append(warnings, d.input.warnings...)
	return &Import{
		Target:    desired.Path,
		Changes:   diff(schema, &current, &desired),
		Lengths:   d.lengths,
		Absent:    d.absent,
		Warnings:  append(warnings, d.warnings...),
		library:   l,
		input:     d.input,
		lock:      d.lock,
		order:     d.order,
		overrides: d.Overrides,
		desired:   desired,
	}, nil
}

// checkTarget refuses a folder for a new item that is taken, also by a name
// that only differs in letter case or Unicode form.
func (l *Library) checkTarget(target string) error {
	above := parent(target)
	entries, err := os.ReadDir(filepath.Join(l.Root, above))
	if errors.Is(err, fs.ErrNotExist) || isNotFolder(err) {
		return nil
	}
	if err != nil {
		return invalid(filepath.Join(l.Root, above), err)
	}
	for _, entry := range entries {
		if fold(entry.Name()) == fold(filepath.Base(target)) {
			return taken(filepath.Join(above, entry.Name()))
		}
	}
	return nil
}

func taken(folder string) error {
	err := errors.New("the folder it needs already exists")
	return &OverridableError{invalid(folder, err)}
}

// lockLibrary keeps other imports from changing the staging folders, or moving
// an item into place, until the guard is closed. It returns false if the
// filesystem has no locks.
func (l *Library) lockLibrary() (guard, bool, error) {
	g, err := openGuard(l.Root)
	if err != nil {
		return guard{}, false, err
	}
	err = unix.Flock(int(g.folder.Fd()), unix.LOCK_EX)
	if err != nil && !unsupported(err) {
		g.Close()
		return guard{}, false, invalid(g.folder.Name(), err)
	}
	return g, err == nil, nil
}

// stage makes a new staging folder, relative to the library, and holds it.
// What dead runs left is cleared first.
func (l *Library) stage() (string, guard, error) {
	library, locks, err := l.lockLibrary()
	if err != nil {
		return "", guard{}, err
	}
	defer library.Close()
	folder := filepath.Join(l.Root, importDir)
	if err := os.Mkdir(folder, 0o755); err != nil &&
		!errors.Is(err, fs.ErrExist) {
		return "", guard{}, invalid(folder, err)
	}
	info, err := os.Lstat(folder)
	if err == nil && !info.IsDir() {
		err = errors.New("not a folder")
	}
	if err != nil {
		return "", guard{}, invalid(folder, err)
	}
	// Without locks, there is no telling which runs are dead.
	if locks {
		if err := clearDead(folder); err != nil {
			return "", guard{}, err
		}
	}

	full, err := os.MkdirTemp(folder, "*")
	if err != nil {
		return "", guard{}, invalid(folder, err)
	}
	staged := filepath.Join(importDir, filepath.Base(full))
	if err := openUp(full); err != nil {
		return "", guard{}, invalid(full, err)
	}
	g, err := takeItem(full)
	return staged, g, err
}

// openUp makes a .jeeves folder in a temporary one, and gives that the same
// permissions, since it becomes the item's folder.
func openUp(folder string) error {
	meta := filepath.Join(folder, dir)
	if err := os.Mkdir(meta, 0o755); err != nil {
		return err
	}
	// What the umask and the folders above left of them.
	info, err := os.Stat(meta)
	if err != nil {
		return err
	}
	return os.Chmod(folder, info.Mode()&(fs.ModePerm|fs.ModeSetgid))
}

// clearDead removes the staging folders that no run holds.
func clearDead(folder string) error {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return invalid(folder, err)
	}
	for _, entry := range entries {
		staged := filepath.Join(folder, entry.Name())
		g, err := openGuard(staged)
		if err == nil {
			err = unix.Flock(int(g.folder.Fd()), unix.LOCK_EX|unix.LOCK_NB)
			if err != nil {
				g.Close()
				continue
			}
		} else if !errors.Is(err, fs.ErrNotExist) && !isNotFolder(err) {
			return err
		}
		err = os.RemoveAll(staged)
		if g.folder != nil {
			g.Close()
		}
		if err != nil {
			return invalid(staged, err)
		}
	}
	return nil
}

// Run adds the item to the library, and returns its path. A run that is cut
// short leaves either all of it or none.
func (i *Import) Run() (string, error) {
	l := i.library
	staged, g, err := l.stage()
	if err != nil {
		return "", err
	}
	defer g.Close()
	// Its name is free for others once the item has moved.
	moved := false
	defer func() { l.unstage(staged, moved) }()

	hashes, err := i.build(staged)
	if err != nil {
		return "", err
	}
	if moved, err = i.publish(staged); err != nil {
		return "", err
	}
	l.cache.save(filepath.Join(l.Root, i.Target), hashes.cached(l, i.Target))
	return i.Target, nil
}

// unstage removes the staging folder, unless the item moved out of it. It is
// best effort, since the next import clears it too.
func (l *Library) unstage(staged string, moved bool) {
	library, _, err := l.lockLibrary()
	if err != nil {
		return
	}
	defer library.Close()
	if !moved {
		_ = os.RemoveAll(filepath.Join(l.Root, staged))
	}
	// Only if no other import is using it.
	_ = os.Remove(filepath.Join(l.Root, importDir))
}

// slowHashes are those worth caching, by file name.
type slowHashes map[string]ContentHash

// cached is the cache's entry for the files where they now are.
func (h slowHashes) cached(l *Library, item string) entries {
	out := entries{}
	for name, hash := range h {
		stat, err := statFile(filepath.Join(l.Root, item, name))
		if err == nil {
			out.set(norm.NFC.String(name), stat, hash)
		}
	}
	return out
}

// build puts the item together in the staging folder, and checks it.
func (i *Import) build(staged string) (slowHashes, error) {
	l := i.library
	source, err := l.Source()
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(l.Root, staged)
	if err := createStaging(folder); err != nil {
		return nil, err
	}
	// Filled in for this run only, so that the plan stays as it was.
	lock := i.lock
	lock.files = nil
	slow := slowHashes{}
	for n := range i.desired.Files {
		file := &i.desired.Files[n]
		input, media := i.input.files[i.order[n]], i.input.media[i.order[n]]
		from := i.input.path(input.Name)
		to := filepath.Join(folder, file.Name)
		if err := copyInput(from, to, media.stat); err != nil {
			return nil, err
		}
		runPoint("copied", to)
		if _, err := source.Verify(to); err != nil {
			return nil, invalid(from, err)
		}
		// The changes that were approved are from what was read then.
		data, isSlow, err := readHashed(l.Kind, to)
		if err != nil {
			return nil, renamed(err, from)
		}
		if !reflect.DeepEqual(data.Fields, input.Fields) ||
			!reflect.DeepEqual(data.Extra, media.extra) ||
			data.Hash != media.hash {
			return nil, &ChangedError{from}
		}
		stat, err := statFile(to)
		if err != nil {
			return nil, err
		}
		found := foundFile{key: file.Key, path: to, stat: stat, hash: data.Hash}
		if err := l.replace(
			&i.desired, file, found, stagingDir(folder)); err != nil {
			return nil, renamed(err, from)
		}
		if isSlow {
			slow[file.Name] = data.Hash
		}
		table := map[string]any{}
		for name, value := range i.lock.files[n].table {
			table[name] = value
		}
		table["name"], table["hash"] = file.Name, string(data.Hash)
		lock.files = append(lock.files, lockEntry{file.Key, table})
	}

	for _, other := range i.input.others {
		to := filepath.Join(folder, other.name)
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return nil, invalid(filepath.Dir(to), err)
		}
		err := copyInput(i.input.path(other.name), to, other.stat)
		if err != nil {
			return nil, err
		}
		// Logs and cue sheets say when a rip was made. Best effort, since
		// not every filesystem can keep it.
		modified := time.Unix(other.stat.modified.Unix())
		_ = os.Chtimes(to, time.Time{}, modified)
	}

	text := lock.encode(l.Kind.Schema())
	if err := writeSmall(folder, lockPath(folder), text); err != nil {
		return nil, err
	}
	if i.overrides != nil {
		file := filepath.Join(folder, dir, "overrides.toml")
		if err := writeSmall(folder, file, i.overrides); err != nil {
			return nil, err
		}
	}
	if err := clearStaging(folder); err != nil {
		return nil, err
	}
	runPoint("staged", folder)
	return slow, i.checkSettled(staged)
}

// checkSettled makes sure that the staged item is what was approved, and that
// fix would only have to move it into place.
func (i *Import) checkSettled(staged string) error {
	// Nothing about a staging folder is worth caching.
	uncached := *i.library
	uncached.cache = cache{}
	if err := i.library.checkTarget(i.Target); err != nil {
		return err
	}
	plan, err := uncached.plan(staged)
	if err != nil {
		return err
	}
	schema := i.library.Kind.Schema()
	move := []Change{Rename{From: norm.NFC.String(staged), To: i.Target}}
	// The changes are those from the files to what the lockfile says, so that
	// has to be what was approved too.
	if !reflect.DeepEqual(plan.Changes, move) ||
		len(diff(schema, &i.desired, &plan.desired)) > 0 {
		return invalid(i.input.dir, errors.New(
			"the copy isn't what the review showed, so nothing was imported"))
	}
	return nil
}

// renamed makes an error about a copy name the input file instead.
func renamed(err error, input string) error {
	var problem *InvalidError
	if errors.As(err, &problem) {
		return invalid(input, problem.Err)
	}
	return err
}

// copyInput copies a file of the input that hasn't changed since it was read,
// and checks that the copy reads back the same.
func copyInput(from, to string, read fileStat) error {
	unchanged := func() error {
		if stat, err := statFile(from); err != nil || stat != read {
			return &ChangedError{from}
		}
		return nil
	}
	if err := unchanged(); err != nil {
		return err
	}
	if err := copyChecked(from, to); err != nil {
		return err
	}
	runPoint("copying", from)
	return unchanged()
}

// publish moves a finished item into place without replacing anything.
func (i *Import) publish(staged string) (moved bool, err error) {
	l := i.library
	from := filepath.Join(l.Root, staged)
	if err := flushFolders(from); err != nil {
		return false, err
	}
	library, _, err := l.lockLibrary()
	if err != nil {
		return false, err
	}
	defer library.Close()
	if err := checkParents(l.Root, i.Target); err != nil {
		return false, invalid(filepath.Join(l.Root, i.Target), err)
	}

	// The folders above it, and those of them that weren't there.
	var made []string
	renamed := false
	defer func() {
		for n := len(made) - 1; n >= 0 && !renamed; n-- {
			_ = os.Remove(made[n])
		}
	}()
	above := l.Root
	for name := range strings.SplitSeq(path.Dir(i.Target), "/") {
		if name == "." {
			break
		}
		above = filepath.Join(above, name)
		err := os.Mkdir(above, 0o755)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return false, invalid(above, err)
		}
		made = append(made, above)
		if err := flush(filepath.Dir(above)); err != nil {
			return false, err
		}
	}
	if err := l.checkTarget(i.Target); err != nil {
		return false, err
	}
	target := filepath.Join(l.Root, i.Target)
	runPoint("moving", target)
	err = renameNew(from, target)
	if errors.Is(err, fs.ErrExist) {
		return false, taken(i.Target)
	}
	if err != nil {
		return false, err
	}
	renamed = true
	runPoint("moved", from)
	if err := errors.Join(
		flush(filepath.Dir(target)), flush(filepath.Dir(from))); err != nil {
		return true, fmt.Errorf(
			"%s was added, but may not be on the disk yet: %w",
			escape(i.Target), err)
	}
	return true, nil
}

// flushFolders flushes a folder and those below it. Their files have been
// already.
func flushFolders(root string) error {
	return filepath.WalkDir(root,
		func(path string, d fs.DirEntry, err error) error {
			if err != nil || !d.IsDir() {
				return err
			}
			return flush(path)
		})
}
