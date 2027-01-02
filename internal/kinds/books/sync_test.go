package books

// Syncing books to a device, as plain copies.

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

const (
	discworldItem = "Terry Pratchett/Discworld"
	nationItem    = "Terry Pratchett/Nation"
)

// novel is a book of a series, or of none if that is empty.
func novel(title, series, index string) contents {
	c := contents{chapters: []string{"The text of " + title}, metadata: uid +
		`<dc:title>` + title + `</dc:title><dc:creator>Terry Pratchett` +
		`</dc:creator><dc:language>en</dc:language>`}
	if series != "" {
		c.metadata += `<meta name="calibre:series" content="` + series + `"/>` +
			`<meta name="calibre:series_index" content="` + index + `"/>`
	}
	return c
}

// reader is a library of books, and a device that is synced from it, with
// another synced library in between if that isn't empty.
type reader struct {
	t               *testing.T
	library         *core.Library
	between, device string
	convert         string
	// own is what KOReader put on the device.
	own map[string]string
}

// newReader has two books of Discworld, and Nation, which is in no series.
func newReader(t *testing.T, convert string, chained bool) *reader {
	t.Helper()
	library, _ := openShop(t, nil)
	r := &reader{t: t, library: library, own: map[string]string{},
		convert: convert}
	r.imports(map[string]contents{"a.epub": novel("Mort", "Discworld", "4"),
		"b.epub": novel("Sourcery", "Discworld", "5")})
	r.imports(map[string]contents{"c.epub": novel("Nation", "", "")})
	from := library.Root
	if chained {
		r.between = r.synced(from, "between", convert)
		from, convert = r.between, ""
	}
	r.device = r.synced(from, "device", convert)
	r.sync()
	return r
}

func (r *reader) imports(books map[string]contents) {
	r.t.Helper()
	plan, err := planImport(r.library, folderOf(r.t, books))
	assert.NoError(r.t, err)
	_, err = plan.Run()
	assert.NoError(r.t, err)
}

// adds imports a book into an item that is there.
func (r *reader) adds(item string, book contents) {
	r.t.Helper()
	read, err := r.library.ReadInput(
		folderOf(r.t, map[string]contents{"x.epub": book}))
	assert.NoError(r.t, err)
	assert.NoError(r.t, r.library.AddTo(read, item))
	draft, err := r.library.Unmatched(read)
	assert.NoError(r.t, err)
	plan, err := draft.Plan()
	assert.NoError(r.t, err)
	_, err = plan.Run()
	assert.NoError(r.t, err)
}

func (r *reader) removes(item, name string) {
	r.t.Helper()
	removal, err := r.library.Removal(item, []string{name})
	assert.NoError(r.t, err)
	_, err = removal.Run()
	assert.NoError(r.t, err)
}

// edits replaces something in the overrides of an item, and fixes it.
func (r *reader) edits(item, old, new string) {
	r.t.Helper()
	path := filepath.Join(r.library.Root, item, ".jeeves/overrides.toml")
	swap(r.t, path, old, new)
	fix(r.t, r.library, item)
}

func swap(t *testing.T, path, old, new string) {
	t.Helper()
	text, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Contains(t, string(text), old)
	assert.NoError(t, os.WriteFile(path,
		[]byte(strings.Replace(string(text), old, new, 1)), 0o600))
}

// synced makes a library beside the others that is synced from one of them.
func (r *reader) synced(from, name, convert string) string {
	r.t.Helper()
	root := filepath.Join(filepath.Dir(r.library.Root), name)
	assert.NoError(r.t, os.Mkdir(root, 0o755))
	_, _, err := core.InitFrom(root, from, map[string]core.Kind{"books": Kind{}})
	assert.NoError(r.t, err)
	if convert != "" {
		swap(r.t, filepath.Join(root, ".jeeves/library.toml"),
			"# convert = '"+convert+"'", "convert = '"+convert+"'")
	}
	return root
}

// progress puts a folder of KOReader beside a book on the device.
func (r *reader) progress(book string) {
	r.t.Helper()
	folder := strings.TrimSuffix(book, ".epub") + ".sdr"
	path := filepath.Join(r.device, folder, "metadata.epub.lua")
	assert.NoError(r.t, os.Mkdir(filepath.Dir(path), 0o755))
	assert.NoError(r.t, os.WriteFile(path, []byte(book), 0o600))
	r.own[filepath.Join(folder, "metadata.epub.lua")] = checksum([]byte(book))
}

