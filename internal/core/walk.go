package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// Found is what a search for items turns up. Paths are relative to the root.
type Found struct {
	Items []string
	// Unlocked are folders with a .jeeves folder but no lockfile, which
	// aren't items.
	Unlocked []string
	// Unreadable are folders that can't be read.
	Unreadable []string
}

type walk struct {
	Found
	// apart leaves out other libraries.
	apart bool
	// inner is the first item found inside another one, outer.
	inner, outer string
}

// Items finds the items holding each path, or else those below it.
func (l *Library) Items(paths []string) (Found, error) {
	var all Found
	for _, path := range paths {
		found, err := l.itemsAt(path)
		if err != nil {
			return Found{}, err
		}
		all.Items = append(all.Items, found.Items...)
		all.Unlocked = append(all.Unlocked, found.Unlocked...)
		all.Unreadable = append(all.Unreadable, found.Unreadable...)
	}
	for _, list := range []*[]string{
		&all.Items, &all.Unlocked, &all.Unreadable,
	} {
		slices.SortFunc(*list, comparePaths)
		*list = slices.Compact(*list)
	}
	return all, nil
}

// comparePaths orders paths folder by folder.
func comparePaths(a, b string) int {
	return slices.Compare(strings.Split(a, "/"), strings.Split(b, "/"))
}

func (l *Library) itemsAt(path string) (Found, error) {
	start, err := l.Relative(path)
	if err != nil {
		return Found{}, err
	}
	for above := start; above != ""; above = parent(above) {
		is, err := l.isItem(above)
		if err != nil {
			return Found{}, err
		}
		if is {
			return Found{Items: []string{above}}, nil
		}
	}
	var w walk
	if err := l.walk(start, "", &w); err != nil {
		return Found{}, err
	}
	if w.inner != "" {
		return Found{}, invalid(w.inner,
			fmt.Errorf("is an item inside another one, %s", w.outer))
	}
	// The root of another library has no lockfile either.
	w.Unlocked = slices.DeleteFunc(w.Unlocked, func(folder string) bool {
		_, err := os.Stat(libraryPath(filepath.Join(l.Root, folder)))
		return err == nil
	})
	return w.Found, nil
}

// ItemAt returns the item whose folder is at path, and false if there is none.
func (l *Library) ItemAt(path string) (string, bool, error) {
	folder, err := l.Relative(path)
	if err != nil || folder == "" {
		return "", false, err
	}
	is, err := l.isItem(folder)
	return folder, is, err
}

// Relative returns the path of a folder from the root, spelled as the
// filesystem has it.
func (l *Library) Relative(path string) (string, error) {
	resolved, err := resolve(path)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(resolved)
	if err != nil {
		return "", invalid(resolved, err)
	}
	if !info.IsDir() {
		return "", invalid(resolved, errors.New("not a folder"))
	}
	relative, err := filepath.Rel(l.Root, resolved)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return "", invalid(resolved,
			fmt.Errorf("not in the library %s", l.Root))
	}
	if relative == "." {
		return "", nil
	}
	out := ""
	for name := range strings.SplitSeq(relative, "/") {
		spelled, err := spelling(filepath.Join(l.Root, out), name)
		if err != nil {
			return "", err
		}
		out = filepath.Join(out, spelled)
	}
	return out, nil
}

// spelling returns the name that the entry of folder called name really has,
// which differs on a filesystem that ignores letter case.
func spelling(folder, name string) (string, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return "", invalid(folder, err)
	}
	for _, entry := range entries {
		if norm.NFC.String(entry.Name()) == norm.NFC.String(name) {
			return entry.Name(), nil
		}
	}
	wanted := filepath.Join(folder, name)
	for _, entry := range entries {
		if same(filepath.Join(folder, entry.Name()), wanted) {
			return entry.Name(), nil
		}
	}
	return name, nil
}

// parent is the folder holding a relative path, empty for the root.
func parent(path string) string {
	if above := filepath.Dir(path); above != "." {
		return above
	}
	return ""
}

func (l *Library) isItem(folder string) (bool, error) {
	if folder == "" {
		return false, nil
	}
	full := filepath.Join(l.Root, folder)
	found, err := exists(lockPath(full))
	if err != nil {
		// The folder is what the user has to look at.
		return false, invalid(full, errors.Unwrap(err))
	}
	return found, nil
}

// walk adds the items in folder in order of name, leaving out hidden folders.
// inside is the item that folder is part of. Folders below it that the user
// isn't allowed to read are left out.
func (l *Library) walk(folder, inside string, w *walk) error {
	isItem, err := l.isItem(folder)
	if err != nil {
		return err
	}
	full := filepath.Join(l.Root, folder)
	switch {
	case isItem:
		if inside != "" && w.inner == "" {
			w.inner, w.outer = folder, inside
		}
		w.Items = append(w.Items, folder)
		inside = folder
	case folder != "": // The library's own root has a .jeeves folder too.
		unlocked, err := exists(filepath.Join(full, dir))
		if err != nil {
			return invalid(full, errors.Unwrap(err))
		}
		if unlocked {
			w.Unlocked = append(w.Unlocked, folder)
		}
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return invalid(full, err)
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		below := filepath.Join(folder, entry.Name())
		if w.apart {
			found, err := exists(libraryPath(filepath.Join(l.Root, below)))
			if err == nil && found {
				continue
			}
		}
		err := l.walk(below, inside, w)
		if errors.Is(err, fs.ErrPermission) {
			w.Unreadable = append(w.Unreadable, below)
		} else if err != nil {
			return err
		}
	}
	return nil
}

// exists says whether something is at path, even a broken link.
func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// same says whether two paths lead to the same thing, as names that differ
// only in letter case do on some filesystems.
func same(a, b string) bool {
	first, err := os.Lstat(a)
	if err != nil {
		return false
	}
	second, err := os.Lstat(b)
	return err == nil && os.SameFile(first, second)
}
