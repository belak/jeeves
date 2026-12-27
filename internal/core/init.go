package core

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// Init makes start the root of a new library, and returns the path of its
// library.toml.
func Init(start, kind string, kinds map[string]Kind) (string, error) {
	found, ok := kinds[kind]
	if !ok {
		return "", errors.New("unknown kind: " + kind)
	}
	root, err := resolve(start)
	if err != nil {
		return "", err
	}
	for above := root; ; above = filepath.Dir(above) {
		is, err := exists(libraryPath(above))
		if err != nil {
			return "", invalid(above, err)
		}
		if is {
			return "", invalid(root,
				fmt.Errorf("already in the library %s", above))
		}
		if above == filepath.Dir(above) {
			break
		}
	}

	folder, path := filepath.Join(root, dir), libraryPath(root)
	err = os.Mkdir(folder, 0o755)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return "", invalid(folder, err)
	}
	if err := writeNew(path, found.DefaultConfig()); err != nil {
		return "", err
	}
	return path, errors.Join(flush(folder), flush(root))
}

// writeNew makes a file that isn't there yet, with all of its content or none.
func writeNew(path, content string) error {
	// One can be left by a run that was cut short.
	unfinished := path + ".new"
	err := os.Remove(unfinished)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return invalid(unfinished, err)
	}
	file, err := os.OpenFile(
		unfinished, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return invalid(unfinished, err)
	}
	// Best effort, and nothing is there after the rename.
	defer func() { _ = os.Remove(unfinished) }()
	_, err = file.WriteString(content)
	if err := errors.Join(err, file.Close()); err != nil {
		return invalid(unfinished, err)
	}
	if err := flush(unfinished); err != nil {
		return err
	}
	crashPoint()
	return renameNew(unfinished, path)
}
