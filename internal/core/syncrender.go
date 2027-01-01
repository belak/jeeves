package core

// The review of a sync.

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Review draws what sync would do: what is removed first, then a line for each
// item. With all, each file is listed too.
func (s *Sync) Review(all bool) string {
	var removals, others strings.Builder
	for _, one := range s.items {
		if !one.changes() {
			continue
		}
		out := &others
		var line string
		if one.w == nil {
			out, line = &removals, one.from+": remove"
		} else {
			path := one.from
			if path == "" {
				path = one.to
			}
			line = path + ": " + s.describe(one)
		}
		out.WriteString(Printable(line) + "\n")
		if all {
			for _, p := range one.steps {
				verb, renamed := p.what(one)
				name, what := p.name, verb
				switch {
				case verb == "remove":
					name = p.old.name
				case strings.HasSuffix(verb, " "+p.name):
					what, _, _ = strings.Cut(verb, " ")
				}
				if renamed != "" {
					what = strings.TrimPrefix(what+", rename from "+renamed, ", ")
				}
				if what != "" {
					out.WriteString("  " + Printable(name+": "+what) + "\n")
				}
			}
		}
	}
	return removals.String() + others.String()
}

// what says what happens to the file itself, and which name it had, if it is
// only renamed to the new one. Both can be "".
func (p step) what(one *syncItem) (verb, renamed string) {
	// One that is made again gets the new name without being renamed.
	if p.rename && p.act != makeFile {
		renamed = p.old.name
	}
	switch {
	case p.act == removeFile:
		return "remove", ""
	case p.act == retagFile:
		return "change tags", renamed
	case p.act != makeFile:
		return "", renamed
	case p.edited:
		return "replace, since it was edited here", ""
	case p.file >= len(one.w.files) && p.old != nil:
		return "replace " + p.name, ""
	case p.file >= len(one.w.files):
		return "add " + p.name, ""
	case one.w.files[p.file].made != madeCopy:
		return "convert", ""
	}
	return "copy", ""
}

// describe sums up what happens to one item.
func (s *Sync) describe(one *syncItem) string {
	counts := map[string]int{}
	var added []string
	for _, p := range one.steps {
		verb, renamed := p.what(one)
		if strings.HasSuffix(verb, " "+p.name) {
			added = append(added, verb)
		}
		counts[verb]++
		if renamed != "" {
			counts["rename"]++
		}
	}
	var parts []string
	if one.from != "" && one.from != one.to {
		parts = append(parts, "move to "+one.to)
	}
	for _, c := range [][2]string{
		{"replace, since it was edited here", "replace %s edited here"},
		{"convert", "convert %s to " + s.library.Synced.Convert},
		{"copy", "copy %s"}, {"change tags", "change tags of %s"},
		{"rename", "rename %s"}, {"remove", "remove %s"},
	} {
		if n := counts[c[0]]; n > 0 {
			parts = append(parts, fmt.Sprintf(c[1], Count(n, "file")))
		}
	}
	return strings.Join(append(parts, added...), ", ")
}

// Outdated lists the lines of the review for items at or below one of the
// folders, and how many items there are.
func (s *Sync) Outdated(folders []string) (lines string, outdated, items int) {
	shown := *s
	shown.items = nil
	for _, one := range s.items {
		if !anyWithin([]string{one.from, one.to}, folders) {
			continue
		}
		items++
		if one.changes() {
			outdated++
			shown.items = append(shown.items, one)
		}
	}
	// Those with an error are items too.
	for _, err := range s.ErrorsIn(folders) {
		var item *itemError
		if errors.As(err, &item) {
			items++
		}
	}
	return shown.Review(false), outdated, items
}

// Space says about how many bytes Run needs, and how many are free, which
// isn't always known. Converted files and new pictures make it a guess.
func (s *Sync) Space() (needed, free int64, known bool) {
	var used int64
	for _, one := range s.items { // Removals come first.
		var add, gone int64
		for _, p := range one.steps {
			var old int64
			if p.old != nil {
				old = p.old.size
			}
			switch p.act {
			case removeFile:
				gone += old
			case retagFile:
				add, gone = add+old, gone+old
			case makeFile:
				gone += old
				if p.file < len(one.w.files) {
					add += one.w.files[p.file].size
				}
			}
		}
		// The old files are still there while the new ones are made.
		needed = max(needed, used+add)
		used += add - gone
	}
	free, known = freeSpace(s.library.Root)
	return needed, free, known
}

func freeSpace(path string) (int64, bool) {
	if pretend := pretendFree(); pretend != "" {
		n, err := strconv.ParseInt(pretend, 10, 64)
		return n, err == nil
	}
	var stat unix.Statfs_t
	if unix.Statfs(path, &stat) != nil {
		return 0, false
	}
	return int64(stat.Bavail) * int64(stat.Bsize), true
}

// Removals returns how many whole items are removed, and how many there are.
func (s *Sync) Removals() (removed, items int) {
	for _, one := range s.items {
		if one.w == nil {
			removed++
		}
	}
	return removed, s.manifests
}