func checksum(content []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

func syncBooks(root string) (string, error) {
	kinds := map[string]core.Kind{"books": Kind{}}
	library, err := core.Open(root, kinds)
	if err != nil {
		return "", err
	}
	plan, err := library.PlanSync("", kinds)
	if err != nil {
		return "", err
	}
	defer plan.Close()
	review := plan.Review(true)
	problems := plan.Errors
	_, _, err = plan.Run(func(err error) { problems = append(problems, err) })
	return review, errors.Join(append(problems, err)...)
}

// try syncs all the way to the device. The source stays as it was.
func (r *reader) try() (string, error) {
	r.t.Helper()
	before := held(r.t, r.library.Root)
	defer func() { assert.Equal(r.t, before, held(r.t, r.library.Root)) }()
	if r.between != "" {
		if _, err := syncBooks(r.between); err != nil {
			return "", err
		}
	}
	return syncBooks(r.device)
}

func (r *reader) sync() string {
	r.t.Helper()
	review, err := r.try()
	assert.NoError(r.t, err)
	return review
}

// held is the checksum of every file of a library, apart from .jeeves.
func held(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	assert.NoError(t, filepath.WalkDir(root,
		func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.Name() == ".jeeves" {
				return fs.SkipDir
			}
			if d.IsDir() {
				return nil
			}
			content, err := os.ReadFile(path)
			out[strings.TrimPrefix(path, root+"/")] = checksum(content)
			return err
		}))
	return out
}

// assertNew checks that the device has these books as a new one would, and
// what KOReader put there, and that nothing is left to do.
func (r *reader) assertNew(books ...string) {
	r.t.Helper()
	root := r.synced(r.library.Root, "fresh", r.convert)
	_, err := syncBooks(root)
	assert.NoError(r.t, err)
	want := held(r.t, root)
	assert.NoError(r.t, os.RemoveAll(root))
	assert.Equal(r.t, books, slices.Sorted(maps.Keys(want)))
	maps.Copy(want, r.own)
	assert.Equal(r.t, want, held(r.t, r.device))
	assert.Equal(r.t, "", r.sync(), "a second sync has changes")
}

const (
	mortEPUB     = discworldItem + "/04 - Mort.epub"
	sourceryEPUB = discworldItem + "/05 - Sourcery.epub"
	nationEPUB   = nationItem + "/Nation.epub"
)

