package core

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// settle returns the path that an item will really get. On a filesystem that
// ignores letter case, a parent folder that other items share keeps the
// spelling it has, so that items which disagree don't rename it back and forth.
func settle(root, item, target string) (string, error) {
	names := strings.Split(target, "/")
	out := ""
	for _, name := range names[:len(names)-1] {
		old, err := otherSpelling(filepath.Join(root, out), name)
		if err != nil {
			return "", err
		}
		if old != "" {
			// Only this item's own folders are renamed.
			own, err := holdsOnly(root, filepath.Join(out, old), item)
			if err != nil {
				return "", err
			}
			if !own {
				name = old
			}
		}
		out = filepath.Join(out, name)
	}
	return filepath.Join(out, names[len(names)-1]), nil
}

// holdsOnly says whether folder is above item, and each level from it down to
// the item has nothing else in it.
func holdsOnly(root, folder, item string) (bool, error) {
	if !strings.HasPrefix(item, folder+"/") {
		return false, nil
	}
	for level := parent(item); ; level = parent(level) {
		entries, err := os.ReadDir(filepath.Join(root, level))
		if err != nil {
			return false, invalid(filepath.Join(root, level), err)
		}
		others := slices.DeleteFunc(entries, func(e fs.DirEntry) bool {
			return isJunk(e.Name())
		})
		if len(others) > 1 {
			return false, nil
		}
		if level == folder {
			return true, nil
		}
	}
}

// otherSpelling returns the name that an existing folder has when it isn't
// spelled name, but the filesystem finds it under that name too.
func otherSpelling(folder, name string) (string, error) {
	path := filepath.Join(folder, name)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return "", nil
	}
	found, err := spelling(folder, name)
	if err != nil || norm.NFC.String(found) == norm.NFC.String(name) {
		return "", err
	}
	return found, nil
}

// checkParents refuses a path whose folders can't be moved into. Each one that
// is there has to be a real folder.
func checkParents(root, path string) error {
	for above := parent(path); above != ""; above = parent(above) {
		info, err := os.Lstat(filepath.Join(root, above))
		switch {
		case errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR):
		case err != nil:
			return err
		case info.Mode()&fs.ModeSymlink != 0:
			return errors.New("the folder it needs is behind a link: " + path)
		case !info.IsDir():
			return errors.New("the folder it needs is not a folder: " + above)
		}
	}
	return nil
}

// moveItem moves an item from one settled path to another, both relative to
// the root. Parents that only differ in letter case are renamed.
func moveItem(root, from, to string) error {
	if err := checkParents(root, to); err != nil {
		return invalid(filepath.Join(root, from), err)
	}
	names := strings.Split(to, "/")
	above := ""
	for _, name := range names[:len(names)-1] {
		old, err := otherSpelling(filepath.Join(root, above), name)
		if err != nil {
			return err
		}
		if old != "" {
			before := filepath.Join(above, old)
			after := filepath.Join(above, name)
			err := os.Rename(
				filepath.Join(root, before), filepath.Join(root, after))
			if err != nil {
				return invalid(filepath.Join(root, before), err)
			}
			crashPoint()
			if err := flush(filepath.Join(root, above)); err != nil {
				return err
			}
			if rest, ok := strings.CutPrefix(from, before+"/"); ok {
				from = filepath.Join(after, rest)
			}
		}
		above = filepath.Join(above, name)
		// One at a time below the root, which has to be there.
		err = os.Mkdir(filepath.Join(root, above), 0o755)
		if err == nil {
			err = flush(filepath.Dir(filepath.Join(root, above)))
		}
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return invalid(filepath.Join(root, above), err)
		}
	}
	if from == to {
		return nil
	}

	old, target := filepath.Join(root, from), filepath.Join(root, to)
	if same(old, target) {
		if err := os.Rename(old, target); err != nil {
			return invalid(old, err)
		}
		crashPoint()
	} else if err := renameNew(old, target); err != nil {
		return err
	}
	return errors.Join(
		flush(filepath.Dir(target)), flushIfThere(filepath.Dir(old)))
}

// flushIfThere flushes a folder, unless it is gone.
func flushIfThere(folder string) error {
	if err := flush(folder); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// removeEmptyParents removes the folders that held an item before it moved, if
// they are empty apart from junk. It never goes through a link, or removes the
// root.
func removeEmptyParents(root, from string) {
	for above := parent(from); above != ""; above = parent(above) {
		if checkParents(root, above) != nil {
			return
		}
		if removeEmpty(filepath.Join(root, above)) != nil {
			return
		}
	}
}
