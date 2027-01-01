package core

// Working out what sync has to do.

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
)

// Sync is what a synced library needs, for review.
type Sync struct {
	// Errors are about single items, which keep what they have, and about
	// the library.
	Errors   []error
	Warnings []string

	library, source *Library
	items           []*syncItem // removals first
	manifests       int         // how many items the library has
	// middle are the manifests of a source that is synced itself, by their
	// path, and unfinished is set if its last sync didn't finish.
	middle     map[string]*manifest
	unfinished bool
	unlock     func()
}

// Close lets go of the library synced from.
func (s *Sync) Close() { s.unlock() }

// syncItem is one item here, that the other library has or had.
type syncItem struct {
	w  *wanted   // nil if it is removed
	m  *manifest // nil if it is new
	id int       // the number of its manifest
	// from is where it is, and to where it goes. Either can be empty.
	from, to string
	steps    []step
	record   *manifest // what the manifest then says, apart from stats
}

// step is what happens to one file.
type step struct {
	act    action
	file   int     // of the wanted ones, or of added after those, or -1
	old    *onDisk // nil if there is none
	name   string  // the new one
	rename bool
	edited bool // whether old was edited here
}

// itemError is an error about the item in one of these folders.
type itemError struct {
	error
	folders []string
}

func (e *itemError) Unwrap() error { return e.error }

func (s *Sync) failed(err error, folders ...string) {
	s.Errors = append(s.Errors, &itemError{err, folders})
}

// ErrorsIn lists the errors of items at or below one of the folders, and those
// of the library.
func (s *Sync) ErrorsIn(folders []string) []error {
	var out []error
	for _, err := range s.Errors {
		var item *itemError
		if !errors.As(err, &item) || anyWithin(item.folders, folders) {
			out = append(out, err)
		}
	}
	return out
}

// anyWithin says whether one of the paths is at or below one of the folders.
// "" is every path's folder.
func anyWithin(paths, folders []string) bool {
	return len(folders) == 0 || slices.ContainsFunc(folders,
		func(folder string) bool {
			return slices.ContainsFunc(paths, func(path string) bool {
				return folder == "" || path != "" && within(path, folder)
			})
		})
}

// Ready says whether what converting needs is there, if a file has to be
// converted.
func (s *Sync) Ready() error {
	converts := slices.ContainsFunc(s.items, func(one *syncItem) bool {
		return one.w != nil && slices.ContainsFunc(one.steps, func(p step) bool {
			return p.act == makeFile && p.file < len(one.w.files) &&
				one.w.files[p.file].made != madeCopy
		})
	})
	if !converts {
		return nil
	}
	return s.library.target.Conversion.Ready()
}

// changes says whether anything on disk does, apart from the manifest.
func (s *syncItem) changes() bool {
	if s.w == nil || s.from != "" && s.from != s.to {
		return true
	}
	return slices.ContainsFunc(s.steps, func(p step) bool {
		return p.act != keepFile || p.rename
	})
}

// PlanSync compares a synced library with the one it is from, which is at from
// if that isn't empty. It writes nothing but the cache. The result has to be
// closed.
func (l *Library) PlanSync(
	from string, kinds map[string]Kind,
) (_ *Sync, err error) {
	if l.Synced == nil {
		return nil, invalid(l.Root, errors.New("is not a synced library"))
	}
	if l.target == nil {
		return nil, invalid(l.Root,
			errors.New("this kind of library can't be synced yet"))
	}
	if from == "" {
		from = l.Synced.From
	}
	source, err := l.openSource(from, kinds)
	if err != nil {
		return nil, err
	}
	s := &Sync{library: l, source: source, unlock: func() {}}
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	// One that is synced has no items to guard, so all of it is held.
	if source.Synced != nil {
		if s.unlock, err = source.LockSynced(false); err != nil {
			s.unlock = func() {}
			return nil, err
		}
		if s.unfinished, err = exists(syncingPath(source.Root)); err != nil {
			return nil, invalid(source.Root, err)
		}
	}
	found, chosen, err := s.walkSource()
	if err != nil {
		return nil, err
	}

	all, broken, next, err := l.manifests()
	if err != nil {
		return nil, err
	}
	s.Errors = append(s.Errors, broken...)
	s.manifests = len(all)

	items, held := s.pair(found, chosen, all)
	// What couldn't be read would otherwise be one error for each item.
	if err := readable(source.Root); err != nil {
		return nil, err
	}
	if err := l.place(items, next); err != nil {
		return nil, err
	}
	s.arrange(items, held)
	return s, nil
}