func TestSyncingBooks(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*reader)
		review string
		want   []string
	}{
		"nothing": {func(*reader) {}, "", []string{mortEPUB, sourceryEPUB, nationEPUB}},
		"a new book": {func(r *reader) {
			r.imports(map[string]contents{"x.epub": novel("Dodger", "", "")})
		}, "Terry Pratchett/Dodger: copy 1 file\n  Dodger.epub: copy\n",
			[]string{mortEPUB, sourceryEPUB, "Terry Pratchett/Dodger/Dodger.epub", nationEPUB}},
		"a book added to a series": {func(r *reader) {
			r.adds(discworldItem, novel("Eric", "Discworld", "9"))
		}, discworldItem + ": copy 1 file\n  09 - Eric.epub: copy\n",
			[]string{mortEPUB, sourceryEPUB, discworldItem + "/09 - Eric.epub", nationEPUB}},
		"a book added to a series that is renamed": {func(r *reader) {
			r.adds(discworldItem, novel("Eric", "Discworld", "9"))
			r.edits(discworldItem, "series = 'Discworld'", "series = 'Disc'")
		}, discworldItem + ": move to Terry Pratchett/Disc, copy 1 file, " +
			"change tags of 2 files\n  04 - Mort.epub: change tags\n" +
			"  05 - Sourcery.epub: change tags\n  09 - Eric.epub: copy\n",
			[]string{"Terry Pratchett/Disc/04 - Mort.epub",
				"Terry Pratchett/Disc/05 - Sourcery.epub",
				"Terry Pratchett/Disc/09 - Eric.epub", nationEPUB}},
		"a book that becomes a series": {func(r *reader) {
			path := filepath.Join(r.library.Root, nationItem,
				".jeeves/overrides.toml")
			swap(r.t, path, "title = 'Nation'",
				"title = 'Nation'\nseries_index = '1'")
			swap(r.t, path, "[file.'b01']", "[item]\nseries = 'Islands'\n"+
				"series_author = 'Terry Pratchett'\n\n[file.'b01']")
			fix(r.t, r.library, nationItem)
			r.adds("Terry Pratchett/Islands", novel("More", "Islands", "2"))
		}, nationItem + ": move to Terry Pratchett/Islands, copy 1 file, " +
			"change tags of 1 file, rename 1 file\n  01 - Nation.epub: " +
			"change tags, rename from Nation.epub\n  02 - More.epub: copy\n",
			[]string{mortEPUB, sourceryEPUB, "Terry Pratchett/Islands/01 - Nation.epub",
				"Terry Pratchett/Islands/02 - More.epub"}},
		"other metadata": {func(r *reader) {
			r.edits(discworldItem, "title = 'Mort'",
				"title = 'Mort'\npublisher = 'Gollancz'")
		}, discworldItem + ": change tags of 1 file\n" +
			"  04 - Mort.epub: change tags\n", []string{mortEPUB, sourceryEPUB, nationEPUB}},
		"a corrected title": {func(r *reader) {
			r.edits(discworldItem, "title = 'Mort'", "title = 'Mort!'")
		}, discworldItem + ": change tags of 1 file, rename 1 file\n" +
			"  04 - Mort!.epub: change tags, rename from 04 - Mort.epub\n",
			[]string{discworldItem + "/04 - Mort!.epub", sourceryEPUB, nationEPUB}},
		"titles that swap": {func(r *reader) {
			r.edits(discworldItem, "title = 'Mort'", "title = 'swapping'")
			r.edits(discworldItem, "title = 'Sourcery'", "title = 'Mort'")
			r.edits(discworldItem, "title = 'swapping'", "title = 'Sourcery'")
			r.edits(discworldItem, "series_index = '4'", "series_index = '0'")
			r.edits(discworldItem, "series_index = '5'", "series_index = '4'")
			r.edits(discworldItem, "series_index = '0'", "series_index = '5'")
		}, discworldItem + ": change tags of 2 files, rename 2 files\n" +
			"  05 - Sourcery.epub: change tags, rename from 04 - Mort.epub\n" +
			"  04 - Mort.epub: change tags, rename from 05 - Sourcery.epub\n",
			[]string{mortEPUB, sourceryEPUB, nationEPUB}},
		"other names on the device": {func(r *reader) {
			swap(r.t, filepath.Join(r.device, ".jeeves/library.toml"),
				"{{ title }}", "{{ title }}!")
		}, discworldItem + ": rename 2 files\n" +
			"  04 - Mort!.epub: rename from 04 - Mort.epub\n" +
			"  05 - Sourcery!.epub: rename from 05 - Sourcery.epub\n" +
			nationItem + ": rename 1 file\n" +
			"  Nation!.epub: rename from Nation.epub\n", nil},
		"a book that is removed from a series": {func(r *reader) {
			r.removes(discworldItem, "04 - Mort.epub")
		}, discworldItem + ": remove 1 file\n  04 - Mort.epub: remove\n",
			[]string{sourceryEPUB, nationEPUB}},
		"a series that is removed": {func(r *reader) {
			assert.NoError(r.t, os.RemoveAll(
				filepath.Join(r.library.Root, discworldItem)))
		}, discworldItem + ": remove\n  04 - Mort.epub: remove\n" +
			"  05 - Sourcery.epub: remove\n", []string{nationEPUB}},
		"a book with other text": {func(r *reader) {
			path := filepath.Join(r.library.Root, mortEPUB)
			data, err := Kind{}.Read(path)
			assert.NoError(r.t, err)
			write(r.t, path, novel("Mort, revised", "Discworld", "4"))
			assert.NoError(r.t, Kind{}.Write(path, data.Fields, nil, nil))
			fix(r.t, r.library, discworldItem)
		}, discworldItem + ": copy 1 file\n  04 - Mort.epub: copy\n",
			[]string{mortEPUB, sourceryEPUB, nationEPUB}},
		// The text is the same, but not all of the book.
		"a book with another style": {func(r *reader) {
			path := filepath.Join(r.library.Root, mortEPUB)
			data, err := Kind{}.Read(path)
			assert.NoError(r.t, err)
			book := novel("Mort", "Discworld", "4")
			book.files = [][2]string{{"OEBPS/style.css", "p { margin: 0 }"}}
			write(r.t, path, book)
			assert.NoError(r.t, Kind{}.Write(path, data.Fields, nil, nil))
		}, discworldItem + ": copy 1 file\n  04 - Mort.epub: copy\n",
			[]string{mortEPUB, sourceryEPUB, nationEPUB}},
	} {
		for _, mode := range []struct {
			name, convert string
			chained       bool
		}{{"", "", false}, {"chained ", "", true}, {"KEPUBs ", "kepub", false},
			{"chained KEPUBs ", "kepub", true}} {
			t.Run(mode.name+name, func(t *testing.T) {
				if mode.chained && testing.Short() {
					t.Skip("slow")
				}
				t.Parallel()
				r := newReader(t, mode.convert, mode.chained)
				named := func(text string) string {
					if mode.convert == "" {
						return text
					}
					return asKEPUB(text, !mode.chained)
				}
				for _, book := range []string{mortEPUB, sourceryEPUB, nationEPUB} {
					r.progress(named(book))
				}
				c.change(r)
				assert.Equal(t, named(c.review), r.sync())
				if c.want == nil {
					assert.Equal(t, "", r.sync())
					return
				}
				var want []string
				for _, book := range c.want {
					want = append(want, named(book))
				}
				r.assertNew(want...)
			})
		}
	}
}

