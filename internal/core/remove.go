package core

// Removing files from items.

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/text/unicode/norm"
)

// Removal is files to remove from one item, with their lockfile entries and
// overrides.
type Removal struct {
	Item  string
	Files []RemovedFile

	library       *Library
	before, after texts
}

// RemovedFile is a file of the lockfile that is to be removed.
type RemovedFile struct {
	Key  FileKey
	Name string
	Gone bool // it isn't there already

	path string
	stat fileStat
}

// Removal plans to remove files of an item, whether or not they still exist.
func (l *Library) Removal(item string, names []string) (*Removal, error) {
	before, err := l.readItem(item)
	if err != nil {
		return nil, err
	}
	locked, raw, err := l.parseLock(item, before.lock)
	if err != nil {
		return nil, err
	}
	folder := filepath.Join(l.Root, item)
	if err := checkPlain(folder); err != nil {
		return nil, err
	}
	text := before.overrides
	if text != nil {
		if _, err := parseSection(overridesPath(folder), text); err != nil {
			return nil, err
		}
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, invalid(folder, err)
	}

	out := &Removal{Item: item, library: l, before: before}
	for _, name := range names {
		same := func(other string) bool {
			return norm.NFC.String(other) == norm.NFC.String(name)
		}
		i := slices.IndexFunc(locked.item.Files,
			func(f File) bool { return same(f.Name) })
		if i < 0 {
			return nil, invalid(filepath.Join(item, name),
				errors.New("not in the lockfile"))
		}
		// Two spellings of a name are the same file.
		if slices.ContainsFunc(out.Files, func(f RemovedFile) bool {
			return f.Key == locked.item.Files[i].Key
		}) {
			continue
		}
		file := RemovedFile{
			Key: locked.item.Files[i].Key, Name: locked.item.Files[i].Name,
		}
		for _, entry := range entries {
			if !same(entry.Name()) {
				continue
			}
			if file.path != "" {
				return nil, invalid(filepath.Join(item, name), errors.New(
					"two files have this name, so delete the wrong one by hand"))
			}
			file.path = filepath.Join(folder, entry.Name())
			if file.stat, err = statFile(file.path); err != nil {
				return nil, err
			}
		}
		if file.path == "" {
			there, err := exists(filepath.Join(folder, file.Name))
			if err != nil {
				return nil, invalid(folder, err)
			}
			// The filesystem ignores letter case, and finds it anyway.
			if there {
				return nil, invalid(filepath.Join(item, file.Name), errors.New(
					"the file is spelled another way, so rename it back first"))
			}
			file.Gone = true
		}
		out.Files = append(out.Files, file)
		raw.files = slices.DeleteFunc(raw.files,
			func(e lockEntry) bool { return e.key == file.Key })
		if text != nil {
			text, err = removeKeys(text, "file", string(file.Key))
			if err != nil {
				return nil, invalid(overridesPath(folder), err)
			}
		}
	}
	if len(raw.files) == 0 {
		return nil, invalid(item, errors.New(
			"no files would be left, so delete the folder instead"))
	}
	out.after = texts{lock: raw.encode(l.Kind.Schema()), overrides: text}
	return out, nil
}

// Run removes the files, and then their entries, so that after a crash the
// lockfile still names them and they can be removed again. It returns the files
// that it deleted, relative to the library, also when it fails.
func (r *Removal) Run() (removed []string, err error) {
	folder := filepath.Join(r.library.Root, r.Item)
	g, err := takeItem(folder)
	if err != nil {
		return nil, err
	}
	defer g.Close()
	if err := r.check(folder); err != nil {
		return nil, err
	}

	if err := createStaging(folder); err != nil {
		return nil, err
	}
	for _, file := range r.Files {
		if file.Gone {
			continue
		}
		if err := os.Remove(file.path); err != nil {
			return removed, invalid(file.path, err)
		}
		removed = append(removed, filepath.Join(r.Item, file.Name))
		crashPoint()
	}
	if err := flush(folder); err != nil {
		return removed, err
	}
	// Overrides for a file that the lockfile doesn't have are an error, so
	// they go first.
	if !bytes.Equal(r.after.overrides, r.before.overrides) {
		err := writeSmall(folder, overridesPath(folder), r.after.overrides)
		if err != nil {
			return removed, err
		}
	}
	err = writeSmall(folder, lockPath(folder), r.after.lock)
	if err != nil {
		return removed, err
	}
	return removed, clearStaging(folder)
}

// check makes sure that nothing changed since the review, for all of the files
// before any is removed.
func (r *Removal) check(folder string) error {
	if err := checkInterrupted(folder, r.Item); err != nil {
		return err
	}
	if err := checkPlain(folder); err != nil {
		return err
	}
	now, err := readTexts(folder)
	if err != nil {
		return err
	}
	if !now.equal(r.before) {
		return &ChangedError{r.Item}
	}
	for _, file := range r.Files {
		changed := false
		if file.Gone {
			changed, err = exists(filepath.Join(folder, file.Name))
			if err != nil {
				return invalid(folder, err)
			}
		} else {
			stat, err := statFile(file.path)
			changed = err != nil || stat != file.stat
		}
		if changed {
			return &ChangedError{filepath.Join(r.Item, file.Name)}
		}
	}
	return nil
}
