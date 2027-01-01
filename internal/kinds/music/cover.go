package music

// Choosing the cover that each file embeds.

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/picture"
)

const (
	coverField = "cover"
	art        = "art"
	trackArt   = "track"

	// coverSide is the longest side of an embedded cover.
	coverSide = 1024
	// maxPicture is the most bytes that an embedded picture can take. A FLAC
	// has 24 bits for its size, with its description, and every file gets the
	// same.
	maxPicture = 1<<24 - 1024
)

var _ core.Chooser = Kind{}

// CheckChoice refuses a cover that the user chose if it can't be embedded.
func (Kind) CheckChoice(content []byte) error {
	_, err := picture.Baseline(content, coverSide, maxPicture)
	return err
}

// AllowsChoice refuses to take a cover where each file keeps its own.
func (Kind) AllowsChoice(settings core.Settings) error {
	if settings[art] == trackArt {
		return errors.New(`can't be the cover, since art is "track"`)
	}
	return nil
}

// covers works out the covers of one item.
type covers struct {
	folder  core.Folder
	out     core.Completion
	content map[core.ContentHash]func() ([]byte, error)
	// copies are the ones already worked out, by their original.
	copies map[core.ContentHash]core.Data
}

// serve offers the content of data, which is only read if it is needed.
func (c *covers) serve(data core.Data, get func() ([]byte, error)) {
	if _, ok := c.content[data.Hash]; !ok {
		c.content[data.Hash] = sync.OnceValues(get)
	}
}