// A device can change between copies and KEPUBs.
func TestChangingWhatBooksAreConvertedTo(t *testing.T) {
	t.Parallel()
	r := newReader(t, "", false)
	r.progress(mortEPUB)
	config := filepath.Join(r.device, ".jeeves/library.toml")
	swap(t, config, "# convert = 'kepub'", "convert = 'kepub'")
	r.convert = "kepub"
	assert.Contains(t, r.sync(), "convert 2 files to kepub")
	r.assertNew(asKEPUB(mortEPUB, true), asKEPUB(sourceryEPUB, true),
		asKEPUB(nationEPUB, true))
	swap(t, config, "convert = 'kepub'", "")
	r.convert = ""
	r.sync()
	r.assertNew(mortEPUB, sourceryEPUB, nationEPUB)
}

// What is wrong with one book keeps the copies of its whole series.
func TestADamagedBookKeepsTheCopiesOfItsSeries(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*reader){
		"in place": func(*reader) {},
		"in a series that was renamed": func(r *reader) {
			r.edits(discworldItem, "series = 'Discworld'", "series = 'Disc'")
		},
		"in a series that was renamed, and has a new book": func(r *reader) {
			r.adds(discworldItem, novel("Eric", "Discworld", "9"))
			r.edits(discworldItem, "series = 'Discworld'", "series = 'Disc'")
		},
		"in a series that was renamed, and lost a book": func(r *reader) {
			r.removes(discworldItem, "04 - Mort.epub")
			r.edits(discworldItem, "series = 'Discworld'", "series = 'Disc'")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newReader(t, "", false)
			r.progress(mortEPUB)
			change(r)
			before := held(t, r.device)
			found, err := filepath.Glob(filepath.Join(
				r.library.Root, "Terry Pratchett/Disc*/05 - Sourcery.epub"))
			assert.NoError(t, err)
			assert.Equal(t, 1, len(found))
			whole, err := os.ReadFile(found[0])
			assert.NoError(t, err)
			assert.NoError(t, os.WriteFile(found[0], []byte("damaged"), 0o600))

			_, err = r.try()
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "05 - Sourcery.epub")
			assert.Equal(t, before, held(t, r.device))

			assert.NoError(t, os.WriteFile(found[0], whole, 0o600))
			r.sync()
			assert.Equal(t, "", r.sync())
		})
	}
}

// Jeeves only touches the copies that it made.
func TestBooksOfOthersOnTheDevice(t *testing.T) {
	t.Parallel()
	r := newReader(t, "", false)
	before := held(t, r.device)
	path := filepath.Join(r.device, discworldItem, "09 - Eric.epub")
	write(t, path, novel("Mine", "", ""))
	r.adds(discworldItem, novel("Eric", "Discworld", "9"))
	mine := held(t, r.device)[discworldItem+"/09 - Eric.epub"]
	_, err := r.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "is in the way, since it isn't from Jeeves")
	now := held(t, r.device)
	assert.Equal(t, mine, now[discworldItem+"/09 - Eric.epub"])
	delete(now, discworldItem+"/09 - Eric.epub")
	assert.Equal(t, before, now)
}

// A book edited on the device is replaced if its ID says that it is Jeeves's.
func TestBooksEditedOnTheDevice(t *testing.T) {
	t.Parallel()
	r := newReader(t, "", false)
	path := filepath.Join(r.device, mortEPUB)
	data, err := Kind{}.Read(path)
	assert.NoError(t, err)
	write(t, path, novel("Mort, edited", "Discworld", "4"))
	assert.NoError(t, Kind{}.Write(path, data.Fields, nil, nil))
	assert.Contains(t, r.sync(), "replace, since it was edited here")
	r.assertNew(mortEPUB, sourceryEPUB, nationEPUB)

	// Without the ID it could be anyone's.
	write(t, path, novel("Another", "", ""))
	before := held(t, r.device)
	_, err = r.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "was changed by something else")
	assert.Equal(t, before, held(t, r.device))

	// Only its metadata was changed.
	assert.NoError(t, os.Remove(path))
	r.sync()
	fields := maps.Clone(data.Fields)
	fields["title"] = core.Text("Mort, mine")
	assert.NoError(t, Kind{}.Write(path, fields, nil, nil))
	r.sync()
	r.assertNew(mortEPUB, sourceryEPUB, nationEPUB)
}
