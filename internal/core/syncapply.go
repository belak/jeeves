package core

// Carrying out what sync planned. An item's new files are made in the staging
// folder of the library, its old ones moved there, its manifest saved, and
// then all of it put in place. Whenever this is cut short, a file at a name in
// a manifest has the recorded content or isn't there, and none of the item's is
// anywhere else, so the next run only has to make what is missing.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

func syncingPath(root string) string {
	return filepath.Join(root, dir, "syncing")
}

// writes says whether anything is written for an item.
func (s *Sync) writes(one *syncItem) bool {
	return one.changes() || one.m == nil || !sameRecord(one.record, one.m)
}

// dirty says whether Run would write anything.
func (s *Sync) dirty() bool {
	left, err := exists(syncingPath(s.library.Root))
	return err == nil && left || slices.ContainsFunc(s.items, s.writes)
}

// newMarker makes an empty file at path. It never writes through a link that
// is there.
func newMarker(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return invalid(path, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err == nil {
		err = f.Close()
	}
	if err != nil {
		return invalid(path, err)
	}
	return nil
}

// stops returns what an error means for the whole run, if anything: that a
// library isn't there any more, or that the disk is full or can't be written.
func (s *Sync) stops(err error) error {
	for _, root := range []string{s.library.Root, s.source.Root} {
		if err := readable(root); err != nil {
			return fmt.Errorf("%w, so `sync` stopped", err)
		}
	}
	written := probe(s.library.Root)
	full := func(err error) bool {
		return errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.EDQUOT)
	}
	switch {
	case full(err) || full(written):
		return invalid(s.library.Root,
			errors.New("the disk is full, so `sync` stopped"))
	case written != nil:
		return invalid(s.library.Root, fmt.Errorf("can't be written to any "+
			"more, as when its disk is unplugged, so `sync` stopped: %w",
			written))
	}
	return nil
}

// readable checks that a library is still there.
func readable(root string) error {
	if _, err := os.ReadFile(libraryPath(root)); err != nil {
		return invalid(root,
			errors.New("isn't there any more, or can't be read"))
	}
	return nil
}

// probe says whether something can still be written to the library. It never
// writes through a link that is there.
func probe(root string) error {
	// Where the next run clears away what a crash leaves.
	err := os.Mkdir(stagingDir(root), 0o755)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	path := filepath.Join(stagingDir(root), "probe")
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(path) }()
	_, err = f.Write(make([]byte, 4096))
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return flush(path)
}

// whole is the error of something that the run can't do without.
func (s *Sync) whole(err error) error {
	if stop := s.stops(err); stop != nil {
		return stop
	}
	return err
}

// Run carries out what was planned, and returns how many items were synced
// and removed. The errors of single items are reported as they happen, and one
// that stops the run is returned.
func (s *Sync) Run(report func(error)) (synced, removed int, err error) {
	if !s.dirty() {
		return 0, 0, nil
	}
	l := s.library
	if err := createStaging(l.Root); err != nil {
		return 0, 0, s.whole(err)
	}
	marker := syncingPath(l.Root)
	if err := newMarker(marker); err != nil {
		return 0, 0, s.whole(err)
	}
	if err := flush(filepath.Dir(marker)); err != nil {
		return 0, 0, s.whole(err)
	}
	crashPoint()
	runPoint("approved", l.Root)

	// Folders that weren't emptied, where nothing else goes.
	kept := map[string]bool{}
	// item reports the error of an item, unless it stops everything.
	item := func(err error) error {
		if stop := s.stops(err); stop != nil {
			return stop
		}
		report(err)
		return nil
	}
	fail := func(one *syncItem, err error) error {
		if one.from != "" {
			kept[fold(one.from)] = true
		}
		return item(err)
	}
	// Asked once, before anything is removed.
	back, unsure := s.stillThere()
	// Removals come first.
	for _, one := range s.items {
		if one.w != nil {
			continue
		}
		err := unsure
		if err == nil && back[norm.NFC.String(one.m.source)] {
			err = &ChangedError{Path: one.from}
		}
		if err == nil {
			err = s.remove(one)
		}
		if err == nil {
			removed++
		} else if err := fail(one, err); err != nil {
			return synced, removed, err
		}
	}
	parked := map[*syncItem]*parked{}
	stuck := map[*syncItem]bool{}
	for _, one := range s.items {
		if !s.inTheWayOfAnother(one) {
			continue
		}
		p, err := s.park(one)
		if err != nil {
			if err := fail(one, err); err != nil {
				return synced, removed, err
			}
			stuck[one] = true
			continue
		}
		parked[one] = p
	}
	for _, one := range s.items {
		if one.w == nil || !s.writes(one) || stuck[one] {
			continue
		}
		var err error
		if one.from != one.to && kept[fold(one.to)] {
			err = &ChangedError{Path: one.to}
		} else {
			err = s.update(one, parked[one])
		}
		switch {
		case err != nil:
			if err := item(err); err != nil {
				return synced, removed, err
			}
		case one.changes():
			synced++
		}
	}
	// Only now, so that what others took stays with them.
	for _, one := range s.items {
		if p := parked[one]; p != nil && !p.spent {
			if err := s.unpark(one, p); err != nil {
				if err := item(err); err != nil {
					return synced, removed, err
				}
			}
		}
	}

	if err := clearStaging(l.Root); err != nil {
		return synced, removed, s.whole(err)
	}
	if err := os.Remove(marker); err != nil {
		return synced, removed, s.whole(invalid(marker, err))
	}
	if err := flush(filepath.Dir(marker)); err != nil {
		return synced, removed, s.whole(err)
	}
	return synced, removed, nil
}

