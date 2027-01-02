package core

// Reading a folder to import, which is left as it is.

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/belak/jeeves/internal/fetch"
)

// Input is a folder of files to import, or a single one, as read.
type Input struct {
	dir   string
	files []InputFile
	media []inputMedia // in the order of files
	// others is everything else that is copied.
	others []inputOther
	// hidden is what is left out, apart from junk.
	hidden []string
	// warnings are about single files.
	warnings []string
	// chosen is what the user chose for the new item, if anything.
	chosen *Offer
	// into is the item that the files are added to, if it isn't a new one.
	into *existing
}

// Choose makes what ReadChoice returned part of the input.
func (in *Input) Choose(chosen *Offer) { in.chosen = chosen }

// inputMedia is what core needs to know of a file besides its fields.
type inputMedia struct {
	extra    []Extra
	identity FileIdentity
	stat     fileStat
	maybeCut bool
	// review says what a clean copy was made for, as for ArchiveFormat.
	review string
}

type inputOther struct {
	name string // relative to the input, with slashes
	stat fileStat
}

// Files are the input's media files.
func (in *Input) Files() []InputFile { return in.files }

func (l *Library) importer() (Importer, error) {
	importer, ok := l.Kind.(Importer)
	if _, writes := l.Kind.(Writer); !ok || !writes {
		return nil, errors.New(l.kindName + " can't be imported yet")
	}
	return importer, nil
}

// Source returns the library's external metadata provider.
func (l *Library) Source() (Source, error) {
	source, ok := l.Kind.(Source)
	if !ok {
		return nil, errors.New(l.kindName + " has no external metadata source")
	}
	return source, nil
}

// Responses is where the library's source keeps what it is told. With again,
// what it was told before this run isn't used.
func (l *Library) Responses(again bool) fetch.Cache {
	return fetch.Cache{Folder: l.cache.responses(), Again: again}
}

// ReadInput lists a folder once, and reads and checks its media. If items can
// grow, it also takes a single file, whatever that is called.
func (l *Library) ReadInput(from string) (*Input, error) {
	importer, err := l.importer()
	if err != nil {
		return nil, err
	}
	place, err := resolve(from)
	if err != nil {
		return nil, err
	}
	single, err := l.checkPlace(place)
	if err != nil {
		return nil, err
	}

	input := &Input{dir: place}
	var names, media, others []string
	if single {
		input.dir, media = filepath.Dir(place), []string{filepath.Base(place)}
	} else if err := input.list("", &names); err != nil {
		return nil, err
	}
	for _, name := range names {
		if l.Kind.IsMedia(path.Base(name)) {
			media = append(media, name)
		} else {
			others = append(others, name)
		}
	}
	if err := importer.CheckInput(media, others); err != nil {
		return nil, invalid(place, err)
	}
	if len(media) == 0 {
		return nil, invalid(place, errors.New("nothing to import"))
	}
	for _, name := range others {
		stat, err := statFile(input.path(name))
		if err != nil {
			return nil, err
		}
		input.others = append(input.others, inputOther{name, stat})
	}
	cleaned, err := l.clean(input, media)
	if err != nil {
		return nil, err
	}
	for i, name := range media {
		if err := input.read(l.Kind, importer, name, cleaned[i]); err != nil {
			return nil, err
		}
	}
	name, found, err := l.managed(input.files)
	if err != nil {
		return nil, err
	}
	if found != "" {
		return nil, invalid(input.path(name),
			errors.New("already in the library: "+found))
	}
	return input, nil
}

func (in *Input) path(name string) string {
	return filepath.Join(in.dir, name)
}

// checkPlace refuses what can't be imported for where it is, and says whether
// it is a single file. The path must be resolved.
func (l *Library) checkPlace(place string) (single bool, err error) {
	// Compared as files, so that no spelling of a path gets past.
	within := func(path, folder string) bool {
		for ; ; path = filepath.Dir(path) {
			if same(path, folder) {
				return true
			}
			if path == filepath.Dir(path) {
				return false
			}
		}
	}
	info, err := os.Stat(place)
	if err != nil {
		return false, invalid(place, err)
	}
	folder := place
	if _, grows := l.Kind.(Collector); grows && info.Mode().IsRegular() {
		single, folder = true, filepath.Dir(place)
	} else if !info.IsDir() {
		return false, invalid(place, errors.New("not a folder"))
	}
	if err := refuseSyncedAbove(folder); err != nil {
		return false, err
	}
	switch {
	case within(folder, l.Root):
		return false, invalid(place, errors.New("already in the library"))
	case !single && within(l.Root, folder):
		return false, invalid(place, errors.New("holds the library"))
	}
	if single {
		managed, err := exists(filepath.Join(folder, dir))
		if err != nil {
			return false, invalid(place, err)
		}
		if managed {
			return false, invalid(place, errors.New(
				"already managed by jeeves, so copy the file instead"))
		}
	}
	return single, nil
}

