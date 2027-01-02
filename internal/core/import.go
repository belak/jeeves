package core

// Adding new items. One is put together in a staging folder in the library's
// .jeeves, checked there, and then moved into place in one step.

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	formats   []ArchiveFormat // in lockfile order

	edited bool
	// asked is what the metadata source gave, once it was asked.
	asked    *asked
	lengths  []LengthGap
	absent   []FileKey
	having   string
	warnings []string

	// into is the item that the files are added to, whose files come first in
	// lock. order and formats are only about the new ones.
	into *existing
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
	// Adds says that the item exists, and gets more files.
	Adds bool
	// Changes lead from what the input holds to what the item will.
	Changes []Change
	Lengths []LengthGap
	Absent  []FileKey // parts of the entry that no file is
	// Having is such as "3 of 41 books", for an entry that is normal to have
	// only a part of.
	Having   string
	Warnings []string
	// Unused is what lost to a file that is added.
	Unused []Unused

	library   *Library
	input     *Input
	lock      lockFile
	order     []int
	formats   []ArchiveFormat
	overrides []byte
	desired   Item
	// added is what the import makes besides the input's files.
	added Completion

	// into is set if the item exists. lock then starts with the files that it
	// has, existed of them, and the rest here is only about the new ones.
	into    *existing
	existed int
	// adopted are new files that an import that was cut short put in place.
	adopted map[int]string

	// Transforms describes the transformations shown in the review.
	Transforms []ArchiveReview
	// Saved is how many bytes smaller Run made those, if at all.
	Saved int64
}

// ArchiveReview describes a group of files transformed in the same way.
type ArchiveReview struct {
	Description string
	Files       []string // their new names
}