// completeCovers sets the cover that each file should embed, and says what the
// folder needs for that.
func completeCovers(
	item *core.Item, folder core.Folder, settings core.Settings,
) (core.Completion, error) {
	c := &covers{
		folder:  folder,
		content: map[core.ContentHash]func() ([]byte, error){},
		copies:  map[core.ContentHash]core.Data{},
	}
	c.out.Content = func(data core.Data) ([]byte, error) {
		get, ok := c.content[data.Hash]
		if !ok {
			return nil, errors.New("the cover's content is missing")
		}
		return get()
	}

	// The cover file.
	var names []string
	for name := range folder.Others {
		if isCoverFile(name) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	original := ""
	switch {
	// The user's choice settles any problem with these.
	case folder.Chosen != nil || len(names) == 0:
	case len(names) == 1:
		original = names[0]
		data, err := readRegular(folder.Others[original])
		if err == nil {
			_, err = picture.Inspect(data)
		}
		if err != nil {
			return c.out, unreadable(original, err)
		}
	default:
		return c.out, fmt.Errorf("there can only be one cover, so delete "+
			"one of %s", strings.Join(names, " and "))
	}

	var err error
	if settings[art] == trackArt {
		if original != "" {
			c.warn("%s isn't used, since art is \"track\"", original)
		}
		err = c.tracks(item)
	} else {
		err = c.album(item, original)
	}
	return c.out, err
}

func (c *covers) warn(format string, args ...any) {
	c.out.Warnings = append(c.out.Warnings, fmt.Sprintf(format, args...))
}

// tracks gives each file a copy of its own front cover.
func (c *covers) tracks(item *core.Item) error {
	for i := range item.Files {
		file, now, path := &item.Files[i], c.folder.Current[i], c.folder.Paths[i]
		held, ok := now.Fields[coverField].(core.Data)
		if !ok {
			continue
		}
		read := func() ([]byte, error) { return readEmbedded(path, held.Hash) }
		made, err := c.copyOf(held.Hash, read, read,
			func(d core.Data) bool { return d.Hash == held.Hash })
		if err != nil {
			c.warn("the pictures in %s are left alone, since its cover "+
				"can't be read: %v", now.Name, err)
			if err := c.keep(file, i); err != nil {
				return err
			}
			continue
		}
		err = c.checkRoom(i, func(front bool) bool { return front })
		if err != nil {
			return err
		}
		file.Fields[coverField] = made
	}
	return nil
}

// album gives every file a copy of one cover.
func (c *covers) album(item *core.Item, original string) error {
	held := func(made core.Data) bool {
		return !slices.ContainsFunc(c.folder.Current, func(f core.File) bool {
			data, ok := f.Fields[coverField].(core.Data)
			return !ok || data.Hash != made.Hash
		})
	}
	var made core.Data
	ok := true
	// The cover file of a folder to import is only the first candidate.
	if original != "" && !c.folder.Importing {
		path := c.folder.Others[original]
		data, err := readRegular(path)
		if err == nil {
			hash := core.NewData(data, "").Hash
			made, err = c.copyOf(hash,
				func() ([]byte, error) { return data, nil },
				verified(path, hash, func() ([]byte, error) {
					return readRegular(path)
				}), held)
		}
		if err != nil {
			return &core.OverridableError{Err: unreadable(original, err)}
		}
	} else if c.folder.Importing || !c.folder.Unavailable {
		var err error
		if made, ok, err = c.choose(held); err != nil {
			return err
		}
		if c.folder.Unavailable {
			c.retry()
		}
	} else {
		// With a cover file, the archive would never be asked again.
		ok = false
	}
	if !ok {
		// Without a cover, any other pictures are better than none.
		for i := range item.Files {
			if err := c.keep(&item.Files[i], i); err != nil {
				return err
			}
		}
		return nil
	}
	item.Fields[coverField] = made
	return nil
}

// retry says how to ask the Cover Art Archive again after an import that
// couldn't.
func (c *covers) retry() {
	if len(c.out.Files) == 0 {
		c.warn("run `jeeves update` on the item to retry the download")
		return
	}
	// Under another name, the cover still competes in its original size.
	name := c.out.Files[0].Name
	free := "front" + extension(name)
	step := "rename the item's " + name + " to " + free
	for other := range c.folder.Others {
		if strings.EqualFold(other, free) &&
			!slices.ContainsFunc(c.out.LeftOut, func(f core.NewFile) bool {
				return f.Name == other
			}) {
			step = "move " + name + " out of the item"
		}
	}
	c.warn("to retry the download, %s and run `jeeves update`", step)
}

// keep leaves a file's pictures as they are.
func (c *covers) keep(file *core.File, i int) error {
	if err := c.checkRoom(i, func(bool) bool { return true }); err != nil {
		return err
	}
	now := c.folder.Current[i]
	path := c.folder.Paths[i]
	// Offered too, for a synced library that wants it smaller.
	served := func(data core.Data) {
		c.serve(data, func() ([]byte, error) {
			return readEmbedded(path, data.Hash)
		})
	}
	if cover, ok := now.Fields[coverField].(core.Data); ok {
		file.Fields[coverField] = cover
		served(cover)
	}
	for _, extra := range now.Extra {
		if data, ok := extra.Value.(core.Data); ok {
			file.Extra = append(file.Extra, extra)
			served(data)
		}
	}
	return nil
}

// checkRoom checks that a file to convert has no picture that the item needs
// but that a FLAC can't hold.
func (c *covers) checkRoom(i int, needed func(front bool) bool) error {
	path := c.folder.Paths[i]
	if pcmType(path) == "" {
		return nil
	}
	pictures, err := readPictures(path)
	if err != nil {
		return err
	}
	front := frontIndex(pictures)
	for n, p := range pictures {
		size := len(p.data) + len(p.desc.Description)
		if size <= maxPicture || !needed(n == front) {
			continue
		}
		what := p.name()
		if n == front {
			what = "front cover"
		}
		// The other choice of art can do without it.
		return &core.OverridableError{Err: fmt.Errorf(
			"%s: its %s takes %d bytes, but a FLAC can only hold %d, so make "+
				"it smaller or remove it",
			c.folder.Current[i].Name, what, size, maxPicture)}
	}
	return nil
}

// isCoverFile says whether a file in the item's folder is its cover.
func isCoverFile(name string) bool {
	return strings.EqualFold(name, "cover.jpg") ||
		strings.EqualFold(name, "cover.png")
}

// isNamedLikeCover says whether a file in the item's folder can become its
// cover.
func isNamedLikeCover(name string) bool {
	stem, ext, ok := strings.Cut(strings.ToLower(name), ".")
	return ok && !isCoverFile(name) &&
		slices.Contains(
			[]string{"cover", "front", "art", "album", "folder"}, stem) &&
		slices.Contains([]string{"jpg", "jpeg", "png"}, ext)
}

func unreadable(name string, err error) error {
	return fmt.Errorf("can't read the cover %s: %w", name, err)
}

// readRegular reads a file, following links. Anything else than a file is
// refused, without waiting for what a pipe would give.
func readRegular(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	return io.ReadAll(file)
}

// verified reads content again, and checks that it is still what has this hash.
func verified(
	path string, hash core.ContentHash, read func() ([]byte, error),
) func() ([]byte, error) {
	return func() ([]byte, error) {
		data, err := read()
		if err == nil && core.NewData(data, "").Hash != hash {
			err = &core.ChangedError{Path: path}
		}
		return data, err
	}
}

// candidate is an image that can become the cover file.
type candidate struct {
	from  string // where it is, for warnings
	short string // the same for the review, which only needs one place
	file  string // its name, if it is a file in the folder
	path  string // the file that holds it
	read  func() ([]byte, error)
}

// frontCovers are all of a file's front covers, the one that counts first.
func frontCovers(file core.File) []core.Data {
	var out []core.Data
	if data, ok := file.Fields[coverField].(core.Data); ok {
		out = append(out, data)
	}
	for _, extra := range file.Extra {
		data, ok := extra.Value.(core.Data)
		if ok && strings.HasPrefix(extra.Name, extraFront) {
			out = append(out, data)
		}
	}
	return out
}

// candidates are the cover file of a folder to import, other files named like
// a cover, the front covers that the media embeds, and the one that the
// metadata source has, in that order.
func (c *covers) candidates() []candidate {
	var out []candidate
	var names []string
	for name := range c.folder.Others {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, wanted := range []func(string) bool{isCoverFile, isNamedLikeCover} {
		for _, name := range names {
			path := c.folder.Others[name]
			info, err := os.Stat(path)
			if !wanted(name) || err == nil && info.IsDir() {
				continue
			}
			out = append(out, candidate{name, name, name, path,
				func() ([]byte, error) { return readRegular(path) }})
		}
	}

	type held struct {
		hash  core.ContentHash
		path  string
		names []string
	}
	var found []held
	for i, now := range c.folder.Current {
		for _, data := range frontCovers(now) {
			at := slices.IndexFunc(found, func(h held) bool {
				return h.hash == data.Hash
			})
			switch {
			case at < 0:
				found = append(found, held{data.Hash, c.folder.Paths[i],
					[]string{now.Name}})
			case !slices.Contains(found[at].names, now.Name):
				found[at].names = append(found[at].names, now.Name)
			}
		}
	}
	for _, h := range found {
		short := "the cover in " + h.names[0]
		if len(h.names) > 1 {
			short += fmt.Sprintf(" and %d more", len(h.names)-1)
		}
		out = append(out, candidate{
			from:  "the cover in " + strings.Join(h.names, ", "),
			short: short,
			path:  h.path,
			read: func() ([]byte, error) {
				return readEmbedded(h.path, h.hash)
			},
		})
	}
	if offer := c.folder.Offered; offer != nil {
		out = append(out, offered("the cover from "+offer.From, offer))
	}
	return out
}

func offered(from string, offer *core.Offer) candidate {
	return candidate{from: from, short: offer.From, path: offer.From,
		read: offer.Read}
}

type ranked struct {
	info picture.Info
	data core.Data
	candidate
}

// choose makes the largest candidate that can be read the cover file, and
// returns the copy of it to embed. The first one wins a tie, and the user's
// choice always wins. An import leaves out the file it is made from, and the
// cover file that it replaces.
func (c *covers) choose(held func(core.Data) bool) (core.Data, bool, error) {
	skipped := false
	skip := func(from string, err error) {
		c.warn("%s isn't used, since it can't be read: %v", from, err)
		skipped = true
	}
	var found []ranked
	for _, each := range c.candidates() {
		data, err := each.read()
		var info picture.Info
		if err == nil {
			info, err = picture.Inspect(data)
		}
		if err != nil {
			// What is wrong with a cover file that is replaced is said
			// when it is left out.
			if c.folder.Chosen == nil || !isCoverFile(each.file) {
				skip(each.from, err)
			}
			continue
		}
		found = append(found, ranked{info, described(data), each})
	}
	slices.SortStableFunc(found, func(a, b ranked) int {
		return cmp.Compare(b.info.ShorterSide(), a.info.ShorterSide())
	})
	chosen := c.folder.Chosen
	if chosen != nil {
		data, err := chosen.Read()
		var info picture.Info
		if err == nil {
			info, err = picture.Inspect(data)
		}
		if err != nil {
			return core.Data{}, false, unreadable(chosen.From, err)
		}
		first := ranked{info, described(data), offered(chosen.From, chosen)}
		first.file = chosenFile(chosen.Path, first.data.Hash, found)
		found = slices.Insert(found, 0, first)
	}

	// Damage only shows when decoding, so the next largest may be needed.
	for n, best := range found {
		data, err := best.read()
		var made core.Data
		var original core.ContentHash
		var again func() ([]byte, error)
		if err == nil {
			original = core.NewData(data, "").Hash
			again = verified(best.path, original, best.read)
			made, err = c.copyOf(original,
				func() ([]byte, error) { return data, nil }, again, held)
		}
		// It can have changed since it was ranked.
		if err == nil {
			best.info, err = picture.Inspect(data)
		}
		switch {
		case err != nil && chosen != nil:
			return made, false, unreadable(best.from, err)
		case err != nil && isCoverFile(best.file):
			// With art = "track", it isn't used.
			return made, false, &core.OverridableError{
				Err: unreadable(best.file, err)}
		case err != nil:
			skip(best.from, err)
			continue
		}
		if c.folder.Importing {
			if err := c.leaveOut(best.file, data); err != nil {
				return made, false, err
			}
		}
		added := core.NewData(data,
			picture.Describe(data)+", from "+best.short)
		c.out.Unused = unused(added, found[n+1:])
		c.serve(added, again)
		c.out.Files = append(c.out.Files,
			core.NewFile{Name: "cover" + best.info.Extension(), Data: added})
		return made, true, nil
	}
	if skipped {
		c.warn("no cover can be read, so the files keep their pictures")
	}
	return core.Data{}, false, nil
}

// chosenFile is the name of the input's image that the user chose: that very
// file, or else one that holds the same.
func chosenFile(path string, hash core.ContentHash, found []ranked) string {
	info, err := os.Stat(path)
	same := func(r ranked) bool {
		other, otherErr := os.Stat(r.path)
		return err == nil && otherErr == nil && os.SameFile(info, other)
	}
	for _, matches := range []func(ranked) bool{
		func(r ranked) bool { return r.path == path },
		same,
		func(r ranked) bool { return r.data.Hash == hash },
	} {
		for _, each := range found {
			if each.file != "" && matches(each) {
				return each.file
			}
		}
	}
	return ""
}

// unused lists the images that lost to the chosen one, each once.
func unused(chosen core.Data, lost []ranked) []core.Unused {
	var out []core.Unused
	for _, each := range lost {
		if each.data.Hash == chosen.Hash {
			continue
		}
		at := slices.IndexFunc(out, func(u core.Unused) bool {
			return u.Data.Hash == each.data.Hash
		})
		if at < 0 {
			out = append(out, core.Unused{
				Name: coverField, From: each.short, Data: each.data,
				To: chosen})
		} else {
			out[at].From += ", " + each.short
		}
	}
	return out
}

// leaveOut keeps the input's cover file, and the file that was chosen, whose
// content is kept, from being copied.
func (c *covers) leaveOut(chosen string, kept []byte) error {
	var names []string
	for name := range c.folder.Others {
		if isCoverFile(name) || name == chosen {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	by := "a larger image"
	if c.folder.Chosen != nil {
		by = "the chosen cover"
	}
	replaced := func(name string, err error) {
		c.warn("%s can't be read, and is replaced by %s: %v", name, by, err)
	}
	for _, name := range names {
		data := kept
		if name != chosen {
			var err error
			data, err = readRegular(c.folder.Others[name])
			switch {
			case c.folder.Chosen != nil && errors.Is(err, fs.ErrPermission):
				replaced(name, fs.ErrPermission)
				c.out.LeftOut = append(c.out.LeftOut, core.NewFile{
					Name: name, Data: core.Data{Label: "unreadable"}})
				continue
			case err != nil:
				return unreadable(name, err)
			}
			// Damage in a smaller one wasn't noticed yet.
			if _, err := picture.Baseline(data, coverSide, 0); err != nil {
				replaced(name, err)
			}
		}
		c.out.LeftOut = append(c.out.LeftOut,
			core.NewFile{Name: name, Data: described(data)})
	}
	return nil
}

// copyOf returns the copy to embed of the image with this hash, which read
// returns now and again returns when the copy is written. Making it is slow, so
// what it was is noted, and it isn't made again if that is what the files hold
// already.
func (c *covers) copyOf(
	original core.ContentHash, read, again func() ([]byte, error),
	held func(core.Data) bool,
) (core.Data, error) {
	if made, ok := c.copies[original]; ok {
		return made, nil
	}
	key := fmt.Sprintf("cover %s %d %d %s",
		picture.Version, coverSide, maxPicture, original)
	encode := func(from func() ([]byte, error)) ([]byte, error) {
		data, err := from()
		if err != nil {
			return nil, err
		}
		return picture.Baseline(data, coverSide, maxPicture)
	}
	// The content has to be what the review showed.
	checked := func(want core.Data) func() ([]byte, error) {
		return func() ([]byte, error) {
			data, err := encode(again)
			if err == nil && core.NewData(data, "").Hash != want.Hash {
				c.folder.Cache.Note(key, "")
				err = errors.New("the cover isn't what it was, run it again")
			}
			return data, err
		}
	}
	if note, ok := c.folder.Cache.Recall(key); ok {
		hash, label, _ := strings.Cut(note, " ")
		known := core.Data{
			Hash: core.ContentHash(hash), Label: label, Of: original}
		if held(known) {
			c.serve(known, checked(known))
			c.copies[original] = known
			return known, nil
		}
	}
	data, err := encode(read)
	if err != nil {
		return core.Data{}, err
	}
	made := described(data)
	made.Of = original
	c.folder.Cache.Note(key, string(made.Hash)+" "+made.Label)
	c.serve(made, checked(made))
	c.copies[original] = made
	return made, nil
}
