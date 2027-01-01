package core

// Adding new files to an item that exists, such as the next book of a series.
// They are finished in the item's staging folder, and the rest of the item
// stays as it is.

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"

	"golang.org/x/text/unicode/norm"
)

// existing is an item that an input is added to, as it was when read.
type existing struct {
	path    string
	texts   texts
	locked  lock
	raw     lockFile
	desired Item // what its files hold, since it has to be settled
	// others is what its folder holds besides its files, by name.
	others map[string]string
	// warnings are about the files that are there.
	warnings []string
}

// AddTo makes an import add to this item, which has to match its lockfile.
func (l *Library) AddTo(input *Input, item string) error {
	if _, ok := l.Kind.(Collector); !ok {
		return invalid(item, errors.New(
			"files can't be added to an item of this kind"))
	}
	plan, err := l.Plan(item)
	if err != nil {
		return err
	}
	if len(plan.Changes) > 0 {
		return invalid(item, errors.New("doesn't match its metadata, so run "+
			"`jeeves fix` before adding to it"))
	}
	into := &existing{path: item, texts: plan.texts, desired: plan.desired,
		warnings: plan.Warnings}
	into.locked, into.raw, err = l.parseLock(item, plan.texts.lock)
	if err != nil {
		return err
	}
	if into.others, err = list(filepath.Join(l.Root, item)); err != nil {
		return err
	}
	for _, file := range into.desired.Files {
		delete(into.others, norm.NFC.String(file.Name))
	}
	for i, media := range input.media {
		if name, ok := into.holds(media.identity.Hash); ok {
			return input.managed(i, filepath.Join(item, name))
		}
	}
	input.into = into
	return nil
}

// EntryID is the entry of the item that the input is added to, or "" if that
// has none.
func (in *Input) EntryID() string {
	if in.into == nil || in.into.raw.metadata == noMetadata {
		return ""
	}
	return in.into.raw.metadata
}

// managed is the error for a file that the library already has.
func (in *Input) managed(file int, found string) error {
	return invalid(in.path(in.files[file].Name),
		errors.New("already in the library: "+found))
}

// holds returns the file with this content, if there is one.
func (e *existing) holds(hash ContentHash) (string, bool) {
	for _, file := range e.desired.Files {
		if hash != "" && e.locked.hashes[file.Key] == hash {
			return file.Name, true
		}
	}
	return "", false
}

// has returns the file that is this part, if there is one.
func (e *existing) has(part Part) (string, bool) {
	for i, file := range e.raw.files {
		id, _ := file.table["metadata_id"].(string)
		if part.is(id) {
			return e.desired.Files[i].Name, true
		}
	}
	return "", false
}

// keys are those of its files.
func (e *existing) keys() []FileKey {
	var out []FileKey
	for _, file := range e.raw.files {
		out = append(out, file.key)
	}
	return out
}

// is says whether the part has this ID, or had it before it was merged.
func (p Part) is(id string) bool {
	return id != "" && (p.ID == id || slices.Contains(p.Former, id))
}

// itemOf finds the item that an entry's new files belong to, or "". Items that
// can't be read are left out. The warning is about a file that is an item of
// its own, although it is a part of the entry too.
func (l *Library) itemOf(entry Entry) (item, warning string, err error) {
	items, err := l.Items([]string{l.Root})
	if err != nil {
		return "", "", err
	}
	for _, path := range items.Items {
		read, err := readTexts(filepath.Join(l.Root, path))
		if err != nil {
			continue
		}
		_, raw, err := l.parseLock(path, read.lock)
		if err != nil {
			continue
		}
		switch {
		case raw.metadata == entry.ID && item != "":
			return "", "", errors.New(escape(item) + " and " + escape(path) +
				" are both " + escape(entry.ID) + ", so choose one with --to")
		case raw.metadata == entry.ID:
			item = path
		case len(raw.files) == 1:
			id, _ := raw.files[0].table["metadata_id"].(string)
			if slices.ContainsFunc(entry.Parts,
				func(p Part) bool { return p.is(id) }) {
				warning = path + " is of " + entry.ID + " too. To have them in " +
					"one item, stop here and run `jeeves update --metadata " +
					entry.ID + "` on that first"
			}
		}
	}
	if item != "" {
		// It is too late for that.
		warning = ""
	}
	return item, warning, nil
}

