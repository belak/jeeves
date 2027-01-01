package core

// Refreshing an item's lockfile from its metadata source.

import (
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/pelletier/go-toml/v2"
	"golang.org/x/text/unicode/norm"
)

// Update is new metadata for an item, for review.
type Update struct {
	// Plan saves the new metadata and makes the files match. It is nil if
	// there is nothing new.
	Plan *Plan
	// Masked are changes that an override hides.
	Masked []Masked
	// Lengths are files whose length differs from their part's, after
	// switching to another entry.
	Lengths  []LengthGap
	Warnings []string
}

// Masked is a change in the metadata source to a field that is overridden.
type Masked struct {
	File  FileKey // empty when the override is for the whole item
	Field string
	// Source is the new values, one for each file unless they are the same.
	Source []Value
	// Removed says that the override now says the same, and is removed.
	Removed bool
}

// Update works out what fetching an item's metadata again changes, or
// switching it to the entry id.
func (l *Library) Update(item, id string) (*Update, error) {
	before, err := l.readItem(item)
	if err != nil {
		return nil, err
	}
	locked, raw, err := l.parseLock(item, before.lock)
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(l.Root, item)
	o, err := readOverrides(
		overridesPath(folder), before.overrides, locked, l.Kind.Schema())
	if err != nil {
		return nil, err
	}
	chosen := id != ""
	if !chosen {
		id = raw.metadata
	}
	out := &Update{}
	if id == noMetadata {
		return out, nil
	}
	source, err := l.Source()
	if err != nil {
		return nil, err
	}
	entry, err := source.Fetch(id, l.Responses(true))
	if err != nil {
		return nil, err
	}

	parts, warnings, err := l.matchParts(
		source, locked.item, raw, o, entry, chosen)
	if err != nil {
		return nil, err
	}
	out.Warnings = warnings
	new := lockFile{
		metadata: entry.ID, fetched: raw.fetched,
		item: tomlFields(entry.Fields),
	}
	for i, file := range raw.files {
		if parts[i] < 0 {
			new.files = append(new.files, file)
			continue
		}
		part := entry.Parts[parts[i]]
		table := tomlFields(part.Fields)
		table["name"], table["hash"] = file.table["name"], file.table["hash"]
		if part.ID != "" {
			table["metadata_id"] = part.ID
		}
		if name := l.Kind.Schema().idField(); file.table[name] != nil {
			table[name] = file.table[name]
		}
		new.files = append(new.files, lockEntry{file.key, table})
	}
	// Compared as they read back.
	newLocked, _, err := l.parseLock(item, new.encode(l.Kind.Schema()))
	if err != nil {
		return nil, err
	}
	sameID := func(a, b lockEntry) bool {
		return a.table["metadata_id"] == b.table["metadata_id"]
	}
	same := new.metadata == raw.metadata &&
		reflect.DeepEqual(newLocked.item, locked.item) &&
		slices.EqualFunc(raw.files, new.files, sameID)
	got, err := l.askFor(item, locked.item, o, entry.ID)
	if err != nil {
		return nil, err
	}
	if got.err != nil {
		out.Warnings = append(out.Warnings, got.err.Error(),
			"run `jeeves update` again to retry the download")
	}
	// The same metadata only matters if there is something new to add.
	if same {
		if got.offer == nil {
			return out, nil
		}
		return out, l.offerOnly(out, item, before, got)
	}
	year, month, day := time.Now().UTC().Date()
	new.fetched = toml.LocalDate{Year: year, Month: int(month), Day: day}

	out.Masked, err = l.masked(locked.item, newLocked.item, o)
	if err != nil {
		return nil, invalid(item, err)
	}
	text := before.overrides
	for _, change := range out.Masked {
		if !change.Removed {
			continue
		}
		key := []string{"item", change.Field}
		if change.File != "" {
			key = []string{"file", string(change.File), change.Field}
		}
		if text, err = removeKeys(text, key...); err != nil {
			return nil, invalid(overridesPath(folder), err)
		}
	}

	out.Plan, err = l.planRead(item, before,
		&texts{lock: new.encode(l.Kind.Schema()), overrides: text}, got)
	if err != nil {
		return nil, err
	}
	if entry.ID == raw.metadata {
		return out, nil
	}
	importer, canVerify := l.Kind.(Importer)
	for i, found := range out.Plan.files {
		if parts[i] < 0 || entry.Parts[parts[i]].Length == 0 {
			continue
		}
		want := entry.Parts[parts[i]].Length
		data, err := l.Kind.Read(found.path)
		if err != nil {
			return nil, invalid(found.path, err)
		}
		length := data.Length
		if length == 0 && canVerify {
			verified, err := importer.Verify(found.path)
			if err != nil {
				return nil, invalid(found.path, err)
			}
			length = verified.Length
		}
		if length != 0 && max(length-want, want-length) > lengthTolerance {
			out.Lengths = append(out.Lengths, LengthGap{found.key, length, want})
		}
	}
	return out, nil
}

// askFor asks a source for more than the entry's values, if the item could use
// it.
func (l *Library) askFor(
	item string, locked Item, o overrides, id string,
) (asked, error) {
	supplier, ok := l.Kind.(Supplier)
	if !ok {
		return asked{}, nil
	}
	others, err := list(filepath.Join(l.Root, item))
	if err != nil {
		return asked{}, err
	}
	for _, file := range locked.Files {
		delete(others, norm.NFC.String(file.Name))
	}
	settings := l.Kind.Schema().settings(l.normalize, o.normalize)
	if !supplier.Wants(Folder{Others: others}, settings) {
		return asked{}, nil
	}
	l.progress(supplier.Supplying() + ": " + escape(item))
	return l.ask(supplier, id), nil
}

