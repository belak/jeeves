package core

// Comparing the files of one item with what is wanted of it.

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

// hasForeign says whether an item's folder holds something that its manifest
// doesn't name.
func (l *Library) hasForeign(folder string, m *manifest) bool {
	if folder == "" || m == nil {
		return false
	}
	entries, err := os.ReadDir(filepath.Join(l.Root, folder))
	if err != nil {
		return false
	}
	own := map[string]bool{}
	for _, file := range m.files {
		own[norm.NFC.String(file.name)] = true
	}
	return slices.ContainsFunc(entries, func(e fs.DirEntry) bool {
		return !own[norm.NFC.String(e.Name())] && !isJunk(e.Name())
	})
}

// filesIn lists what is in a folder of the library, if there is one.
func (l *Library) filesIn(folder string) (map[string]string, error) {
	// A link could lead anywhere.
	if err := checkParents(l.Root, folder); err != nil {
		return nil, invalid(folder, err)
	}
	full := filepath.Join(l.Root, folder)
	info, err := os.Lstat(full)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, unix.ENOTDIR):
		return nil, nil
	case err != nil:
		return nil, invalid(folder, err)
	case !info.IsDir():
		return nil, invalid(folder, errInTheWay)
	}
	return list(full)
}

var errInTheWay = errors.New(
	"is in the way, since it isn't from Jeeves, so move or delete it")

// onDisk is a file of an item that is found in its folder.
type onDisk struct {
	claim // with the name, size, and time that it has
	stat  fileStat
}

// matches says whether a file has the recorded size and time. Where times are
// in steps of 2 seconds, one that close is the same.
func (c claim) matches(stat fileStat) bool {
	off := time.Unix(stat.modified.Unix()).Sub(c.modified).Abs()
	return stat.size == c.size &&
		(off == 0 || stat.coarse && off <= 2*time.Second)
}

func (c claim) with(stat fileStat) claim {
	c.size, c.modified = stat.size, time.Unix(stat.modified.Unix()).UTC()
	return c
}

// look finds a file of the manifest. The hash of one whose size or time
// changed is read.
func (l *Library) look(
	found map[string]string, file syncedFile,
) (diskState, onDisk, error) {
	name := norm.NFC.String(file.name)
	path, ok := found[name]
	if !ok {
		return diskGone, onDisk{}, nil
	}
	stat, err := statFile(path)
	if err != nil {
		return 0, onDisk{}, err
	}
	// What is recorded stays, also if the time here is only close to it.
	out := onDisk{file.claim, stat}
	recorded := file.matches(stat)
	if !recorded {
		out.claim = file.with(stat)
	}
	out.name = filepath.Base(path)
	if recorded {
		return diskRecorded, out, nil
	}
	if file.key != "" {
		data, err := l.readFile(path)
		if err == nil && data.Hash == file.hash &&
			(file.fingerprint == "" || file.fingerprint == data.identity().syncFingerprint()) {
			out.fingerprint = data.identity().syncFingerprint()
			return diskTouched, out, nil
		}
		if err == nil && l.Kind.Schema().sameID(data.Fields, file.fields) {
			return diskEdited, out, nil
		}
	} else if content, err := os.ReadFile(path); err == nil &&
		NewData(content, "").Hash == file.hash {
		return diskTouched, out, nil
	}
	return diskOther, out, nil
}

func changedByOthers(path string) error {
	return invalid(path, errors.New(
		"was changed by something else, so move or delete it"))
}

// compare works out what happens to each file of an item. freed are the names
// that others get rid of, by folder.
func (s *Sync) compare(
	one *syncItem, freed map[string]map[string]bool,
) error {
	folder := one.from
	if folder == "" {
		folder = one.to
	}
	found, err := s.library.filesIn(folder)
	if err != nil {
		return err
	}
	old := map[string]syncedFile{}
	if one.m != nil {
		for _, file := range one.m.files {
			old[file.id()] = file
		}
	}
	var record *manifest
	var steps []step
	if one.w != nil {
		if record, steps, err = s.wantedSteps(one, folder, found, old); err != nil {
			return err
		}
	}
	rest, err := s.restSteps(folder, found, old)
	if err != nil {
		return err
	}
	steps = append(steps, rest...)
	if one.w != nil {
		if err := s.checkNames(one, found, steps, freed); err != nil {
			return err
		}
	}
	one.record, one.steps = record, steps
	return nil
}