// stillThere reads the other library again, and returns the items of it that
// are chosen, so that none of those is removed. It returns an error if it
// can't tell.
func (s *Sync) stillThere() (map[string]bool, error) {
	if !slices.ContainsFunc(s.items, func(one *syncItem) bool {
		return one.w == nil
	}) {
		return nil, nil
	}
	source, err := openRoot(s.source.Root,
		map[string]Kind{s.source.kindName: s.source.Kind})
	if err != nil {
		return nil, err
	}
	// Without locks, a sync there can have started since the review.
	if source.Synced != nil {
		started, err := exists(syncingPath(source.Root))
		if err != nil || started {
			return nil, &ChangedError{Path: source.Root}
		}
	}
	check := Sync{library: s.library, source: source}
	found, chosen, err := check.walkSource()
	if err == nil && len(found.Unreadable) > 0 {
		err = &ChangedError{Path: source.Root}
	}
	out := map[string]bool{}
	for _, item := range chosen {
		out[norm.NFC.String(item)] = true
	}
	return out, err
}

// remove removes the files of an item that sync made, and its folder if that
// is empty.
func (s *Sync) remove(one *syncItem) error {
	l := s.library
	folder := filepath.Join(l.Root, one.from)
	if err := unchangedAll(folder, one.steps); err != nil {
		return err
	}
	for _, p := range one.steps {
		path := filepath.Join(folder, p.old.name)
		if err := os.Remove(path); err != nil {
			return invalid(path, err)
		}
		crashPoint()
	}
	l.removeIfEmpty(one.from)
	return l.removeManifest(one.id)
}

// removeIfEmpty removes a folder of the library, and those above it, unless
// there is something in them besides junk.
func (l *Library) removeIfEmpty(folder string) {
	if removeEmpty(filepath.Join(l.Root, folder)) == nil {
		removeEmptyParents(l.Root, folder)
	}
}

// unchangedAll checks that the old files of the steps are still as they were.
func unchangedAll(folder string, steps []step) error {
	for _, p := range steps {
		if p.old != nil {
			if err := unchanged(
				filepath.Join(folder, p.old.name), p.old.stat); err != nil {
				return err
			}
		}
	}
	return nil
}

func unchanged(path string, stat fileStat) error {
	now, err := statFile(path)
	if err != nil {
		return err
	}
	if now != stat {
		return &ChangedError{Path: path}
	}
	return nil
}

// inTheWayOfAnother says whether an item moves away from a folder that
// another one is coming to.
func (s *Sync) inTheWayOfAnother(one *syncItem) bool {
	if one.w == nil || one.from == "" || one.from == one.to {
		return false
	}
	return slices.ContainsFunc(s.items, func(o *syncItem) bool {
		return o != one && o.w != nil && o.from != o.to &&
			fold(o.to) == fold(one.from)
	})
}

// parked are the files of an item that were moved to staging before its turn.
type parked struct {
	folder string // where they are, each with the number of its step
	// spent is set once the manifest says what the item will be.
	spent bool
}