// join starts a draft with the lockfile and overrides of the item that the
// input is added to.
func (d *Draft) join(into *existing) {
	d.into = into
	d.lock = into.raw
	d.lock.files = slices.Clone(into.raw.files)
	d.Overrides = into.texts.overrides
}

// existed is how many files of the draft's lockfile aren't new.
func (d *Draft) existed() int {
	if d.into == nil {
		return 0
	}
	return len(d.into.raw.files)
}

// onlyNew takes out the files that the item has, which have to stay as they
// are.
func (d *Draft) onlyNew(desired *Item) error {
	was, n := &d.into.desired, d.existed()
	rest := Item{Path: desired.Path, Fields: desired.Fields,
		Files: desired.Files[:n]}
	if len(diff(d.library.Kind.Schema(), was, &rest)) > 0 {
		return &OverridableError{invalid(d.into.path, errors.New(
			"this would change more than the new files, so use `jeeves edit` "+
				"for that"))}
	}
	desired.Files = desired.Files[n:]
	return nil
}

// adopt finds the new files that an import left behind when it was cut short.
// Their names are theirs to take, and they keep their IDs.
func (d *Draft) adopt(desired *Item) (map[int]string, error) {
	l := d.library
	schema := l.Kind.Schema()
	out := map[int]string{}
	for i := range desired.Files {
		file := &desired.Files[i]
		path, ok := d.into.others[norm.NFC.String(file.Name)]
		if !ok {
			continue
		}
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			continue
		}
		data, err := l.readFile(path)
		if err != nil {
			continue // It is someone else's, so its name is taken.
		}
		hash := d.input.media[d.order[i]].identity.Hash
		if d.formats[i].Produce != nil {
			hash = data.Hash // Only known once it is converted.
		}
		fields := schema.inFiles(desired, file)
		id, name := schema.id(data.Fields), schema.idField()
		if name != "" {
			fields[name] = Text(id)
		}
		if name != "" && id == "" ||
			l.differs(data, hash, fields, file.Extra) != "" {
			continue
		}
		if name != "" {
			file.Fields[name] = Text(id)
			d.lock.files[d.existed()+i].table[name] = id
		}
		out[i] = path
	}
	return out, nil
}

// nextPath is where new overrides wait until the lockfile names their files.
func nextPath(item string) string {
	return filepath.Join(item, dir, "overrides.next.toml")
}

