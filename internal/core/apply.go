package core

import (
	"bytes"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
)

// Apply makes the changes in an approved plan, if they are still the ones
// needed, and returns the item's path afterwards.
func (l *Library) Apply(approved *Plan) (path string, err error) {
	folder := filepath.Join(l.Root, approved.Item)
	g, err := takeItem(folder)
	if err != nil {
		return "", err
	}
	defer g.Close()

	now, err := l.plan(approved.Item)
	if err != nil {
		return "", err
	}
	if !bytes.Equal(now.texts.lock, approved.texts.lock) ||
		!bytes.Equal(now.texts.overrides, approved.texts.overrides) ||
		(now.texts.overrides == nil) != (approved.texts.overrides == nil) ||
		!reflect.DeepEqual(now.Changes, approved.Changes) {
		return "", &ChangedError{Path: approved.Item}
	}

	// Without a pending.toml, anything there was left by someone else.
	aside := filepath.Join(folder, dir, "renaming")
	if err := removeEmpty(aside); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", invalid(aside, err)
	}
	if err := createStaging(folder); err != nil {
		return "", err
	}
	defer func() {
		// Best effort, since the next run empties it too.
		if err != nil {
			_ = clearStaging(folder)
		}
	}()
	renames := pending{step: stepCollect}
	written := map[FileKey]bool{}
	for _, change := range now.Changes {
		switch c := change.(type) {
		case Set:
			if c.File != "" {
				written[c.File] = true
				continue
			}
			for _, file := range now.desired.Files {
				written[file.Key] = true
			}
		case Drop:
			written[c.File] = true
		}
	}
	for i := range now.desired.Files {
		if !written[now.desired.Files[i].Key] {
			continue
		}
		err := l.write(&now.desired, &now.desired.Files[i], now.files[i],
			stagingDir(folder))
		if err != nil {
			return "", err
		}
	}

	for _, change := range now.Changes {
		c, ok := change.(Rename)
		switch {
		case !ok:
		case c.File == "":
			renames.from, renames.to = approved.Item, c.To
		default:
			for i, file := range now.desired.Files {
				if file.Key == c.File {
					// The name on disk can differ from the lockfile's in
					// Unicode form.
					from := filepath.Base(now.files[i].path)
					renames.files = append(renames.files,
						fileRename{c.File, from, c.To})
				}
			}
		}
	}
	item := approved.Item
	if len(renames.files) > 0 || renames.to != "" {
		if err := renames.save(folder); err != nil {
			return "", err
		}
		item, err = renames.finish(l.Root, item, l.Kind.Schema())
		if err != nil {
			return "", err
		}
	}
	return item, clearStaging(filepath.Join(l.Root, item))
}

// write writes one file's fields to a copy, checks it, and swaps it in.
func (l *Library) write(
	item *Item, file *File, found foundFile, staging string,
) error {
	writer, ok := l.Kind.(Writer)
	if !ok {
		return invalid(found.path, errors.New("this kind can't be written yet"))
	}
	staged := filepath.Join(staging, filepath.Base(found.path))
	if err := copyFile(found.path, staged); err != nil {
		return err
	}
	crashPoint()

	fields := Fields{}
	for _, def := range l.Kind.Schema().Fields {
		if value := item.Value(file, def.Name); def.InFiles() && value != nil {
			fields[def.Name] = value
		}
	}
	if err := writer.Write(staged, fields); err != nil {
		return invalid(found.path, err)
	}
	crashPoint()
	if err := l.verify(staged, found, fields); err != nil {
		return invalid(found.path, err)
	}

	// Flushed before it might lose the permission to be opened.
	if err := flush(staged); err != nil {
		return err
	}
	if err := keepMode(found.path, staged); err != nil {
		return err
	}
	stat, err := statFile(found.path)
	if err != nil {
		return err
	}
	if stat != found.stat {
		path, err := filepath.Rel(l.Root, found.path)
		if err != nil {
			return invalid(found.path, err)
		}
		return &ChangedError{Path: path}
	}
	return publish(staged, found.path)
}

// verify reads a written copy back, and compares it with what it should hold.
func (l *Library) verify(path string, found foundFile, fields Fields) error {
	data, err := l.readFile(path)
	if err != nil {
		return err
	}
	for _, def := range l.Kind.Schema().Fields {
		got := data.Fields[def.Name]
		if isEmpty(got) {
			got = nil
		}
		if def.InFiles() && !valuesEqual(got, fields[def.Name]) {
			return unwritten(def.Name)
		}
	}
	if len(data.Extra) > 0 {
		return unwritten(data.Extra[0].Name)
	}
	if data.HashType != HashUnstable && data.Hash != found.hash {
		return unwritten("the audio")
	}
	return nil
}

func unwritten(what string) error {
	return errors.New(
		"not changed, because " + what + " didn't read back as written")
}
