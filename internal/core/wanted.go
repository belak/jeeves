package core

// The items of the library synced from, as they should be here.

import (
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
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
	path        string
	stat        fileStat
	hash        ContentHash
	fingerprint string
	made        string
	size        int64 // about that of the file made from it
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
	var extensions []string
	for i, file := range plan.files {
		ext, converts := l.target.extension(desired.Files[i].Name)
		from, err := l.original(file.path, file.stat, file.hash,
			file.identity.syncFingerprint(), converts)
		if err != nil {
			return nil, err
		}
		out.files = append(out.files, from)
		extensions = append(extensions, ext)
	}
	name := filepath.Join(source.Root, item)
	if err := l.names.applyWith(&desired, plan.names, extensions); err != nil {
		return nil, invalid(name, err)
	}
	out.item = desired
	return out, l.adapt(out, plan.content, name)
}

func (t *Target) extension(name string) (string, bool) {
	if t.Conversion != nil {
		return t.Conversion.Extension(name)
	}
	return extension(name), false
}

func (l *Library) adapt(out *wanted, content Content, name string) error {
	out.content = content
	if l.target.Adapt == nil {
		return nil
	}
	var err error
	out.added, out.content, err = l.target.Adapt(&out.item, content, l.cache)
	if err != nil {
		return about(name, err)
	}
	return nil
}

// original is a file of the other library, which is converted or copied.
func (l *Library) original(
	path string, stat fileStat, hash ContentHash, fingerprint string, converts bool,
) (original, error) {
	out := original{path, stat, hash, fingerprint, madeCopy, stat.size}
	if fingerprint == "" {
		return out, invalid(path, errors.New("sync needs a stable content hash"))
	}
	if !converts {
		return out, nil
	}
	size, err := l.target.Conversion.Check(path)
	if err != nil {
		return out, invalid(path, err)
	}
	out.made, out.size = l.Synced.Convert, size
	return out, nil
}

// wantedFromManifest is wantedFrom for an item of a synced library, whose
// manifest says what it is. Its files have to be the recorded ones.
func (l *Library) wantedFromManifest(
	source *Library, m *manifest,
) (*wanted, error) {
	found, err := source.filesIn(m.path)
	if err != nil {
		return nil, err
	}
	out := &wanted{source: m.path, names: m.names}
	desired := Item{Fields: maps.Clone(m.fields)}
	var paths, extensions, missing, changed []string
	for _, file := range m.files {
		if file.key == "" {
			continue // What a setting added there isn't one of the item's.
		}
		state, disk, err := source.look(found, file)
		if err != nil {
			return nil, err
		}
		if state == diskGone {
			missing = append(missing, file.name)
			continue
		}
		path := found[norm.NFC.String(file.name)]
		var extra []Extra
		// The manifest only names what a file holds besides its fields, and
		// pictures can have been changed in one that was touched.
		fingerprint := disk.fingerprint
		if state == diskTouched || state == diskRecorded &&
			(len(file.other) > 0 || fingerprint == "") {
			data, err := source.readFile(path)
			if err != nil {
				return nil, err
			}
			extra = data.Extra
			fingerprint = data.identity().syncFingerprint()
			if !slices.Equal(otherOf(extra), file.other) ||
				!sameData(source.Kind.Schema(), data.Fields, m.fields, file.fields) ||
				data.Hash != file.hash ||
				file.fingerprint != "" && file.fingerprint != fingerprint {
				state = diskOther
			}
		}
		if state == diskOther || state == diskEdited {
			changed = append(changed, file.name)
			continue
		}
		ext, converts := l.target.extension(file.name)
		from, err := l.original(path, disk.stat, file.hash, fingerprint, converts)
		if err != nil {
			return nil, err
		}
		out.files = append(out.files, from)
		paths = append(paths, path)
		extensions = append(extensions, ext)
		desired.Files = append(desired.Files, File{Key: file.key,
			Fields: maps.Clone(file.fields), Extra: extra})
	}
	if err := notAsSynced(source.Root, missing, changed); err != nil {
		return nil, invalid(m.path, err)
	}
	if len(desired.Files) == 0 {
		return nil, invalid(m.path, fmt.Errorf("has no files in %s, so run "+
			"`jeeves sync` there first", source.Root))
	}

	content := source.contentOf(&desired, paths)
	if err := l.names.applyWith(&desired, m.names, extensions); err != nil {
		return nil, invalid(m.path, err)
	}
	out.item = desired
	return out, l.adapt(out, content, m.path)
}

func notAsSynced(root string, missing, changed []string) error {
	var problems []string
	if len(missing) > 0 {
		problems = append(problems, "missing: "+strings.Join(missing, ", "))
	}
	if len(changed) > 0 {
		problems = append(problems, "changed: "+strings.Join(changed, ", "))
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("isn't as it was synced to %s, so run `jeeves sync` "+
		"there first (%s)", root, strings.Join(problems, "; "))
}

// sameData says whether a file holds the pictures and such of the fields that
// a manifest records for it.
func sameData(schema *Schema, holds, item, file Fields) bool {
	recorded := Item{Fields: item, Files: []File{{Fields: file}}}
	for _, def := range schema.Fields {
		if def.Type == TypeData && !valuesEqual(
			holds[def.Name], recorded.Value(&recorded.Files[0], def.Name)) {
			return false
		}
	}
	return true
}

// contentOf reads the pictures and such of an item from the files that hold
// them, which are in the order of its files.
func (l *Library) contentOf(item *Item, paths []string) Content {
	holders := map[ContentHash]string{}
	for i, file := range item.Files {
		values := slices.Collect(maps.Values(
			effective(l.Kind.Schema(), item, i)))
		for _, extra := range file.Extra {
			values = append(values, extra.Value)
		}
		for _, value := range values {
			if data, ok := value.(Data); ok {
				holders[data.Hash] = paths[i]
			}
		}
	}
	return func(data Data) ([]byte, error) {
		path, ok := holders[data.Hash]
		if !ok {
			return nil, errors.New("no file holds " + string(data.Hash))
		}
		reader, ok := l.Kind.(ContentReader)
		if !ok {
			return nil, errors.New("this kind can't read embedded data")
		}
		return reader.Content(path, data)
	}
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
