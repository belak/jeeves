// Renames that survive being interrupted.
//
// Every file first moves to a folder of its own and then to its new name, so
// that files can swap names. pending.toml lists the renames and which of the
// two steps is under way, which is enough to tell where each file is.

package core

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/text/unicode/norm"
)

// The steps of renaming files.
const (
	// stepCollect moves files out of the way.
	stepCollect = "collect"
	// stepPlace moves them to their new names, once all are out of the way.
	stepPlace = "place"
)

type pending struct {
	step  string
	files []fileRename
	// from and to are where the item's folder was and where it goes, relative
	// to the root. Both are empty if it doesn't move.
	from, to string
}

type fileRename struct {
	key      FileKey
	from, to string
}

func pendingPath(item string) string {
	return filepath.Join(item, dir, "pending.toml")
}

// readPending reads an item's pending.toml, which is data from disk. Anything
// that doesn't fit the item is refused before something is renamed.
func readPending(root, item string, schema *Schema) (pending, error) {
	var out pending
	path := pendingPath(filepath.Join(root, item))
	top, err := readSection(path)
	if err != nil {
		return out, err
	}
	if err := top.only("step", "folder", "file"); err != nil {
		return out, err
	}
	if out.step, err = top.string("step"); err != nil {
		return out, err
	}
	if out.step != stepCollect && out.step != stepPlace {
		return out, top.error("unknown step: %s", out.step)
	}

	folder, ok, err := top.sub("folder")
	if err != nil {
		return out, err
	}
	if ok {
		if out.from, err = folder.oldPath("from"); err != nil {
			return out, err
		}
		if out.to, err = folder.insidePath("to"); err != nil {
			return out, err
		}
		for above := parent(out.to); above != ""; above = parent(above) {
			is, err := exists(lockPath(filepath.Join(root, above)))
			if err != nil {
				return out, invalid(path, err)
			}
			if is {
				return out, folder.error("to is inside another item")
			}
		}
	}

	files, err := top.files()
	if err != nil || len(files) == 0 {
		return out, err
	}
	locked, err := readLockFile(filepath.Join(root, item), schema)
	if err != nil {
		return out, err
	}
	taken := map[string]bool{}
	for _, file := range files {
		rename := fileRename{key: file.key}
		if rename.from, err = file.fileName("from"); err != nil {
			return out, err
		}
		if rename.to, err = file.fileName("to"); err != nil {
			return out, err
		}
		name, ok := locked.name(file.key)
		if !ok {
			return out, file.error("no such file in the lockfile")
		}
		// The lockfile gets the new names after the files do.
		name = norm.NFC.String(name)
		if name != norm.NFC.String(rename.from) &&
			(out.step == stepCollect || name != norm.NFC.String(rename.to)) {
			return out, file.error("from doesn't match the lockfile")
		}
		if taken[fold(rename.to)] {
			return out, file.error("another file gets the same name")
		}
		taken[fold(rename.to)] = true
		out.files = append(out.files, rename)
	}
	return out, out.checkPlaced(filepath.Join(root, item), path)
}

// checkPlaced makes sure that each file is somewhere, once all have been moved
// out of the way.
func (p pending) checkPlaced(item, path string) error {
	if p.step != stepPlace {
		return nil
	}
	for i, file := range p.files {
		aside, err := exists(p.aside(item, i))
		if err == nil && !aside {
			var placed bool
			placed, err = exists(filepath.Join(item, file.to))
			if err == nil && !placed {
				err = fmt.Errorf("a file is missing: %s", file.to)
			}
		}
		if err != nil {
			return invalid(path, err)
		}
	}
	return nil
}

// checkAside refuses anything in the place of the folder that files move
// through, or of the files in it, since a link would lead somewhere else.
func (p pending) checkAside(item, aside string) error {
	info, err := os.Lstat(aside)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil && !info.IsDir() {
		err = errors.New("not a folder")
	}
	if err != nil {
		return invalid(aside, err)
	}
	for i := range p.files {
		path := p.aside(item, i)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil && !info.Mode().IsRegular() {
			err = errors.New("not a regular file")
		}
		if err != nil {
			return invalid(path, err)
		}
	}
	return nil
}

// fileName returns a key that has to be a plain file name.
func (s section) fileName(key string) (string, error) {
	name, err := s.string(key)
	if err == nil && !isFileName(name) {
		err = s.error("%s must be a plain file name", key)
	}
	return name, err
}

