package core

// Which items here are which ones of the other library, and which are removed.

import (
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
		s.Warnings = append(s.Warnings, "nothing is removed, since a "+
			"folder of the other library can't be read: "+
			strings.Join(found.Unreadable, ", "))
		gone, unchosen = hold(gone, everything), hold(unchosen, everything)
	}
	for _, item := range broken {
		audio, err := s.lockedAudio(item)
		if err != nil {
			if len(gone)+len(unchosen) > 0 {
				s.Warnings = append(s.Warnings,
					"nothing is removed, since this has no readable lockfile: "+item)
			}
			gone, unchosen = hold(gone, everything), hold(unchosen, everything)
			continue
		}
		could := func(m *manifest) bool {
			if m.audio() != audio {
				return false
			}
			s.Warnings = append(s.Warnings, fmt.Sprintf(
				"%s is kept, since it could be %s, which has an error",
				m.path, item))
			return true
		}
		gone, unchosen = hold(gone, could), hold(unchosen, could)
	}

	pairByAudio(gone, fresh)
	for _, one := range items {
		gone = slices.DeleteFunc(gone, func(m *manifest) bool {
			return m == one.m
		})
	}
	removed := append(gone, unchosen...)
	slices.SortFunc(removed, func(a, b *manifest) int {
		return comparePaths(a.path, b.path)
	})
	for _, m := range removed {
		items = append(items, &syncItem{m: m})
	}
	return items, held
}

// lockedAudio is the audio of an item of the other library, as its lockfile
// says. It is replaced in one step, so it can be read without the guard.
func (s *Sync) lockedAudio(item string) (string, error) {
	text, err := os.ReadFile(lockPath(filepath.Join(s.source.Root, item)))
	if err != nil {
		return "", err
	}
	locked, _, err := s.source.parseLock(item, text)
	if err != nil {
		return "", err
	}
	return audioKey(slices.Collect(maps.Values(locked.hashes))), nil
}

// audioKey is the same for two items with exactly the same audio.
func audioKey(hashes []ContentHash) string {
	slices.Sort(hashes)
	var out strings.Builder
	for _, hash := range hashes {
		out.WriteString(string(hash) + " ")
	}
	return out.String()
}

// audio is the audioKey of what an item was made from.
func (m *manifest) audio() string {
	var hashes []ContentHash
	for _, file := range m.files {
		if file.key != "" {
			hashes = append(hashes, file.source)
		}
	}
	return audioKey(hashes)
}

// pairByAudio gives new items the manifest of one that has exactly the same
// audio, if only one of each does.
func pairByAudio(gone []*manifest, fresh []*syncItem) {
	old := map[string][]*manifest{}
	for _, m := range gone {
		old[m.audio()] = append(old[m.audio()], m)
	}
	now := map[string][]*syncItem{}
	for _, one := range fresh {
		var hashes []ContentHash
		for _, file := range one.w.files {
			hashes = append(hashes, file.hash)
		}
		key := audioKey(hashes)
		now[key] = append(now[key], one)
	}
	for key, items := range now {
		if len(items) == 1 && len(old[key]) == 1 && key != "" {
			items[0].m = old[key][0]
		}
	}
}
