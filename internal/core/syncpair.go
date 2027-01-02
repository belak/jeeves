package core

// Which items here are which ones of the other library, and which are removed.

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// pair returns the items to sync and to remove, and the manifests of those
// that stay as they are.
func (s *Sync) pair(
	found Found, chosen []string, all []*manifest,
) (items []*syncItem, held []*manifest) {
	// gone are those whose source folder isn't an item any more.
	bySource := map[string]*manifest{}
	var gone []*manifest
	inSource := map[string]bool{}
	for _, item := range found.Items {
		inSource[norm.NFC.String(item)] = true
	}
	for _, m := range all {
		if key := norm.NFC.String(m.source); inSource[key] {
			bySource[key] = m
		} else {
			gone = append(gone, m)
		}
	}

	var fresh []*syncItem
	var broken []string // chosen items with an error and no manifest
	results, problems := s.wantedItems(chosen)
	for i, item := range chosen {
		m := bySource[norm.NFC.String(item)]
		delete(bySource, norm.NFC.String(item))
		switch {
		case problems[i] == nil && m != nil &&
			(s.unfinished || s.middle != nil && len(found.Unreadable) > 0) &&
			lacks(results[i], m):
			// The files can be missing there for the moment.
			s.Warnings = append(s.Warnings, m.path+" is left as it is, since "+
				"files of it are missing in the library synced from for the "+
				"moment, so run `jeeves sync` there first")
			held = append(held, m)
		case problems[i] == nil:
			one := &syncItem{w: results[i], m: m}
			items = append(items, one)
			if m == nil {
				fresh = append(fresh, one)
			}
			s.warn(results[i])
		case m != nil:
			s.failed(problems[i], m.path)
			held = append(held, m)
		default:
			s.failed(problems[i], item)
			broken = append(broken, item)
		}
	}
	// What is left is in the source, but isn't chosen.
	unchosen := slices.Collect(maps.Values(bySource))

	// Those that could still be there stay.
	hold := func(manifests []*manifest, could func(*manifest) bool) []*manifest {
		return slices.DeleteFunc(manifests, func(m *manifest) bool {
			if !could(m) {
				return false
			}
			held = append(held, m)
			return true
		})
	}
	for _, folder := range found.Unlocked {
		s.Warnings = append(s.Warnings,
			"left out, since its .jeeves folder has no lock.toml: "+folder)
		gone = hold(gone, func(m *manifest) bool {
			return norm.NFC.String(m.source) == norm.NFC.String(folder)
		})
	}
	everything := func(*manifest) bool { return true }
	if len(found.Unreadable) > 0 {
		// Anything could be in there, so there is no pairing either.
		s.Warnings = append(s.Warnings, "nothing is removed, since "+
			"something in the other library can't be read: "+
			strings.Join(found.Unreadable, ", "))
		gone, unchosen = hold(gone, everything), hold(unchosen, everything)
	}
	for _, item := range broken {
		key, ids, err := s.recorded(item)
		if err != nil {
			if len(gone)+len(unchosen) > 0 {
				s.Warnings = append(s.Warnings,
					"nothing is removed, since it can't be told what content "+
						"this has: "+item)
			}
			gone, unchosen = hold(gone, everything), hold(unchosen, everything)
			continue
		}
		could := func(m *manifest) bool {
			// Files can have been added to it or removed since.
			if m.sourceContentKey() != key &&
				!slices.ContainsFunc(m.files, func(file syncedFile) bool {
					return ids[s.library.Kind.Schema().id(file.fields)]
				}) {
				return false
			}
			s.Warnings = append(s.Warnings, fmt.Sprintf(
				"%s is kept, since it could be %s, which has an error",
				m.path, item))
			return true
		}
		gone, unchosen = hold(gone, could), hold(unchosen, could)
	}

	s.library.Kind.Schema().pairByID(gone, fresh)
	paired := func(one *syncItem) bool { return one.m != nil }
	pairByContent(slices.DeleteFunc(slices.Clone(gone), func(m *manifest) bool {
		return slices.ContainsFunc(fresh,
			func(one *syncItem) bool { return one.m == m })
	}), slices.DeleteFunc(slices.Clone(fresh), paired))
	for _, one := range items {
		gone = slices.DeleteFunc(gone, func(m *manifest) bool {
			return m == one.m
		})
	}
	removed := append(gone, unchosen...)
	if s.unfinished && len(removed) > 0 {
		s.Warnings = append(s.Warnings, "nothing is removed, since the last "+
			"sync of the library synced from didn't finish")
		return items, append(held, removed...)
	}
	slices.SortFunc(removed, func(a, b *manifest) int {
		return comparePaths(a.path, b.path)
	})
	for _, m := range removed {
		items = append(items, &syncItem{m: m})
	}
	return items, held
}

// lacks says whether an item here has content that what is wanted doesn't.
func lacks(w *wanted, m *manifest) bool {
	return slices.ContainsFunc(m.files, func(file syncedFile) bool {
		return file.key != "" &&
			!slices.ContainsFunc(w.files, func(other original) bool {
				return other.hash == file.source
			})
	})
}

// recorded returns the content key of an item of the other library and the IDs
// of its files, as its lockfile or manifest says. A lockfile is replaced in one
// step, so it can be read without the guard.
func (s *Sync) recorded(item string) (string, map[string]bool, error) {
	schema := s.source.Kind.Schema()
	ids := map[string]bool{}
	add := func(fields Fields) {
		if id := schema.id(fields); id != "" {
			ids[id] = true
		}
	}
	if s.source.Synced != nil {
		var hashes []ContentHash
		for _, file := range s.middle[norm.NFC.String(item)].files {
			if file.key != "" {
				hashes = append(hashes, file.hash)
				add(file.fields)
			}
		}
		if len(hashes) == 0 {
			return "", nil, errors.New("its manifest names no files")
		}
		return contentKey(hashes), ids, nil
	}
	text, err := os.ReadFile(lockPath(filepath.Join(s.source.Root, item)))
	if err != nil {
		return "", nil, err
	}
	locked, _, err := s.source.parseLock(item, text)
	if err != nil {
		return "", nil, err
	}
	for _, file := range locked.item.Files {
		add(file.Fields)
	}
	return contentKey(slices.Collect(maps.Values(locked.hashes))), ids, nil
}

// contentKey is the same for two items with the same content hashes.
func contentKey(hashes []ContentHash) string {
	slices.Sort(hashes)
	var out strings.Builder
	for _, hash := range hashes {
		out.WriteString(string(hash) + " ")
	}
	return out.String()
}

// sourceContentKey is the content key of what an item was made from.
func (m *manifest) sourceContentKey() string {
	var hashes []ContentHash
	for _, file := range m.files {
		if file.key != "" {
			hashes = append(hashes, file.source)
		}
	}
	return contentKey(hashes)
}

// pairByContent gives new items the manifest of one that has the same
// content hashes, if only one of each does.
func pairByContent(gone []*manifest, fresh []*syncItem) {
	old := map[string][]*manifest{}
	for _, m := range gone {
		old[m.sourceContentKey()] = append(old[m.sourceContentKey()], m)
	}
	now := map[string][]*syncItem{}
	for _, one := range fresh {
		var hashes []ContentHash
		for _, file := range one.w.files {
			hashes = append(hashes, file.hash)
		}
		key := contentKey(hashes)
		now[key] = append(now[key], one)
	}
	for key, items := range now {
		if len(items) == 1 && len(old[key]) == 1 && key != "" {
			items[0].m = old[key][0]
		}
	}
}