// Match drafts the import of an input as an entry of the metadata source.
func (l *Library) Match(input *Input, entry Entry) (*Draft, error) {
	source, err := l.Source()
	if err != nil {
		return nil, err
	}
	collector, collects := source.(Collector)
	apart := ""
	if collects && input.into == nil {
		item := ""
		if item, apart, err = l.itemOf(entry); err != nil {
			return nil, err
		}
		if item != "" {
			if err := l.AddTo(input, item); err != nil {
				return nil, err
			}
		}
	}
	if into := input.into; into != nil && into.raw.metadata != entry.ID {
		return nil, invalid(into.path, errors.New("is "+into.raw.metadata+
			", and not "+entry.ID+", so run `jeeves update` on it first"))
	}
	assigned, doubts, err := source.Assign(
		input.files, entry.Parts, l.Responses(false))
	if err != nil {
		return nil, err
	}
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
	var keys []FileKey
	if input.into != nil {
		draft.join(input.into)
		keys = input.into.keys()
		if fresh, err := l.changedEntry(input.into, entry); err != nil {
			return nil, err
		} else if fresh {
			draft.warnings = append(draft.warnings, "the metadata of "+
				input.into.path+" itself has changed, which `jeeves update` gets")
		}
	}
	if apart != "" {
		draft.warnings = append(draft.warnings, apart)
	}
	absent := 0
	for p, part := range entry.Parts {
		file, ok := fileOf[p]
		there := false
		if input.into != nil {
			var name string
			if name, there = input.into.has(part); ok && there {
				return nil, input.managed(
					file, filepath.Join(input.into.path, name))
			}
		}
		if !ok {
			if !part.Uncounted && !there {
				absent++
			}
			if !collects {
				draft.absent = append(draft.absent, part.Key)
			}
			continue
		}
		if collects {
			part.Key = collector.NextKey(keys)
			keys = append(keys, part.Key)
		}
		if err := draft.add(file, part.Key, part.ID, part.Fields); err != nil {
			return nil, err
		}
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
	if collects && absent > 0 {
		draft.having = fmt.Sprintf("%d of %d %s",
			len(keys), len(keys)+absent, collector.PartsName())
	}
	return draft, draft.keepLocal()
}

// changedEntry says whether the metadata source has new values for the item
// itself.
func (l *Library) changedEntry(into *existing, entry Entry) (bool, error) {
	new := into.raw
	new.item = tomlFields(entry.Fields)
	// Compared as they read back.
	read, _, err := l.parseLock(into.path, new.encode(l.Kind.Schema()))
	if err != nil {
		return false, err
	}
	return !reflect.DeepEqual(read.item.Fields, into.locked.item.Fields), nil
}

// keepLocal makes overrides of the values that only the files know.
func (d *Draft) keepLocal() error {
	schema := d.library.Kind.Schema()
	local := slices.DeleteFunc(slices.Clone(schema.Fields),
		func(def FieldDef) bool { return !def.Local })
	if len(local) == 0 {
		return nil
	}
	text := continueTOML(d.Overrides)
	for i, n := range d.order {
		fields, err := d.describe(n)
		if err != nil {
			return err
		}
		kept := Fields{}
		for _, def := range local {
			if value := fields[def.Name]; schema.keeps(def, value) {
				kept[def.Name] = value
			}
		}
		text.fields(schema, kept, "file",
			string(d.lock.files[d.existed()+i].key))
	}
	d.Overrides = text.overrides()
	return nil
}

// describe returns what one file of the input says about itself.
func (d *Draft) describe(file int) (Fields, error) {
	importer, err := d.library.importer()
	if err != nil {
		return nil, err
	}
	described, err := importer.Describe(d.input.files[file : file+1])
	if err == nil && len(described) != 1 {
		err = errors.New("the kind didn't describe it")
	}
	if err != nil {
		return nil, invalid(d.input.path(d.input.files[file].Name), err)
	}
	return described[0].Fields, nil
}

// keeps says whether a file's value can become an override.
func (s *Schema) keeps(def FieldDef, value Value) bool {
	if !def.overridable() || isEmpty(value) {
		return false
	}
	_, err := def.parse(tomlAny(value))
	return err == nil
}

// fields writes a table of overrides, if there are any.
func (w *tomlWriter) fields(
	schema *Schema, fields Fields, table string, key ...string,
) {
	if len(fields) == 0 {
		return
	}
	w.table(table, key...)
	for _, def := range schema.Fields {
		if value, ok := fields[def.Name]; ok {
			w.value(def.Name, tomlAny(value))
		}
	}
}

// continueTOML writes more tables after a text, which can be nil.
func continueTOML(text []byte) *tomlWriter {
	var out tomlWriter
	out.Write(text)
	if len(text) > 0 && !bytes.HasSuffix(text, []byte("\n")) {
		out.WriteString("\n")
	}
	return &out
}

// overrides is the text for an item, or nil if it has none.
func (w *tomlWriter) overrides() []byte {
	if w.Len() == 0 {
		return nil
	}
	return []byte(strings.TrimPrefix(w.String(), "\n"))
}

// Unmatched drafts the import of an input without an entry. The values of its
// files become overrides.
func (l *Library) Unmatched(input *Input) (*Draft, error) {
	importer, err := l.importer()
	if err != nil {
		return nil, err
	}
	described, err := importer.Describe(input.files)
	if err != nil {
		return nil, invalid(input.dir, err)
	}
	if len(described) != len(input.files) {
		return nil, invalid(input.dir, errors.New("the kind didn't describe every input file"))
	}
	for i := range described {
		described[i].Fields = maps.Clone(described[i].Fields)
	}
	schema := l.Kind.Schema()
	// The values of an item that can get more files aren't those of all files.
	collector, collects := l.Kind.(Collector)
	item := Fields{}
	for _, def := range schema.Fields {
		// A value of the wrong type can't be kept, which the review shows.
		for _, file := range described {
			if !schema.keeps(def, file.Fields[def.Name]) {
				delete(file.Fields, def.Name)
			}
		}
		if input.into != nil && def.Scope == ScopeItem {
			for _, file := range described {
				delete(file.Fields, def.Name)
			}
		}
		if def.Scope == ScopeFile || collects && def.Scope != ScopeItem ||
			len(described) == 0 {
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
	if input.into != nil {
		draft.join(input.into)
		keys := input.into.keys()
		for i := range described {
			described[i].Key = collector.NextKey(keys)
			keys = append(keys, described[i].Key)
		}
	}
	text := continueTOML(draft.Overrides)
	text.fields(schema, item, "item")
	for i, file := range described {
		if err := draft.add(i, file.Key, "", nil); err != nil {
			return nil, err
		}
		draft.checkCut(i)
		text.fields(schema, file.Fields, "file", string(file.Key))
	}
	draft.Overrides = text.overrides()
	return draft, nil
}

// add lists an input file in the lockfile.
func (d *Draft) add(file int, key FileKey, id string, fields Fields) error {
	table := tomlFields(fields)
	// The real name and hash are those of the copy.
	name := d.input.files[file].Name
	var format ArchiveFormat
	if converter, ok := d.library.Kind.(ArchiveConverter); ok {
		var err error
		format, err = converter.ArchiveFormat(d.input.files[file].Path)
		if err != nil {
			return invalid(d.input.path(name), err)
		}
	}
	ext := format.Extension
	if ext == "" {
		ext = extension(name)
	}
	table["name"] = string(key) + ext
	table["hash"] = "none:00"
	if id != "" {
		table["metadata_id"] = id
	}
	if name := d.library.Kind.Schema().idField(); name != "" {
		table[name] = newID()
	}
	d.lock.files = append(d.lock.files, lockEntry{key, table})
	d.order = append(d.order, file)
	d.formats = append(d.formats, format)
	return nil
}

// checkWritable asks the kind whether the files can hold what they should.
func (d *Draft) checkWritable(desired *Item) error {
	checker, checks := d.library.Kind.(Checker)
	for i, file := range d.order {
		read := d.input.files[file]
		check := d.formats[i].Check
		if d.formats[i].Produce == nil && checks {
			check = func(fields Fields) error {
				return checker.Check(read.Path, fields)
			}
		}
		if check == nil {
			continue
		}
		err := check(effective(d.library.Kind.Schema(), desired, i))
		if err != nil {
			return &OverridableError{invalid(d.input.path(read.Name), err)}
		}
	}
	return nil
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
		names[file.Key] = file.Name
		if n := i - d.existed(); n >= 0 {
			names[file.Key] = d.input.files[d.order[n]].Name
		}
	}
	if _, now, _, err := d.library.resolve(clone(locked.item), o); err == nil &&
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
	desired, tidied, err := l.desired(locked.item, o)
	if err != nil {
		return nil, &OverridableError{invalid(d.input.dir, err)}
	}
	from := importDir
	if d.into != nil {
		from = d.into.path
	}
	desired.Path, err = settle(l.Root, from, desired.Path)
	if err != nil {
		return nil, err
	}
	// Names that the other files of the input take, or those of the item.
	var beside []string
	var adopted map[int]string
	if d.into != nil {
		if err := d.onlyNew(&desired); err != nil {
			return nil, err
		}
		tidied = slices.DeleteFunc(tidied, func(warning string) bool {
			return slices.Contains(d.into.warnings, warning)
		})
		if adopted, err = d.adopt(&desired); err != nil {
			return nil, err
		}
		free := slices.Collect(maps.Values(adopted))
		for name, path := range d.into.others {
			if !slices.Contains(free, path) {
				beside = append(beside, name)
			}
		}
		slices.Sort(beside)
	} else {
		for _, other := range d.input.others {
			name, _, _ := strings.Cut(other.name, "/")
			beside = append(beside, name)
		}
	}
	if err := l.checkFree(from, &desired, beside); err != nil {
		return nil, &OverridableError{invalid(d.input.dir, err)}
	}
	if d.into == nil {
		if err := l.checkTarget(desired.Path); err != nil {
			return nil, err
		}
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
	var paths []string
	var identities []FileIdentity
	for _, file := range d.order {
		media := d.input.media[file]
		identities = append(identities, media.identity)
		paths = append(paths, d.input.files[file].Path)
	}
	others := map[string]string{}
	for _, name := range beside {
		others[name] = d.input.path(name)
	}
	settings := schema.settings(l.normalize, o.normalize)
	folder := Folder{
		Current: current.Files, Paths: paths, Identities: identities,
		Others: others, Importing: true,
		Chosen: d.input.chosen,
	}
	var got asked
	var added Completion
	// What an item has besides its files stays as it is too.
	if d.into == nil {
		if got, err = d.ask(&folder, settings); err != nil {
			return nil, err
		}
		added, err = l.complete(&desired, d.input.dir, folder, settings)
		if err != nil {
			return nil, err
		}
	}
	if err := d.checkWritable(&desired); err != nil {
		return nil, err
	}
	// Every new file gets an ID, so the review doesn't say so.
	changes := schema.withoutIDs(diff(schema, &current, &desired))
	// A file that is left out and added as it was isn't a change.
	for _, file := range added.LeftOut {
		if !holdsFile(added.Files, file) {
			changes = append(changes, Drop{Name: file.Name, Value: file.Data})
		}
	}
	for _, file := range added.Files {
		if !holdsFile(added.LeftOut, file) {
			changes = append(changes, Add(file))
		}
	}

	var warnings []string
	for _, name := range d.input.hidden {
		warnings = append(warnings, "not copied, since it is hidden: "+name)
	}
	if d.into != nil {
		for _, other := range d.input.others {
			warnings = append(warnings,
				"not copied, since the item exists: "+other.name)
		}
	}
	warnings = append(warnings, d.input.warnings...)
	if got.err != nil {
		warnings = append(warnings, got.err.Error())
	}
	warnings = append(warnings, tidied...)
	warnings = append(warnings, added.Warnings...)
	out := &Import{
		Target:    desired.Path,
		Adds:      d.into != nil,
		into:      d.into,
		existed:   d.existed(),
		adopted:   adopted,
		Changes:   changes,
		added:     added,
		Lengths:   d.lengths,
		Absent:    d.absent,
		Having:    d.having,
		Warnings:  append(warnings, d.warnings...),
		Unused:    added.Unused,
		library:   l,
		input:     d.input,
		lock:      d.lock,
		order:     d.order,
		formats:   d.formats,
		overrides: d.Overrides,
		desired:   desired,
	}
	reviews := map[string][]string{}
	for n, format := range d.formats {
		if review := d.input.media[d.order[n]].review; review != "" {
			reviews[review] = append(reviews[review], desired.Files[n].Name)
		}
		if format.Produce != nil {
			reviews[format.Review] = append(
				reviews[format.Review], desired.Files[n].Name)
		}
	}
	for _, review := range slices.Sorted(maps.Keys(reviews)) {
		out.Transforms = append(out.Transforms, ArchiveReview{review, reviews[review]})
	}
	return out, nil
}

// ask fills in what the metadata source has for the new item. It is asked at
// most once, and only if the settings need it and the user chose nothing.
func (d *Draft) ask(folder *Folder, settings Settings) (asked, error) {
	l := d.library
	if chooser, ok := l.Kind.(Chooser); ok && folder.Chosen != nil {
		if err := chooser.AllowsChoice(settings); err != nil {
			return asked{},
				&OverridableError{invalid(folder.Chosen.From, err)}
		}
	}
	supplier, ok := l.Kind.(Supplier)
	if !ok || folder.Chosen != nil || d.lock.metadata == noMetadata ||
		!supplier.Wants(*folder, settings) {
		return asked{}, nil
	}
	if d.asked == nil {
		l.progress(supplier.Supplying())
		got := l.ask(supplier, d.lock.metadata)
		d.asked = &got
	}
	folder.Offered = d.asked.offer
	folder.Unavailable = d.asked.err != nil
	return *d.asked, nil
}

// holdsFile says whether files has one with this name and content.
func holdsFile(files []NewFile, file NewFile) bool {
	return slices.ContainsFunc(files, func(other NewFile) bool {
		return other.Name == file.Name && other.Data.Hash == file.Data.Hash
	})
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

// atOnce calls f for each number below n, at most one per CPU at once. After
// one fails, no more are started. It returns the first error in order.
func atOnce(n int, f func(int) error) error {
	errs := make([]error, n)
	slots := make(chan struct{}, runtime.NumCPU())
	var failed atomic.Bool
	var group sync.WaitGroup
	for i := range n {
		slots <- struct{}{}
		if failed.Load() {
			break
		}
		group.Go(func() {
			defer func() { <-slots }()
			if errs[i] = f(i); errs[i] != nil {
				failed.Store(true)
			}
		})
	}
	group.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// Files is how many media files are imported.
func (i *Import) Files() int { return len(i.desired.Files) }

// Run adds the item to the library, and returns its path. A run that is cut
// short leaves either all of it or none.
func (i *Import) Run() (string, error) {
	l := i.library
	if i.into != nil {
		return i.Target, i.insert()
	}
	staged, g, err := l.stage()
	if err != nil {
		return "", err
	}
	defer g.Close()
	// Its name is free for others once the item has moved.
	moved := false
	defer func() { l.unstage(staged, moved) }()

	i.Saved = 0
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

func inputDir(item string) string {
	return filepath.Join(stagingDir(item), "input")
}

// copied is an input file in the staging folder.
type copied struct {
	// path is the copy, which is where the file ends up unless it is encoded.
	path  string
	data  FileData
	stat  fileStat
	size  int64 // of the input
	saved int64
}

// build puts the item together in the staging folder, and checks it.
func (i *Import) build(staged string) (slowHashes, error) {
	l := i.library
	folder := filepath.Join(l.Root, staged)
	lock, slow, err := i.make(folder)
	if err != nil {
		return nil, err
	}

	for _, other := range i.input.others {
		if slices.ContainsFunc(i.added.LeftOut, func(file NewFile) bool {
			return file.Name == other.name
		}) {
			continue
		}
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

	for _, file := range i.added.Files {
		err := writeFile(
			filepath.Join(folder, file.Name), file, i.added.Content)
		if err != nil {
			return nil, err
		}
		crashPoint()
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

// make puts the media files in folder, and returns the item's lockfile.
func (i *Import) make(folder string) (lockFile, slowHashes, error) {
	fail := func(err error) (lockFile, slowHashes, error) {
		return lockFile{}, nil, err
	}
	if err := createStaging(folder); err != nil {
		return fail(err)
	}
	// The files to encode wait here.
	if err := os.Mkdir(inputDir(folder), 0o755); err != nil {
		return fail(invalid(inputDir(folder), err))
	}
	copies := make([]copied, len(i.desired.Files))
	for n := range copies {
		var err error
		if copies[n], err = i.copy(folder, n); err != nil {
			return fail(err)
		}
	}
	if err := i.encode(folder, copies); err != nil {
		return fail(err)
	}

	// Filled in for this run only, so that the plan stays as it was.
	lock := i.lock
	lock.files = slices.Clone(i.lock.files[:i.existed])
	slow := slowHashes{}
	identities := make([]FileIdentity, len(copies))
	for n, file := range i.desired.Files {
		made := copies[n].data
		identities[n] = made.identity()
		if made.HashType == HashSlow {
			slow[file.Name] = made.Hash
		}
		table := map[string]any{}
		for name, value := range i.lock.files[i.existed+n].table {
			table[name] = value
		}
		table["name"], table["hash"] = file.Name, string(made.Hash)
		lock.files = append(lock.files, lockEntry{file.Key, table})
		i.Saved += copies[n].saved
	}
	if remember := i.added.RememberCopies; remember != nil {
		remember(identities)
	}
	return lock, slow, nil
}

// copy copies one input file into the staging folder, and checks that it is
// what was read.
func (i *Import) copy(folder string, n int) (copied, error) {
	l := i.library
	importer, err := l.importer()
	if err != nil {
		return copied{}, err
	}
	input, media := i.input.files[i.order[n]], i.input.media[i.order[n]]
	from := i.input.path(input.Name)
	out := copied{
		path: filepath.Join(folder, i.desired.Files[n].Name),
		size: media.stat.size,
	}
	if i.formats[n].Produce != nil {
		// Transforms use a private directory and the input's extension.
		work := filepath.Join(inputDir(folder), strconv.Itoa(n))
		if err := os.Mkdir(work, 0o755); err != nil {
			return copied{}, invalid(work, err)
		}
		name := i.desired.Files[n].Name
		out.path = filepath.Join(work,
			strings.TrimSuffix(name, extension(name))+extension(input.Name))
	}
	l.progress("copying " + escape(input.Name))
	if err := copyInput(input.Path, out.path, media.stat); err != nil {
		return copied{}, err
	}
	runPoint("copied", out.path)
	if _, err := importer.Verify(out.path); err != nil {
		return copied{}, invalid(from, err)
	}
	// The changes that were approved are from what was read then.
	out.data, _, err = readHashed(l.Kind, out.path)
	if err != nil {
		return copied{}, renamed(err, from)
	}
	if !reflect.DeepEqual(out.data.Fields, input.Fields) ||
		!reflect.DeepEqual(out.data.Extra, media.extra) ||
		out.data.identity() != media.identity {
		return copied{}, &ChangedError{from}
	}
	out.stat, err = statFile(out.path)
	return out, err
}

// encode writes the tags of the copies, and compresses or converts those that
// need it, several at once.
func (i *Import) encode(folder string, copies []copied) error {
	return atOnce(len(copies), func(n int) error {
		from := i.input.path(i.input.files[i.order[n]].Name)
		format := i.formats[n]
		doing := format.Progress
		if format.Produce == nil {
			doing = "tagging"
		}
		i.library.progress(doing + " " + escape(i.desired.Files[n].Name))
		return renamed(i.produceFile(folder, n, &copies[n]), from)
	})
}

func (i *Import) produceFile(folder string, n int, c *copied) error {
	l := i.library
	file := &i.desired.Files[n]
	final := filepath.Join(folder, file.Name)
	found := foundFile{key: file.Key, path: c.path, stat: c.stat,
		hash: c.data.Hash, identity: c.data.identity()}
	produce := i.formats[n].Produce
	if produce == nil {
		return l.replace(&i.desired, file, found, stagingDir(folder), i.added.Content)
	}
	work := filepath.Join(filepath.Dir(c.path), "write")
	if err := os.Mkdir(work, 0o755); err != nil {
		return invalid(work, err)
	}
	write := func(path string) error {
		before := found
		if path != c.path {
			stat, err := statFile(path)
			if err != nil {
				return err
			}
			data, err := l.readFile(path)
			if err != nil {
				return err
			}
			before = foundFile{key: file.Key, path: path, stat: stat,
				hash: data.Hash, identity: data.identity()}
		}
		return l.replace(&i.desired, file, before, work, i.added.Content)
	}
	if err := produce(c.path, final, write); err != nil {
		var changed *ChangedError
		if errors.As(err, &changed) {
			return err
		}
		return about(c.path, err)
	}
	crashPoint()
	data, _, err := readHashed(l.Kind, final)
	if err != nil {
		return renamed(err, c.path)
	}
	if err := flush(final); err != nil {
		return err
	}
	stat, err := statFile(final)
	if err != nil {
		return err
	}
	c.data = data
	c.saved = c.size - stat.size
	// A whole album of these takes a lot of space.
	if err := os.RemoveAll(filepath.Dir(c.path)); err != nil {
		return invalid(c.path, err)
	}
	return nil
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

// AddsFiles says whether the import writes files besides the input's, such as
// a cover file.
func (i *Import) AddsFiles() bool { return len(i.added.Files) > 0 }