// insert adds the new files to the item. A run that is cut short leaves the
// item as it was, perhaps with new files beside it, or else Recover can finish
// it.
func (i *Import) insert() (err error) {
	l, into := i.library, i.into
	folder := filepath.Join(l.Root, into.path)
	g, err := takeItem(folder)
	if err != nil {
		return err
	}
	defer g.Close()
	if err := into.unchanged(l); err != nil {
		return err
	}
	if err := checkPlain(folder); err != nil {
		return err
	}
	if err := createStaging(folder); err != nil {
		return err
	}
	// Best effort, since the next run empties it too.
	defer func() { _ = clearStaging(folder) }()

	staged := filepath.Join(stagingDir(folder), "new")
	if err := os.Mkdir(staged, 0o755); err != nil {
		return invalid(staged, err)
	}
	if err := openUp(staged); err != nil {
		return invalid(staged, err)
	}
	made, slow, err := i.make(staged)
	if err != nil {
		return err
	}
	for n := range i.desired.Files {
		if err := i.checkMade(staged, n, made.files[i.existed+n]); err != nil {
			return err
		}
	}
	runPoint("staged", staged)

	text := made.encode(l.Kind.Schema())
	var moved []string
	defer func() {
		if err == nil {
			return
		}
		// It can be there although flushing it failed.
		disk, readErr := os.ReadFile(lockPath(folder))
		if readErr != nil || slices.Equal(disk, text) {
			err = &SavedError{"new metadata is", err}
			return
		}
		for _, path := range moved {
			_ = os.Remove(path)
		}
		_ = os.Remove(nextPath(folder))
	}()
	for n, file := range i.desired.Files {
		if _, ok := i.adopted[n]; ok {
			continue
		}
		to := filepath.Join(folder, file.Name)
		runPoint("adding", to)
		err := renameNew(filepath.Join(staged, file.Name), to)
		if errors.Is(err, fs.ErrExist) {
			return &ChangedError{filepath.Join(into.path, file.Name)}
		}
		if err != nil {
			return err
		}
		moved = append(moved, to)
	}
	if err := flush(folder); err != nil {
		return err
	}
	waits := !(texts{overrides: i.overrides}).equal(
		texts{overrides: into.texts.overrides})
	if waits {
		err := writeSmall(folder, nextPath(folder), i.overrides)
		if err != nil {
			return err
		}
	}
	if err := writeSmall(folder, lockPath(folder), text); err != nil {
		return err
	}
	if waits {
		if err := takeNext(folder); err != nil {
			return err
		}
	}

	known := l.cache.load(folder)
	for name, entry := range slow.cached(l, into.path) {
		known[name] = entry
	}
	l.cache.save(folder, known)
	return nil
}

// unchanged makes sure that the item is still what the review was about.
func (e *existing) unchanged(l *Library) error {
	now, err := l.plan(e.path)
	if err != nil {
		return err
	}
	if !now.texts.equal(e.texts) || len(now.Changes) > 0 ||
		!reflect.DeepEqual(now.desired, e.desired) {
		return &ChangedError{e.path}
	}
	return nil
}

// checkMade checks a finished file, and one that an earlier run left in its
// place.
func (i *Import) checkMade(staged string, n int, entry lockEntry) error {
	l := i.library
	file := &i.desired.Files[n]
	input := i.order[n]
	text, _ := entry.table["hash"].(string)
	hash := ContentHash(text)
	// A book can become one that is there only by being converted.
	if name, ok := i.into.holds(hash); ok {
		return i.input.managed(input, filepath.Join(i.into.path, name))
	}
	paths := []string{filepath.Join(staged, file.Name)}
	if left, ok := i.adopted[n]; ok {
		paths = append(paths, left)
	}
	fields := l.Kind.Schema().inFiles(&i.desired, file)
	for _, path := range paths {
		data, err := l.readFile(path)
		if err != nil {
			return err
		}
		if what := l.differs(data, hash, fields, file.Extra); what != "" {
			return invalid(filepath.Join(i.into.path, file.Name), errors.New(
				"is there already, or isn't what the review showed: "+what+
					" differs"))
		}
	}
	return nil
}

// takeNext puts the overrides that waited in place.
func takeNext(folder string) error {
	path := overridesPath(folder)
	found, err := exists(path)
	if err != nil {
		return invalid(path, err)
	}
	if found {
		if err := keepMode(path, nextPath(folder)); err != nil {
			return err
		}
	}
	return publish(nextPath(folder), path)
}

// finishAdding settles overrides that wait: the lockfile either has their files
// by now, or never will.
func (l *Library) finishAdding(item string) error {
	folder := filepath.Join(l.Root, item)
	next := nextPath(folder)
	if _, err := statFile(next); err != nil {
		return err
	}
	text, err := os.ReadFile(next)
	if err != nil {
		return invalid(next, err)
	}
	read, err := readTexts(folder)
	if err != nil {
		return err
	}
	locked, _, err := l.parseLock(item, read.lock)
	if err != nil {
		return err
	}
	if _, err := readOverrides(
		next, text, locked, l.Kind.Schema()); err == nil {
		return takeNext(folder)
	}
	if err := os.Remove(next); err != nil {
		return invalid(next, err)
	}
	crashPoint()
	return flush(filepath.Dir(next))
}