// oldPath returns where the item was. Its names can be anything that a folder
// has, as long as they stay inside the library.
func (s section) oldPath(key string) (string, error) {
	path, err := s.string(key)
	if err != nil {
		return "", err
	}
	// An absolute path starts with an empty name.
	for name := range strings.SplitSeq(path, "/") {
		if slices.Contains([]string{"", ".", ".."}, name) ||
			strings.ContainsRune(name, 0) {
			return "", s.error("%s must be a path inside the library", key)
		}
	}
	return path, nil
}

// insidePath returns a key that has to be a relative path that stays inside
// the folder it is joined to, with names that Jeeves could have given.
func (s section) insidePath(key string) (string, error) {
	path, err := s.string(key)
	if err != nil {
		return "", err
	}
	for name := range strings.SplitSeq(path, "/") {
		if !isFileName(name) || strings.HasPrefix(name, ".") {
			return "", s.error("%s must be a path inside the library", key)
		}
	}
	return path, nil
}

func (p pending) aside(item string, i int) string {
	return filepath.Join(item, dir, "renaming", strconv.Itoa(i))
}

func (p pending) save(item string) error {
	var out tomlWriter
	out.value("step", p.step)
	if p.to != "" {
		out.table("folder")
		out.value("from", p.from)
		out.value("to", p.to)
	}
	for _, file := range p.files {
		out.table("file", string(file.key))
		out.value("from", file.from)
		out.value("to", file.to)
	}
	return writeSmall(item, pendingPath(item), out.bytes())
}

// finish carries out the renames from wherever they stopped, and returns the
// item's new path, which like item is relative to the root. The staging folder
// has to exist.
func (p pending) finish(
	root, item string, schema *Schema,
) (string, error) {
	folder := filepath.Join(root, item)
	aside := filepath.Join(folder, dir, "renaming")
	if len(p.files) > 0 {
		if err := p.rename(folder, aside, schema); err != nil {
			return "", err
		}
	}

	// Anywhere but where it was or where it goes, someone else moved it, and
	// it stays. Letter case doesn't count, since the folders above can be
	// partly renamed.
	if p.to != "" &&
		(fold(item) == fold(p.from) || fold(item) == fold(p.to)) {
		if item != p.to {
			if err := moveItem(root, item, p.to); err != nil {
				return "", err
			}
			item = p.to
		}
		// These held the item, so they can go.
		removeEmptyParents(root, p.from)
	}
	folder = filepath.Join(root, item)
	if err := os.Remove(pendingPath(folder)); err != nil {
		return "", invalid(pendingPath(folder), err)
	}
	crashPoint()
	return item, flush(filepath.Join(folder, dir))
}

// rename carries out both steps for the files, and gives the lockfile their
// new names.
func (p pending) rename(folder, aside string, schema *Schema) error {
	if err := p.checkAside(folder, aside); err != nil {
		return err
	}
	if p.step == stepCollect {
		err := os.Mkdir(aside, 0o755)
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return invalid(aside, err)
		}
		// It has to be on the disk before files are.
		if err := flush(filepath.Dir(aside)); err != nil {
			return err
		}
		for i, file := range p.files {
			done, err := exists(p.aside(folder, i))
			if err == nil && !done {
				err = renameNew(
					filepath.Join(folder, file.from), p.aside(folder, i))
			}
			if err != nil {
				return invalid(folder, err)
			}
		}
		if err := errors.Join(flush(aside), flush(folder)); err != nil {
			return err
		}
		p.step = stepPlace
		if err := p.save(folder); err != nil {
			return err
		}
	}

	for i, file := range p.files {
		out, err := exists(p.aside(folder, i))
		if err == nil && out {
			err = renameNew(
				p.aside(folder, i), filepath.Join(folder, file.to))
		}
		if err != nil {
			return invalid(folder, err)
		}
	}
	if err := flush(folder); err != nil {
		return err
	}

	locked, err := readLockFile(folder, schema)
	if err != nil {
		return err
	}
	names := map[FileKey]string{}
	for _, file := range p.files {
		names[file.key] = file.to
	}
	for _, key := range slices.Sorted(maps.Keys(names)) {
		if !locked.setName(key, names[key]) {
			return invalid(lockPath(folder),
				fmt.Errorf("%s is missing", key))
		}
	}
	err = writeSmall(folder, lockPath(folder), locked.encode(schema))
	if err != nil {
		return err
	}
	if err := removeEmpty(aside); err != nil &&
		!errors.Is(err, fs.ErrNotExist) {
		return invalid(aside, err)
	}
	return nil
}