// wantedSteps works out the files that an item is to have, and what its
// manifest then says. It takes those that are there out of old.
func (s *Sync) wantedSteps(
	one *syncItem, folder string, found map[string]string,
	old map[string]syncedFile,
) (*manifest, []step, error) {
	w := one.w
	record := &manifest{id: one.id, source: w.source, path: one.to,
		fields: w.item.Fields, names: w.names}
	var steps []step
	for i := range len(w.files) + len(w.added) {
		var file syncedFile
		var extra []Extra
		if i < len(w.files) {
			item := w.item.Files[i]
			file.key, file.name = item.Key, item.Name
			file.source, file.made = w.files[i].hash, w.files[i].made
			file.sourceFingerprint = w.files[i].fingerprint
			file.fields, extra = item.Fields, item.Extra
			file.other = otherOf(extra)
		} else {
			added := w.added[i-len(w.files)]
			file.name, file.source = added.Name, added.Data.Hash
			file.hash, file.made = added.Data.Hash, madeAdded
		}
		was, known := old[file.id()]
		delete(old, file.id())
		state, disk := diskGone, onDisk{}
		if known {
			var err error
			if state, disk, err = s.library.look(found, was); err != nil {
				return nil, nil, err
			}
		}
		p := step{file: i, name: file.name, edited: state == diskEdited}
		oldFingerprint := was.sourceFingerprint
		if oldFingerprint == "" {
			oldFingerprint = string(was.source)
		}
		p.act = decide(situation{wanted: true, known: known, disk: state,
			remade: was.source != file.source || was.made != file.made ||
				file.key != "" && oldFingerprint != file.sourceFingerprint,
			differs: known && file.key != "" &&
				s.differs(one, i, folder, state, disk, was, file)})
		if p.act == changedFile {
			return nil, nil, changedByOthers(filepath.Join(folder, disk.name))
		}
		if state != diskGone {
			p.old = &disk
			p.rename = disk.name != file.name &&
				norm.NFC.String(disk.name) != file.name
		}
		if p.act == keepFile {
			// A legacy record may lack the result's fingerprint even
			// when its source hash was sufficient to keep the file.
			if file.key != "" && disk.fingerprint == "" {
				path := found[norm.NFC.String(was.name)]
				data, err := s.library.readFile(path)
				if err != nil {
					return nil, nil, err
				}
				if data.Hash != was.hash || data.Hash == "" {
					return nil, nil, changedByOthers(filepath.Join(folder, disk.name))
				}
				disk.fingerprint = data.identity().syncFingerprint()
			}
			file.claim, file.hash, file.name = disk.claim, was.hash, p.name
		}
		record.files = append(record.files, file)
		steps = append(steps, p)
	}
	return record, steps, nil
}

// differs says whether a file holds other fields, or other things besides
// them, than are wanted of it.
func (s *Sync) differs(
	one *syncItem, i int, folder string, state diskState, disk onDisk,
	was, file syncedFile,
) bool {
	l := s.library
	schema := l.Kind.Schema()
	wanted := effective(schema, &one.w.item, i)
	// One whose size or time changed is read.
	if state == diskTouched {
		_, err := l.verify(filepath.Join(l.Root, folder, disk.name),
			was.hash, disk.fingerprint,
			wanted, one.w.item.Files[i].Extra)
		return err != nil
	}
	holds := Item{Fields: one.m.fields, Files: []File{{Fields: was.fields}}}
	return !sameHoldings(effective(schema, &holds, 0), wanted,
		was.other, file.other)
}

// restSteps removes what the item has that it doesn't need any more.
func (s *Sync) restSteps(
	folder string, found map[string]string, old map[string]syncedFile,
) ([]step, error) {
	var steps []step
	for _, id := range slices.Sorted(maps.Keys(old)) {
		state, disk, err := s.library.look(found, old[id])
		if err != nil {
			return nil, err
		}
		switch decide(situation{known: true, disk: state}) {
		case changedFile:
			return nil, changedByOthers(filepath.Join(folder, disk.name))
		case removeFile:
			steps = append(steps, step{act: removeFile, file: -1, old: &disk})
		default:
		}
	}
	return steps, nil
}

// checkNames checks that the names that the files get are free.
func (s *Sync) checkNames(
	one *syncItem, found map[string]string, steps []step,
	freed map[string]map[string]bool,
) error {
	l := s.library
	// The item's own files are in the way of nothing.
	ours := map[string]bool{}
	for _, p := range steps {
		if p.old != nil {
			ours[norm.NFC.String(p.old.name)] = true
		}
	}
	there := found
	if one.from != "" && one.from != one.to {
		var err error
		if there, err = l.filesIn(one.to); err != nil {
			return err
		}
		if !same(filepath.Join(l.Root, one.from),
			filepath.Join(l.Root, one.to)) {
			ours = nil
		}
	}
	for _, p := range steps {
		if p.act == removeFile {
			continue
		}
		for name := range there {
			if !ours[name] && !freed[fold(one.to)][fold(name)] &&
				fold(name) == fold(p.name) {
				return invalid(filepath.Join(one.to, name), errInTheWay)
			}
		}
	}
	return nil
}
