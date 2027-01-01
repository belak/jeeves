package core

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"golang.org/x/text/unicode/norm"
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

	now, err := l.planWith(approved.Item, approved.after, approved.asked)
	if err != nil {
		return "", err
	}
	if !now.texts.equal(approved.texts) ||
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
	// What of the new texts is on the disk, for an error later on.
	saved := ""
	defer func() {
		if err != nil && saved != "" {
			err = &SavedError{saved, err}
		}
	}()
	save := func(what, path string, old, text []byte) error {
		if bytes.Equal(old, text) && (old == nil) == (text == nil) {
			return nil
		}
		err := writeSmall(folder, path, text)
		// It can be there although flushing it failed.
		disk, readErr := os.ReadFile(path)
		if saved == "" && readErr == nil && bytes.Equal(disk, text) {
			saved = what
		}
		return err
	}
	// Before anything else, since one can hold what writing the files removes.
	for _, change := range now.Changes {
		if file, ok := change.(Add); ok {
			l.progress("adding " + escape(
				filepath.Join(approved.Item, file.Name)))
			if err := l.add(folder, file, now.content); err != nil {
				return "", err
			}
		}
	}
	if after := now.after; after != nil {
		// In this order, so that fix can carry on after a crash.
		err := save("new metadata is", lockPath(folder),
			now.texts.lock, after.lock)
		if err == nil {
			err = save("overrides are", overridesPath(folder),
				now.texts.overrides, after.overrides)
		}
		if err != nil {
			return "", err
		}
	}

	renames := pending{step: stepCollect}
	written := rewritten(now.Changes, now.desired.Files)
	for i := range now.desired.Files {
		if !written[now.desired.Files[i].Key] {
			continue
		}
		l.progress("tagging " + escape(
			filepath.Join(approved.Item, filepath.Base(now.files[i].path))))
		now.files[i].stat, err = l.write(&now.desired, &now.desired.Files[i],
			now.files[i], stagingDir(folder), now.content)
		if err != nil {
			return "", err
		}
	}

	for _, change := range now.Changes {
		c, ok := change.(Rename)
		switch {
		case !ok:
		case c.File == "":
			l.progress(fmt.Sprintf("moving %s to %s",
				escape(approved.Item), escape(c.To)))
			renames.from, renames.to = approved.Item, c.To
		default:
			for i, file := range now.desired.Files {
				if file.Key == c.File {
					// The name on disk can differ from the lockfile's in
					// Unicode form.
					from := filepath.Base(now.files[i].path)
					l.progress(fmt.Sprintf("renaming %s to %s", escape(
						filepath.Join(approved.Item, from)), escape(c.To)))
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
	l.remember(item, now)
	return item, clearStaging(filepath.Join(l.Root, item))
}

// rewritten says which files the changes write to, rather than only rename.
func rewritten(changes []Change, files []File) map[FileKey]bool {
	out := map[FileKey]bool{}
	for _, change := range changes {
		switch c := change.(type) {
		case Set:
			if c.File != "" {
				out[c.File] = true
				continue
			}
			for _, file := range files {
				out[file.Key] = true
			}
		case Drop:
			out[c.File] = true
		}
	}
	return out
}

// checkPlain refuses a lockfile or overrides that isn't a regular file, since
// saving one would put a file of its own in the place of a link.
func checkPlain(item string) error {
	for _, path := range []string{lockPath(item), overridesPath(item)} {
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return invalid(path, err)
		case !info.Mode().IsRegular():
			return invalid(path, errNotRegular)
		}
	}
	return nil
}

// remember saves hashing the files again just because they were written or
// renamed.
func (l *Library) remember(item string, plan *Plan) {
	folder := filepath.Join(l.Root, item)
	hashed := entries{}
	for i, file := range plan.desired.Files {
		found := plan.files[i]
		if !found.slow {
			continue
		}
		stat, err := statFile(filepath.Join(folder, file.Name))
		// Anything else means that someone changed it since.
		if err == nil && found.stat.movedTo(stat) {
			name := norm.NFC.String(file.Name)
			hashed.set(name, stat, found.hash)
		}
	}
	l.cache.save(folder, hashed)
}

// add puts a new file in an item's folder. The name has to be free.
func (l *Library) add(folder string, file Add, content Content) error {
	staged := filepath.Join(stagingDir(folder), "new")
	if err := writeFile(staged, NewFile(file), content); err != nil {
		return err
	}
	crashPoint()
	path := filepath.Join(folder, file.Name)
	runPoint("adding", path)
	err := renameNew(staged, path)
	if errors.Is(err, fs.ErrExist) {
		relative, err := filepath.Rel(l.Root, path)
		if err != nil {
			return invalid(path, err)
		}
		return &ChangedError{Path: relative}
	}
	if err != nil {
		return err
	}
	return flush(folder)
}

// write writes one file's fields to a copy, checks it, and swaps it in. It
// returns the stat of what is then there.
func (l *Library) write(
	item *Item, file *File, found foundFile, staging string, content Content,
) (fileStat, error) {
	if err := l.replace(item, file, found, staging, content); err != nil {
		return fileStat{}, err
	}
	return statFile(found.path)
}

func (l *Library) replace(
	item *Item, file *File, found foundFile, staging string, content Content,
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

	fields := l.Kind.Schema().inFiles(item, file)
	if err := writer.Write(staged, fields, file.Extra, content); err != nil {
		// What a picture is made from can be another file, which it names.
		var changed *ChangedError
		if errors.As(err, &changed) {
			return err
		}
		return invalid(found.path, err)
	}
	crashPoint()
	if _, err := l.verify(staged, found.hash, found.identity.syncFingerprint(),
		fields, file.Extra); err != nil {
		if stale := l.stale(found); stale != nil {
			return stale
		}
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

// stale returns the error for a file whose cached hash is no longer true, and
// forgets the item.
func (l *Library) stale(found foundFile) error {
	if !found.recalled {
		return nil
	}
	hash, err := l.Kind.Hash(found.path)
	if err != nil || hash == found.hash {
		return nil
	}
	l.cache.drop(filepath.Dir(found.path))
	path, err := filepath.Rel(l.Root, found.path)
	if err != nil {
		return invalid(found.path, err)
	}
	return &WrongContentError{
		Path: path, Key: found.key, Expected: found.hash, Found: hash,
	}
}

// verify reads a written copy back, and compares it with what it should hold.
func (l *Library) verify(
	path string, hash ContentHash, fingerprint string, fields Fields, extra []Extra,
) (FileData, error) {
	data, err := l.readFile(path)
	if err != nil {
		return FileData{}, err
	}
	if what := l.differs(data, hash, fields, extra); what != "" {
		return FileData{}, unwritten(what)
	}
	if fingerprint != "" &&
		data.identity().syncFingerprint() != fingerprint {
		return FileData{}, unwritten(mediaContent)
	}
	return data, nil
}

// inFiles are the values that a file of the item should hold.
func (s *Schema) inFiles(item *Item, file *File) Fields {
	out := Fields{}
	for _, def := range s.Fields {
		if value := item.Value(file, def.Name); def.InFiles() && value != nil {
			out[def.Name] = value
		}
	}
	return out
}

const mediaContent = "the media content"

// differs names something about a file that isn't as it should be, or returns
// "".
func (l *Library) differs(
	data FileData, hash ContentHash, fields Fields, extra []Extra,
) string {
	for _, def := range l.Kind.Schema().Fields {
		got := data.Fields[def.Name]
		if isEmpty(got) {
			got = nil
		}
		if def.InFiles() && !valuesEqual(got, fields[def.Name]) {
			return def.Name
		}
	}
	if name, ok := differs(data.Extra, extra); ok {
		return name
	}
	if data.HashType != HashUnstable && data.Hash != hash {
		return mediaContent
	}
	return ""
}

// differs names one that only one of the two has, or has more often.
func differs(a, b []Extra) (string, bool) {
	left := slices.Clone(b)
	for _, extra := range a {
		i := slices.IndexFunc(left, func(e Extra) bool {
			return e.Name == extra.Name && valuesEqual(e.Value, extra.Value)
		})
		if i < 0 {
			return extra.Name, true
		}
		left = slices.Delete(left, i, i+1)
	}
	if len(left) > 0 {
		return left[0].Name, true
	}
	return "", false
}

func unwritten(what string) error {
	return errors.New(
		"not changed, because " + what + " didn't read back as written")
}
