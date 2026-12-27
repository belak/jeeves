package core

// The items of the library synced from, as they should be here.

import (
	"path/filepath"
	"reflect"
)

// wanted is an item of the other library as it should be in a synced one.
// Whatever it came from, a lockfile or manifests, looks the same.
type wanted struct {
	source string // its folder in the other library
	// item has the final fields, with its folder and names here.
	item  Item
	names nameOverrides
	files []original // in the order of item's
	// added are the files that the settings put beside them.
	added   []NewFile
	content Content
	// warnings are about the source.
	warnings []string
}

// sameAs says whether two would make the same. What content is in is left
// out, since it holds functions.
func (w *wanted) sameAs(other *wanted) bool {
	return reflect.DeepEqual(
		[]any{w.item, w.files, w.added, w.names},
		[]any{other.item, other.files, other.added, other.names})
}

// original is a file of the other library.
type original struct {
	path string
	stat fileStat
	hash ContentHash
	made string
}

// wantedFrom works out what an item of an archive should be here, as fix
// would leave it. The caller has the item's guard.
func (l *Library) wantedFrom(source *Library, item string) (*wanted, error) {
	plan, err := source.plan(item)
	if err != nil {
		return nil, err
	}
	out := &wanted{source: item, names: plan.names, warnings: plan.Warnings}
	desired := clone(plan.desired)
	for i, file := range plan.files {
		ext, converts := l.target.Extension(desired.Files[i].Name)
		made := madeCopy
		if converts {
			made = l.Synced.Convert
			if err := l.target.Check(file.path); err != nil {
				return nil, invalid(file.path, err)
			}
		}
		out.files = append(out.files,
			original{file.path, file.stat, file.hash, made})
		// Templates keep the extension of the name there is.
		desired.Files[i].Name = "file" + ext
	}
	name := filepath.Join(source.Root, item)
	if err := l.names.apply(&desired, plan.names); err != nil {
		return nil, invalid(name, err)
	}
	out.added, out.content, err = l.target.Adapt(&desired, plan.content, l.cache)
	if err != nil {
		return nil, about(name, err)
	}
	out.item = desired
	return out, nil
}

// effective is what one file of an item holds.
func effective(schema *Schema, item *Item, i int) Fields {
	out := Fields{}
	for _, def := range schema.Fields {
		if value := item.Value(&item.Files[i], def.Name); def.InFiles() &&
			value != nil {
			out[def.Name] = value
		}
	}
	return out
}