// refuseSyncedAbove refuses what is in a synced library. Its hidden folders
// aren't part of it, such as the one where a Kobo has the books from its store.
// The path must be resolved.
func refuseSyncedAbove(folder string) error {
	for above := folder; ; above = filepath.Dir(above) {
		if err := refuseSynced(above); err != nil {
			return err
		}
		name := filepath.Base(above)
		if strings.HasPrefix(name, ".") && !strings.EqualFold(name, dir) {
			return nil
		}
		if above == filepath.Dir(above) {
			return nil
		}
	}
}

// refuseSynced refuses the root of a synced library, even one whose settings
// aren't valid, so that a converted file never replaces an original.
func refuseSynced(folder string) error {
	file := libraryPath(folder)
	found, err := exists(file)
	// Something below a file isn't there.
	if !found && (err == nil || isNotFolder(err)) {
		return nil
	}
	top, err := readSection(file)
	if err != nil {
		return err
	}
	if _, ok := top.table["sync_from"]; ok {
		return invalid(folder, errors.New(
			"is a synced library, so its files can't be imported"))
	}
	return nil
}

// list adds the files below a folder of the input, in order of name. Hidden
// ones are left out.
func (in *Input) list(below string, names *[]string) error {
	folder := in.path(below)
	if err := refuseSynced(folder); err != nil {
		return err
	}
	entries, err := os.ReadDir(folder)
	if err != nil {
		return invalid(folder, err)
	}
	var shown []string
	for _, entry := range entries {
		name := path.Join(below, entry.Name())
		if strings.EqualFold(entry.Name(), dir) {
			return invalid(folder, errors.New(
				"already managed by jeeves, so copy the folder instead"))
		}
		if strings.HasPrefix(entry.Name(), ".") {
			if !isJunk(entry.Name()) {
				in.hidden = append(in.hidden, name)
			}
			continue
		}
		shown = append(shown, entry.Name())
		switch {
		case entry.IsDir():
			if err := in.list(name, names); err != nil {
				return err
			}
		case entry.Type().IsRegular():
			*names = append(*names, name)
		default:
			return invalid(in.path(name), errNotRegular)
		}
	}
	// A filesystem that ignores letter case would make one of the two.
	if first, second, found := clash(shown); found {
		return invalid(in.path(path.Join(below, second)), errors.New(
			"differs only in letter case or Unicode form from "+first))
	}
	return nil
}

// clash finds two names that some filesystems take for the same.
func clash(names []string) (string, string, bool) {
	seen := map[string]string{}
	for _, name := range names {
		if first, ok := seen[fold(name)]; ok {
			return first, name, true
		}
		seen[fold(name)] = name
	}
	return "", "", false
}

// cleaned is where to read a file of the input, and how it differs.
type cleaned struct{ path, review string }

// clean has the kind clean the files that need it, several at once.
func (l *Library) clean(in *Input, names []string) ([]cleaned, error) {
	out := make([]cleaned, len(names))
	for i, name := range names {
		out[i].path = in.path(name)
	}
	cleaner, ok := l.Kind.(Cleaner)
	if !ok {
		return out, nil
	}
	folder, err := os.MkdirTemp(l.Scratch, "jeeves-clean-*")
	if err != nil {
		return nil, err
	}
	return out, atOnce(len(names), func(i int) error {
		from, to := out[i].path, filepath.Join(folder, strconv.Itoa(i))
		l.progress("checking " + escape(names[i]))
		fixed, err := cleaner.Clean(from, to)
		if err != nil {
			return invalid(from, err)
		}
		if len(fixed) > 0 {
			out[i] = cleaned{to, "cleaned up (" + strings.Join(fixed, ", ") + ")"}
		}
		return nil
	})
}

// read reads one media file, and checks its content.
func (in *Input) read(
	kind Kind, importer Importer, name string, from cleaned,
) error {
	file, original := from.path, in.path(name)
	// Taken first, so that a change while reading is noticed.
	stat, err := statFile(file)
	if err != nil {
		return err
	}
	data, _, err := readHashed(kind, file)
	if err != nil {
		return renamed(err, original)
	}
	if data.Hash == "" {
		return invalid(original, errors.New("import needs a stable content hash"))
	}
	verified, err := importer.Verify(file)
	if err != nil {
		return invalid(original, err)
	}
	length := verified.Length
	if length == 0 {
		length = data.Length
	}
	in.files = append(in.files,
		InputFile{Name: name, Path: file, Fields: data.Fields, Length: length})
	in.media = append(in.media, inputMedia{
		extra: data.Extra, identity: data.identity(), stat: stat,
		maybeCut: verified.MaybeCut, review: from.review,
	})
	if verified.Warning != "" {
		in.warnings = append(in.warnings, name+" "+verified.Warning)
	}
	return nil
}

// readHashed reads a file with its hash, and says whether that took reading
// all of it.
func readHashed(kind Kind, file string) (FileData, bool, error) {
	data, err := kind.Read(file)
	slow := data.HashType == HashSlow
	if err == nil && slow {
		data.Hash, err = kind.Hash(file)
	}
	if err != nil {
		return FileData{}, false, invalid(file, err)
	}
	return data, slow, nil
}

func isNotFolder(err error) bool { return errors.Is(err, unix.ENOTDIR) }

var errNotRegular = errors.New("not a regular file")