// park moves the files of an item out of the way, and takes them out of its
// manifest, since others can get their names.
func (s *Sync) park(one *syncItem) (*parked, error) {
	l := s.library
	from := filepath.Join(l.Root, one.from)
	if err := unchangedAll(from, one.steps); err != nil {
		return nil, err
	}
	p := &parked{folder: filepath.Join(
		stagingDir(l.Root), "parked-"+strconv.Itoa(one.id))}
	if err := os.Mkdir(p.folder, 0o755); err != nil {
		return nil, invalid(p.folder, err)
	}
	for i, step := range one.steps {
		if step.old == nil {
			continue
		}
		err := renameNew(filepath.Join(from, step.old.name),
			filepath.Join(p.folder, strconv.Itoa(i)))
		if err != nil {
			return nil, err
		}
	}
	stripped := *one.m
	stripped.files = nil
	if err := l.saveManifest(&stripped); err != nil {
		return nil, err
	}
	l.removeIfEmpty(one.from)
	return p, nil
}

// unpark puts back the files of an item that failed. If one can't be, because
// it was used or its name is taken, none is, so that its manifest is never
// left with a part of them. The next run makes them again.
func (s *Sync) unpark(one *syncItem, p *parked) error {
	l := s.library
	folder := filepath.Join(l.Root, one.from)
	var moves [][2]string
	for i, step := range one.steps {
		if step.old == nil {
			continue
		}
		from := filepath.Join(p.folder, strconv.Itoa(i))
		to := filepath.Join(folder, step.old.name)
		there, err := exists(from)
		if err != nil {
			return err
		}
		taken, err := exists(to)
		if err != nil {
			return err
		}
		if there && !taken {
			moves = append(moves, [2]string{from, to})
		}
	}
	if len(moves) == 0 || len(moves) != len(one.m.files) {
		return nil
	}
	if err := l.makeFolder(one.from); err != nil {
		return err
	}
	// First, so that none of them is there without being known.
	if err := l.saveManifest(one.m); err != nil {
		return err
	}
	for _, move := range moves {
		if err := renameNew(move[0], move[1]); err != nil {
			return err
		}
	}
	return flush(folder)
}

// makeFolder makes a folder of the library, and those above it, one at a time
// below the root, which has to be there.
func (l *Library) makeFolder(folder string) error {
	if err := checkParents(l.Root, folder+"/x"); err != nil {
		return invalid(folder, err)
	}
	above := l.Root
	for name := range strings.SplitSeq(folder, "/") {
		above = filepath.Join(above, name)
		err := os.Mkdir(above, 0o755)
		if err == nil {
			err = flush(filepath.Dir(above))
		}
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return invalid(above, err)
		}
	}
	return nil
}

// update makes one item what it should be. p has its old files if they were
// moved out of the way already.
func (s *Sync) update(one *syncItem, p *parked) error {
	l := s.library
	release, err := s.hold(one.w.source)
	if err != nil {
		return err
	}
	defer release()
	w, err := s.wantedNow(one.w.source)
	if err != nil {
		return err
	}
	w.item.Path = one.to
	if !w.sameAs(one.w) {
		return &ChangedError{Path: filepath.Join(s.source.Root, w.source)}
	}
	record := one.record
	if !one.changes() {
		return l.saveManifest(record)
	}

	from := filepath.Join(l.Root, one.from)
	old := func(i int) string {
		if p != nil {
			return filepath.Join(p.folder, strconv.Itoa(i))
		}
		return filepath.Join(from, one.steps[i].old.name)
	}
	staging := filepath.Join(stagingDir(l.Root), strconv.Itoa(one.id))
	if err := os.Mkdir(staging, 0o755); err != nil {
		return invalid(staging, err)
	}
	staged, err := s.produce(one, staging, old)
	if err != nil {
		return err
	}

	// The old files that don't stay where they are make room.
	moves := one.from != "" && one.from != one.to
	replaced := func(step step) bool {
		return step.old != nil && step.act == retagFile && !moves &&
			p == nil && step.old.name == step.name
	}
	if p == nil {
		if err := unchangedAll(from, one.steps); err != nil {
			return err
		}
	}
	for i, step := range one.steps {
		leaves := step.old != nil && !replaced(step) &&
			(moves || step.act != keepFile || step.rename)
		if !leaves {
			continue
		}
		aside := filepath.Join(staging, "old-"+strconv.Itoa(i))
		if err := renameNew(old(i), aside); err != nil {
			return err
		}
		if step.act == keepFile {
			staged[i] = aside
		}
	}
	if moves && p == nil {
		l.removeIfEmpty(one.from)
	}
	if err := l.makeFolder(one.to); err != nil {
		return err
	}
	// The folders can be there already, in another letter case.
	record.path = l.spelled(one.to)
	if p != nil {
		p.spent = true
	}
	if err := l.saveManifest(record); err != nil {
		return err
	}

	folder := filepath.Join(l.Root, one.to)
	for i, step := range one.steps {
		if staged[i] == "" || step.act == removeFile {
			continue
		}
		path := filepath.Join(folder, step.name)
		if replaced(step) {
			if err := publish(staged[i], path); err != nil {
				return err
			}
			continue
		}
		err := renameNew(staged[i], path)
		if errors.Is(err, fs.ErrExist) {
			return invalid(filepath.Join(one.to, step.name), errInTheWay)
		}
		if err != nil {
			return err
		}
	}
	if err := flush(folder); err != nil {
		return err
	}
	if err := os.RemoveAll(staging); err != nil {
		return invalid(staging, err)
	}
	return nil
}