// place gives each item its number, and says where it is and where it goes.
func (l *Library) place(items []*syncItem, next int) error {
	for _, one := range items {
		if one.m != nil {
			one.from, one.id = one.m.path, one.m.id
		} else {
			one.id = next
			next++
		}
		if one.w == nil {
			continue
		}
		var err error
		if one.to, err = settle(l.Root, one.from, one.w.item.Path); err != nil {
			return err
		}
		// A folder with files of others keeps its letter case.
		if one.from != one.to && l.hasForeign(one.from, one.m) &&
			same(filepath.Join(l.Root, one.from), filepath.Join(l.Root, one.to)) {
			one.to = one.from
		}
		one.w.item.Path = one.to
	}
	return nil
}

// arrange works out the steps of each item. One that can't be done stays,
// which can be in the way of others, so this goes on until nothing else fails.
// Removals come first in the result.
func (s *Sync) arrange(items []*syncItem, held []*manifest) {
	failed := map[*syncItem]error{}
	for {
		before := len(failed)
		s.conflicts(items, held, failed)
		freed := freed(items, failed)
		for _, one := range items {
			if failed[one] != nil {
				continue
			}
			if err := s.compare(one, freed); err != nil {
				failed[one] = err
			}
		}
		if len(failed) == before {
			break
		}
	}
	for _, removal := range []bool{true, false} {
		for _, one := range items {
			switch {
			case (one.w == nil) != removal:
			case failed[one] != nil:
				s.failed(failed[one], one.from, one.to)
			default:
				s.items = append(s.items, one)
			}
		}
	}
}

// conflicts fails the items that want a folder which another one has, or
// wants too.
func (s *Sync) conflicts(
	items []*syncItem, held []*manifest, failed map[*syncItem]error,
) {
	kept := map[string]string{} // by folder, the source of what stays in it
	keep := func(m *manifest) {
		if len(m.files) > 0 {
			kept[fold(m.path)] = m.source
		}
	}
	for _, m := range held {
		keep(m)
	}
	for _, one := range items {
		switch {
		case failed[one] != nil:
			if one.m != nil {
				keep(one.m)
			}
		case one.w != nil && one.from == one.to:
			kept[fold(one.to)] = one.w.source
		}
	}
	wanting := map[string][]*syncItem{}
	for _, one := range items {
		if one.w != nil && one.from != one.to && failed[one] == nil {
			wanting[fold(one.to)] = append(wanting[fold(one.to)], one)
		}
	}
	for folder, same := range wanting {
		for i, one := range same {
			other, taken := kept[folder]
			if taken && other == one.w.source {
				continue
			}
			if !taken && len(same) > 1 {
				other, taken = same[(i+1)%len(same)].w.source, true
			}
			if taken {
				failed[one] = invalid(one.w.source, fmt.Errorf(
					"needs the same folder as %s: %s", other, one.to))
			}
		}
	}
}

// freed lists, by folder, the names that removals and moves get rid of.
func freed(
	items []*syncItem, failed map[*syncItem]error,
) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	for _, one := range items {
		if failed[one] != nil || one.m == nil ||
			one.w != nil && one.from == one.to {
			continue
		}
		folder := fold(one.from)
		if out[folder] == nil {
			out[folder] = map[string]bool{}
		}
		for _, file := range one.m.files {
			out[folder][fold(file.name)] = true
		}
	}
	return out
}
