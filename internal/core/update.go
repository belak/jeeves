package core

// Refreshing an item's lockfile from its metadata source.

import (
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"time"

	"github.com/pelletier/go-toml/v2"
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
	source, err := l.Source()
	if err != nil {
		return nil, err
	}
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
	if id == "" {
		id = raw.metadata
	}
	out := &Update{}
	if id == noMetadata {
		return out, nil
	}
	entry, err := source.Fetch(id)
	if err != nil {
		return nil, err
	}

	parts, warnings, err := l.matchParts(source, locked.item, raw, o, entry)
	if err != nil {
		return nil, err
	}
	out.Warnings = warnings
	new := lockFile{
		metadata: entry.ID, fetched: raw.fetched,
		item: tomlFields(entry.Fields),
	}
	for i, file := range raw.files {
		part := entry.Parts[parts[i]]
		table := tomlFields(part.Fields)
		table["name"], table["hash"] = file.table["name"], file.table["hash"]
		if part.ID != "" {
			table["metadata_id"] = part.ID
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
	if new.metadata == raw.metadata &&
		reflect.DeepEqual(newLocked.item, locked.item) &&
		slices.EqualFunc(raw.files, new.files, sameID) {
		return out, nil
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

	g, err := shareItem(folder)
	if err != nil {
		return nil, err
	}
	defer g.Close()
	out.Plan, err = l.planWith(item,
		&texts{lock: new.encode(l.Kind.Schema()), overrides: text})
	if err != nil {
		return nil, err
	}
	if !out.Plan.texts.equal(before) {
		return nil, &ChangedError{item}
	}
	if entry.ID == raw.metadata {
		return out, nil
	}
	for i, found := range out.Plan.files {
		want := entry.Parts[parts[i]].Length
		if want == 0 {
			continue
		}
		data, err := l.Kind.Read(found.path)
		if err != nil {
			return nil, invalid(found.path, err)
		}
		length := data.Length
		if length == 0 {
			verified, err := source.Verify(found.path)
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

// matchParts finds the part that each file is: the one it was before, or else
// whichever the kind says.
func (l *Library) matchParts(
	source Source, item Item, raw lockFile, o overrides, entry Entry,
) ([]int, []string, error) {
	out := make([]int, len(item.Files))
	taken := map[int]bool{}
	var left []int
	for i := range item.Files {
		id, _ := raw.files[i].table["metadata_id"].(string)
		out[i] = slices.IndexFunc(entry.Parts,
			func(p Part) bool { return id != "" && p.ID == id })
		if out[i] < 0 || taken[out[i]] {
			out[i] = -1
			left = append(left, i)
			continue
		}
		taken[out[i]] = true
	}

	// What the metadata source said comes first, since an override can
	// renumber a file.
	_, now, err := l.resolve(clone(item), o)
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
			InputFile{Name: item.Files[i].Name, Fields: fields})
	}
	var free []Part
	var index []int
	for i, part := range entry.Parts {
		if !taken[i] {
			free = append(free, part)
			index = append(index, i)
		}
	}
	assigned, warnings := source.Assign(files, free)
	var unmatched []string
	for n, i := range left {
		part := assigned[n]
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
	old, _, err := l.resolve(clone(old), o)
	if err != nil {
		return nil, err
	}
	if new, _, err = l.resolve(clone(new), o); err != nil {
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