// produce makes the new files of an item in its staging folder, and notes
// them in its record. It returns their paths, by step.
func (s *Sync) produce(
	one *syncItem, staging string, old func(int) string,
) ([]string, error) {
	l := s.library
	w, record := one.w, one.record
	staged := make([]string, len(one.steps))
	var todo []int
	for i, p := range one.steps {
		if p.act == makeFile || p.act == retagFile {
			todo = append(todo, i)
			staged[i] = filepath.Join(staging,
				strconv.Itoa(i)+extension(p.name))
		}
	}
	err := atOnce(len(todo), func(n int) error {
		i := todo[n]
		p := one.steps[i]
		doing := "copying"
		switch {
		case p.act == retagFile:
			doing = "tagging"
		case p.file < len(w.files) && w.files[p.file].made != madeCopy:
			doing = "converting"
		}
		l.progress(doing + " " + escape(filepath.Join(one.to, p.name)))
		var file claim
		var err error
		if p.file >= len(w.files) {
			added := w.added[p.file-len(w.files)]
			file.hash = added.Data.Hash
			err = writeFile(staged[i], added, w.content)
		} else {
			file, err = s.produceMedia(one, p, old, i, staged[i])
		}
		if err != nil {
			return err
		}
		if err := flush(staged[i]); err != nil {
			return err
		}
		stat, err := statFile(staged[i])
		if err != nil {
			return err
		}
		file.name = p.name
		record.files[p.file].claim = file.with(stat)
		return nil
	})
	return staged, err
}

// produceMedia makes the file of one step at to, and returns its content identity.
func (s *Sync) produceMedia(
	one *syncItem, p step, old func(int) string, i int, to string,
) (claim, error) {
	l := s.library
	from := one.w.files[p.file]
	converted := from.made != madeCopy
	var hash ContentHash
	var fingerprint string
	switch {
	case !converted:
		if err := copyChecked(from.path, to); err != nil {
			return claim{}, err
		}
		hash, fingerprint = from.hash, from.fingerprint
	case p.act == retagFile:
		if err := copyChecked(old(i), to); err != nil {
			return claim{}, err
		}
		if err := keepMode(old(i), to); err != nil {
			return claim{}, err
		}
		hash, fingerprint = p.old.hash, p.old.fingerprint
	default:
		if err := l.target.Conversion.Convert(from.path, to); err != nil {
			return claim{}, invalid(from.path, err)
		}
		crashPoint()
		data, err := l.readFile(to)
		if err != nil {
			return claim{}, err
		}
		hash, fingerprint = data.Hash, data.identity().syncFingerprint()
	}
	fields := effective(l.Kind.Schema(), &one.w.item, p.file)
	extra := one.w.item.Files[p.file].Extra
	var err error
	if write := l.target.Write; write != nil {
		err = write(to, from.path, fields, extra, one.w.content)
	} else {
		err = l.Kind.(Writer).Write(to, fields, extra, one.w.content)
	}
	if err != nil {
		return claim{}, invalid(from.path, err)
	}
	runPoint("written", to)
	data, err := l.verify(to, hash, fingerprint, fields, extra)
	if err != nil {
		return claim{}, invalid(from.path, err)
	}
	if data.Hash == "" {
		return claim{}, invalid(from.path, errors.New("sync needs a stable content hash"))
	}
	crashPoint()
	// What it was made from has to be what was reviewed.
	runPoint("made", from.path)
	return claim{hash: data.Hash, fingerprint: data.identity().syncFingerprint()},
		unchanged(from.path, from.stat)
}

// spelled returns a folder's path as the filesystem has it, which can differ
// in letter case from what was asked for if another item made a folder above
// it.
func (l *Library) spelled(path string) string {
	found, err := l.Relative(filepath.Join(l.Root, path))
	if err != nil || fold(found) != fold(path) ||
		norm.NFC.String(found) == norm.NFC.String(path) {
		return path
	}
	return found
}
