package core

// IDs that files hold, which confirm that a file is the one that the lockfile
// means, also when its content was edited.

import (
	"crypto/rand"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
)

// newID returns a random UUID.
func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// idField is the name of the field that holds a file's ID, or "" if files of
// this kind have none.
func (s *Schema) idField() string {
	i := slices.IndexFunc(s.Fields,
		func(f FieldDef) bool { return f.Role == RoleID })
	if i < 0 {
		return ""
	}
	return s.Fields[i].Name
}

// id returns the ID among a file's fields, or "".
func (s *Schema) id(fields Fields) string {
	id, _ := fields[s.idField()].(Text)
	return string(id)
}

// sameID says whether both hold the same ID.
func (s *Schema) sameID(a, b Fields) bool {
	id := s.id(a)
	return id != "" && id == s.id(b)
}

// keepIDs gives the files of an item the IDs of another with the same files,
// in case the kind's rules lost them.
func (s *Schema) keepIDs(item *Item, ids map[FileKey]Value) {
	name := s.idField()
	if name == "" {
		return
	}
	for i := range item.Files {
		file := &item.Files[i]
		if id, ok := ids[file.Key]; ok {
			if file.Fields == nil {
				file.Fields = Fields{}
			}
			file.Fields[name] = id
		}
	}
}

// ids returns the IDs of an item's files.
func (s *Schema) ids(item Item) map[FileKey]Value {
	out := map[FileKey]Value{}
	for _, file := range item.Files {
		if id := s.id(file.Fields); id != "" {
			out[file.Key] = Text(id)
		}
	}
	return out
}

// renew brings a lockfile up to date with files that were edited, and gives
// those without an ID one. Every file was found to be the right one. It returns
// the text of the new lockfile, or nil if nothing is new.
func (l *Library) renew(locked lock, raw lockFile, files []foundFile) []byte {
	name := l.Kind.Schema().idField()
	if name == "" {
		return nil
	}
	changed := false
	for i, file := range locked.item.Files {
		table := raw.files[i].table
		if files[i].hash != locked.hashes[file.Key] {
			table["hash"] = string(files[i].hash)
			changed = true
		}
		// The library synced from isn't written, so an ID would be lost.
		if isEmptyField(file.Fields, name) && !l.readOnly &&
			files[i].identity.Hash != "" {
			id := newID()
			table[name] = id
			file.Fields[name] = Text(id)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return raw.encode(l.Kind.Schema())
}

func isEmptyField(fields Fields, name string) bool {
	return isEmpty(fields[name])
}

// editedFiles lists the files whose content isn't what the lockfile on the disk
// says.
func editedFiles(before map[FileKey]ContentHash, files []foundFile) []Change {
	var out []Change
	for _, file := range files {
		if was, ok := before[file.key]; ok && was != file.hash {
			out = append(out, Edited{file.key, was, file.hash})
		}
	}
	return out
}

// withoutIDs leaves out the changes that give files an ID.
func (s *Schema) withoutIDs(changes []Change) []Change {
	name := s.idField()
	return slices.DeleteFunc(changes, func(c Change) bool {
		set, ok := c.(Set)
		return ok && name != "" && set.Field == name
	})
}

// managed returns a file of the library, relative to it, that has one of the
// IDs in files. Items that can't be read are left out.
func (l *Library) managed(files []InputFile) (input, found string, err error) {
	schema := l.Kind.Schema()
	wanted := map[string]string{}
	for _, file := range files {
		if id := schema.id(file.Fields); id != "" {
			wanted[id] = file.Name
		}
	}
	if len(wanted) == 0 {
		return "", "", nil
	}
	items, err := l.Items([]string{l.Root})
	if err != nil {
		return "", "", err
	}
	for _, item := range items.Items {
		read, err := readTexts(filepath.Join(l.Root, item))
		if err != nil {
			continue
		}
		locked, _, err := l.parseLock(item, read.lock)
		if err != nil {
			continue
		}
		for _, file := range locked.item.Files {
			if name, ok := wanted[schema.id(file.Fields)]; ok {
				return name, filepath.Join(item, file.Name), nil
			}
		}
	}
	return "", "", nil
}

// pairByID gives new items the manifest of one that has files with the same
// IDs, if only one of each does.
func (s *Schema) pairByID(gone []*manifest, fresh []*syncItem) {
	if s.idField() == "" {
		return
	}
	old := map[string][]*manifest{}
	for _, m := range gone {
		for _, file := range m.files {
			if id := s.id(file.fields); id != "" {
				old[id] = append(old[id], m)
			}
		}
	}
	matches := map[*syncItem]map[*manifest]bool{}
	claims := map[*manifest]map[*syncItem]bool{}
	for _, one := range fresh {
		matches[one] = map[*manifest]bool{}
		for _, file := range one.w.item.Files {
			for _, m := range old[s.id(file.Fields)] {
				matches[one][m] = true
				if claims[m] == nil {
					claims[m] = map[*syncItem]bool{}
				}
				claims[m][one] = true
			}
		}
	}
	for one, found := range matches {
		if len(found) != 1 {
			continue
		}
		for m := range maps.Keys(found) {
			if len(claims[m]) == 1 {
				one.m = m
			}
		}
	}
}