// offerOnly plans for an item whose metadata is the same. It is only touched if
// that adds a file.
func (l *Library) offerOnly(
	out *Update, item string, before texts, got asked,
) error {
	plan, err := l.planRead(item, before, nil, got)
	if err != nil {
		return err
	}
	adds := slices.ContainsFunc(plan.Changes, func(c Change) bool {
		_, ok := c.(Add)
		return ok
	})
	if adds {
		out.Plan = plan
	} else {
		out.Warnings = append(out.Warnings, plan.Warnings...)
	}
	return nil
}

// planRead plans with the guard held, and refuses texts that changed since
// they were read.
func (l *Library) planRead(
	item string, before texts, after *texts, got asked,
) (*Plan, error) {
	g, err := shareItem(filepath.Join(l.Root, item))
	if err != nil {
		return nil, err
	}
	defer g.Close()
	plan, err := l.planWith(item, after, got)
	if err != nil {
		return nil, err
	}
	if !plan.texts.equal(before) {
		return nil, &ChangedError{item}
	}
	return plan, nil
}

// matchParts finds the part that each file is: the one it was before, or else
// whichever the kind says. It is -1 for a file of a Collector's entry that
// isn't one of its parts. Unless the user chose the entry, a file that the
// entry no longer has isn't taken for another part.
func (l *Library) matchParts(
	source Source, item Item, raw lockFile, o overrides, entry Entry,
	chosen bool,
) ([]int, []string, error) {
	out := make([]int, len(item.Files))
	taken := map[int]bool{}
	var left []int
	for i := range item.Files {
		id, _ := raw.files[i].table["metadata_id"].(string)
		out[i] = slices.IndexFunc(entry.Parts,
			func(p Part) bool { return p.is(id) })
		if out[i] < 0 || taken[out[i]] {
			out[i] = -1
			left = append(left, i)
			continue
		}
		taken[out[i]] = true
	}
	_, collects := source.(Collector)
	// An item without an entry has files that were never matched.
	collects = collects && raw.metadata != noMetadata
	known := func(i int) bool { return raw.files[i].table["metadata_id"] != nil }
	if collects && !chosen {
		var warnings []string
		for _, i := range left {
			if known(i) {
				warnings = append(warnings, fmt.Sprintf(
					"%s no longer has %s, so that stays as it is",
					entry.ID, item.Files[i].Name))
			}
		}
		return out, warnings, nil
	}

	// What the metadata source said comes first, since an override can
	// renumber a file.
	_, now, _, err := l.resolve(clone(item), o)
	if err != nil {
		return nil, nil, invalid(item.Path, err)
	}
	var files []InputFile
	for _, i := range left {
		fields := Fields{}
		maps.Copy(fields, now.Fields)
		maps.Copy(fields, now.Files[i].Fields)
		maps.Copy(fields, item.Fields)
		maps.Copy(fields, item.Files[i].Fields)
		files = append(files,
			InputFile{Name: item.Files[i].Name,
				Path: filepath.Join(l.Root, item.Path, item.Files[i].Name), Fields: fields})
	}
	var free []Part
	var index []int
	for i, part := range entry.Parts {
		if !taken[i] {
			free = append(free, part)
			index = append(index, i)
		}
	}
	if len(files) == 0 {
		return out, nil, nil
	}
	assigned, warnings, err := source.Assign(files, free, l.Responses(true))
	if err != nil {
		return nil, nil, err
	}
	var unmatched []string
	for n, i := range left {
		part := assigned[n]
		if part < 0 && collects && !known(i) {
			continue
		}
		if part < 0 || taken[index[part]] {
			unmatched = append(unmatched, item.Files[i].Name)
			continue
		}
		out[i], taken[index[part]] = index[part], true
	}
	if len(unmatched) > 0 {
		return nil, nil, &UnmatchedError{item.Path, entry.ID, unmatched}
	}
	return out, warnings, nil
}

// masked finds the changes that overrides hide, after the tidy-up rules, since
// that is what overrides replace.
func (l *Library) masked(old, new Item, o overrides) ([]Masked, error) {
	old, _, _, err := l.resolve(clone(old), o)
	if err != nil {
		return nil, err
	}
	if new, _, _, err = l.resolve(clone(new), o); err != nil {
		return nil, err
	}
	var out []Masked
	check := func(key FileKey, name string, own Value) {
		values := func(item Item) []Value {
			var out []Value
			for i := range item.Files {
				if key == "" || item.Files[i].Key == key {
					out = append(out, item.Value(&item.Files[i], name))
				}
			}
			return out
		}
		now := values(new)
		if slices.EqualFunc(values(old), now, valuesEqual) {
			return
		}
		if isEmpty(own) {
			own = nil
		}
		// Without the override for the file, the item's would apply.
		_, covered := o.item[name]
		differs := func(v Value) bool { return !valuesEqual(v, own) }
		removed := (!covered || key == "") && !slices.ContainsFunc(now, differs)
		out = append(out,
			Masked{key, name, slices.CompactFunc(now, valuesEqual), removed})
	}
	for _, def := range l.Kind.Schema().Fields {
		if value, ok := o.item[def.Name]; ok {
			check("", def.Name, value)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(o.files)) {
		for _, def := range l.Kind.Schema().Fields {
			if value, ok := o.files[key][def.Name]; ok {
				check(key, def.Name, value)
			}
		}
	}
	return out, nil
}
