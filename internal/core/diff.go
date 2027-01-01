package core

import "slices"

// Change is one difference between an item's current and desired state. An
// empty File means that it is to the whole item.
type Change interface{ isChange() }

// Set changes a field. A nil value is none.
type Set struct {
	File          FileKey
	Field         string
	Before, After Value
}

// Drop removes something a file holds that isn't in the schema.
type Drop struct {
	File  FileKey
	Name  string
	Value Value
}

// Add puts a new file in the item's folder. It never replaces one.
type Add struct {
	Name string
	Data Data
}

// Rename renames a file within its folder, or moves the item's folder within
// the library.
type Rename struct {
	File     FileKey
	From, To string
}

// Edited is a file whose content was changed by something else. Only the
// lockfile changes.
type Edited struct {
	File          FileKey
	Before, After ContentHash
}

func (Set) isChange()    {}
func (Drop) isChange()   {}
func (Add) isChange()    {}
func (Rename) isChange() {}
func (Edited) isChange() {}

// diff compares two states of an item, whose files are in the same order.
func diff(schema *Schema, current, desired *Item) []Change {
	var shared []Change
	perFile := make([][]Change, len(current.Files))

	for _, def := range schema.Fields {
		if !def.InFiles() {
			continue
		}
		var sets []Set
		same := true
		for i := range current.Files {
			sets = append(sets, Set{
				File:   current.Files[i].Key,
				Field:  def.Name,
				Before: current.Value(&current.Files[i], def.Name),
				After:  desired.Value(&desired.Files[i], def.Name),
			})
			same = same && valuesEqual(sets[0].Before, sets[i].Before) &&
				valuesEqual(sets[0].After, sets[i].After)
		}
		if def.Scope != ScopeFile && same && len(sets) > 0 {
			sets[0].File = ""
			if !valuesEqual(sets[0].Before, sets[0].After) {
				shared = append(shared, sets[0])
			}
			continue
		}
		for i, set := range sets {
			if !valuesEqual(set.Before, set.After) {
				perFile[i] = append(perFile[i], set)
			}
		}
	}

	if current.Path != desired.Path {
		shared = append(shared, Rename{From: current.Path, To: desired.Path})
	}
	for i := range current.Files {
		before, after := &current.Files[i], &desired.Files[i]
		for _, extra := range before.Extra {
			kept := slices.ContainsFunc(after.Extra, func(e Extra) bool {
				return e.Name == extra.Name && valuesEqual(e.Value, extra.Value)
			})
			if !kept {
				perFile[i] = append(perFile[i],
					Drop{File: before.Key, Name: extra.Name, Value: extra.Value})
			}
		}
		if before.Name != after.Name {
			perFile[i] = append(perFile[i],
				Rename{File: before.Key, From: before.Name, To: after.Name})
		}
	}

	for _, changes := range perFile {
		shared = append(shared, changes...)
	}
	return shared
}
