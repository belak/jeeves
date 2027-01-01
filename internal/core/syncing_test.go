//go:build testhooks

package core_test

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// shelves are a library and one that is synced from it.
type shelves struct {
	t        *testing.T
	kind     *notes
	src, dst string
	// own is what the user put in the synced library.
	own map[string]string
}

func (s *shelves) kinds() map[string]core.Kind {
	return map[string]core.Kind{"notes": s.kind, "other": &notes{}}
}

// newShelves has the books W, X, Y, and Z, synced with these settings.
func newShelves(t *testing.T, settings string) *shelves {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	s := &shelves{t: t, kind: &notes{}, own: map[string]string{},
		src: filepath.Join(base, "src"), dst: filepath.Join(base, "dst")}
	assert.NoError(t, os.Mkdir(s.src, 0o755))
	assert.NoError(t, os.Mkdir(s.dst, 0o755))
	_, err = core.Init(s.src, "notes", s.kinds())
	assert.NoError(t, err)
	for _, name := range []string{"W", "X", "Y", "Z"} {
		s.book(name, "about "+name, "more about "+name)
	}
	s.start(settings)
	return s
}

// start makes the synced library, with these settings, and syncs it.
func (s *shelves) start(settings string) {
	s.t.Helper()
	_, _, err := core.InitFrom(s.dst, s.src, s.kinds())
	assert.NoError(s.t, err)
	s.configure("[names]", settings+"\n[names]")
	s.sync()
}

func write(t *testing.T, path, content string) {
	t.Helper()
	assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	assert.NoError(t, os.WriteFile(path, []byte(content), 0o644))
}

func replace(t *testing.T, path, old, new string) {
	t.Helper()
	content, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.Contains(t, string(content), old)
	write(t, path, strings.Replace(string(content), old, new, 1))
}

// writeBook puts a book in a folder of a library, with a note for each body.
// Neither the notes nor the folder have the names or fields they should.
func writeBook(t *testing.T, root, folder, name string, bodies ...string) {
	t.Helper()
	lock := "version = 1\nmetadata = \"none\"\n\n[item]\nshelf = \"A\"\n" +
		"book = \"" + name + "\"\n"
	for i, body := range bodies {
		n := strconv.Itoa(i + 1)
		write(t, filepath.Join(root, folder, n+".note"), "\n\n"+body)
		lock += "\n[file." + n + "]\nname = \"" + n + ".note\"\nhash = \"" +
			string(core.NewData([]byte(body), "").Hash) +
			"\"\ntitle = \"T" + n + "\"\n"
	}
	write(t, filepath.Join(root, folder, ".jeeves/lock.toml"), lock)
}

// book puts a book in the source, in a folder of its name.
func (s *shelves) book(name string, bodies ...string) {
	s.t.Helper()
	writeBook(s.t, s.src, name, name, bodies...)
}

// rename gives the book in a folder of the source another name.
func (s *shelves) rename(folder, old, name string) {
	s.t.Helper()
	replace(s.t, filepath.Join(s.src, folder, ".jeeves/lock.toml"),
		"book = \""+old+"\"", "book = \""+name+"\"")
}

func (s *shelves) override(folder, text string) {
	s.t.Helper()
	write(s.t, filepath.Join(s.src, folder, ".jeeves/overrides.toml"), text)
}

func (s *shelves) remove(folder string) {
	s.t.Helper()
	assert.NoError(s.t, os.RemoveAll(filepath.Join(s.src, folder)))
}

// configure changes the settings of the synced library.
func (s *shelves) configure(old, new string) {
	s.t.Helper()
	replace(s.t, filepath.Join(s.dst, ".jeeves/library.toml"), old, new)
}

// put puts a file of the user in the synced library.
func (s *shelves) put(path, content string) {
	s.t.Helper()
	write(s.t, filepath.Join(s.dst, path), content)
	s.own[path] = content
}

// tree is every file below a folder with its content, apart from .jeeves.
func tree(t *testing.T, root string) map[string]string {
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
			if err != nil {
				return err
			}
			rel, err := filepath.Rel(root, path)
			out[rel] = string(content)
			return err
		}))
	return out
}

// plan compares the two libraries.
func (s *shelves) plan() (*core.Sync, error) {
	s.t.Helper()
	library, err := core.Open(s.dst, s.kinds())
	if err != nil {
		return nil, err
	}
	return library.PlanSync(s.src, s.kinds())
}

// carryOut runs a plan, and returns everything that went wrong.
func carryOut(plan *core.Sync) []error {
	problems := plan.Errors
	_, _, err := plan.Run(func(err error) { problems = append(problems, err) })
	if err != nil {
		problems = append(problems, err)
	}
	return problems
}

// try syncs, and returns everything that went wrong.
func (s *shelves) try() (review string, err error) {
	s.t.Helper()
	plan, err := s.plan()
	if err != nil {
		return "", err
	}
	defer plan.Close()
	review = plan.Review(false)
	return review, errors.Join(carryOut(plan)...)
}

func (s *shelves) sync() string {
	s.t.Helper()
	review, err := s.try()
	assert.NoError(s.t, err)
	return review
}

// at is the same synced library in another folder.
func (s *shelves) at(t *testing.T, dst string) *shelves {
	return &shelves{t: t, kind: &notes{ids: s.kind.ids}, src: s.src,
		dst: dst, own: s.own}
}

// everythingAtOnce is a change with a bit of everything.
func (s *shelves) everythingAtOnce() {
	s.t.Helper()
	s.rename("X", "X", "Y")
	s.rename("Y", "Y", "X")
	s.remove("W")
	s.rename("Z", "Z", "Q")
	s.override("Z", "[item]\ngenre = \"Jazz\"\n")
	s.book("N", "new", "newer")
}

// want is what the synced library has to hold: what a new one with its
// settings does, and what the user put there.
func (s *shelves) want() map[string]string {
	s.t.Helper()
	fresh := s.at(s.t, filepath.Join(s.t.TempDir(), "fresh"))
	config, err := os.ReadFile(filepath.Join(s.dst, ".jeeves/library.toml"))
	assert.NoError(s.t, err)
	write(s.t, filepath.Join(fresh.dst, ".jeeves/library.toml"), string(config))
	fresh.sync()
	out := tree(s.t, fresh.dst)
	assert.NotZero(s.t, out)
	maps.Copy(out, s.own)
	return out
}

// assertSynced checks that the library holds this, and that syncing again
// finds nothing to do.
func (s *shelves) assertSynced(want map[string]string) {
	s.t.Helper()
	assert.Equal(s.t, want, tree(s.t, s.dst))
	before := s.kind.conversions.Load()
	assert.Equal(s.t, "", s.sync(), "a second sync has changes")
	assert.Equal(s.t, before, s.kind.conversions.Load())
	assert.Equal(s.t, want, tree(s.t, s.dst))
}

// formats are the settings for copying and for converting.
var formats = map[string]string{"copying": "", "converting": "convert = 'memo'"}

// anyNumber is for changes after which converting again is no mistake.
const anyNumber = -1

// syncChanges are what can happen between two syncs, and how many notes that
// makes new, so that they have to be converted.
var syncChanges = []struct {
	name   string
	change func(*shelves)
	new    int64
}{
	{"nothing", func(*shelves) {}, 0},
	{"a rename", func(s *shelves) { s.rename("X", "X", "Q") }, 0},
	{"another letter case", func(s *shelves) { s.rename("Y", "Y", "y") }, 0},
	{"a swap", func(s *shelves) {
		s.rename("X", "X", "Y")
		s.rename("Y", "Y", "X")
	}, 0},
	{"a chain of renames", func(s *shelves) {
		s.rename("W", "W", "Q")
		s.rename("Z", "Z", "W")
		s.rename("Y", "Y", "Z")
	}, 0},
	{"folders that move in the source", func(s *shelves) {
		assert.NoError(s.t, os.Mkdir(filepath.Join(s.src, "deep"), 0o755))
		assert.NoError(s.t, os.Rename(
			filepath.Join(s.src, "X"), filepath.Join(s.src, "deep/é")))
	}, 0},
	{"names below the old ones", func(s *shelves) {
		s.configure("\"{{ book }}\"", "\"{{ book }}\", \"in\"")
	}, 0},
	{"names above the old ones", func(s *shelves) {
		s.configure("\"{{ shelf }}\", ", "")
	}, 0},
	{"titles that swap", func(s *shelves) {
		s.override("X", "[file.1]\ntitle = \"T2\"\n[file.2]\ntitle = \"T1\"\n")
	}, 0},
	{"other fields", func(s *shelves) {
		s.override("X", "[item]\ngenre = \"Jazz\"\n")
	}, 0},
	{"a removal", func(s *shelves) { s.remove("X") }, 0},
	{"an excluded book", func(s *shelves) {
		s.configure("[names]", "[sync]\nexclude = [\"X\"]\n[names]")
	}, 0},
	{"a new book", func(s *shelves) { s.book("N", "new") }, 1},
	{"a new book where one was", func(s *shelves) {
		s.rename("X", "X", "Q")
		s.book("N", "new")
		s.rename("N", "N", "X")
	}, 1},
	{"another body", func(s *shelves) {
		s.book("X", "about X", "changed")
	}, 1},
	{"fewer notes", func(s *shelves) { s.book("X", "about X") }, 0},
	{"identical books that move in the source", func(s *shelves) {
		clone(s.t, filepath.Join(s.src, "X"), filepath.Join(s.src, "copy"))
		s.rename("copy", "X", "C")
		s.sync()
		for _, name := range []string{"X", "copy"} {
			assert.NoError(s.t, os.Rename(filepath.Join(s.src, name),
				filepath.Join(s.src, "moved "+name)))
		}
	}, anyNumber},
	{"copies that were deleted", func(s *shelves) {
		assert.NoError(s.t, os.RemoveAll(filepath.Join(s.dst, "A/Y")))
	}, 2},
}

// Whatever happened, a sync gives what a new one would, keeps the files of the
// user, never writes to the source, and converts only what is new.
func TestSync(t *testing.T) {
	t.Parallel()
	for format, settings := range formats {
		for _, c := range syncChanges {
			t.Run(format+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newShelves(t, settings)
				s.put("A/X/mine.txt", "mine")
				c.change(s)
				s.kind.conversions.Store(0)
				source := tree(t, s.src)

				s.sync()

				if settings != "" && c.new != anyNumber {
					assert.Equal(t, c.new, s.kind.conversions.Load(), "conversions")
				}
				assert.Equal(t, source, tree(t, s.src), "the source changed")
				s.assertSynced(s.want())
			})
		}
	}
}

func TestSyncUndoesEditedFields(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	want := tree(t, s.dst)
	replace(t, filepath.Join(s.dst, "A/X/T1.note"), "book: X", "book: Mine")
	s.sync()
	s.assertSynced(want)
}

// A source that can't be trusted to be whole never removes anything.
func TestSyncRemovesNothingWhenTheSourceIsInDoubt(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*shelves)
		want   string
	}{
		"gone": {func(s *shelves) {
			assert.NoError(s.t, os.Rename(s.src, s.src+".away"))
		}, "isn't there"},
		"not a library": {func(s *shelves) {
			assert.NoError(s.t, os.RemoveAll(filepath.Join(s.src, ".jeeves")))
		}, "not the root of a library"},
		"another kind": {func(s *shelves) {
			replace(s.t, filepath.Join(s.src, ".jeeves/library.toml"),
				`"notes"`, `"other"`)
		}, "not a notes one"},
		"without items": {func(s *shelves) {
			for _, name := range []string{"W", "X", "Y", "Z"} {
				s.remove(name)
			}
		}, "has no items"},
		"a book without its notes": {func(s *shelves) {
			assert.NoError(s.t, os.Remove(filepath.Join(s.src, "X/1.note")))
		}, "missing"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			before := tree(t, s.dst)
			c.change(s)
			_, err := s.try()
			assert.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			assert.Equal(t, before, tree(t, s.dst))
		})
	}
}

func TestSyncRemovesNothingWhenAFolderCannotBeRead(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	before := tree(t, s.dst)
	s.remove("X")
	hidden := filepath.Join(s.src, "hidden")
	assert.NoError(t, os.Mkdir(hidden, 0o000))
	t.Cleanup(func() { _ = os.Chmod(hidden, 0o755) })
	plan, err := s.plan()
	assert.NoError(t, err)
	assert.Contains(t, strings.Join(plan.Warnings, "\n"), "nothing is removed")
	plan.Close()
	s.sync()
	assert.Equal(t, before, tree(t, s.dst))
}

func TestABookWithoutALockfileKeepsItsCopy(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	before := tree(t, s.dst)
	assert.NoError(t, os.Remove(filepath.Join(s.src, "X/.jeeves/lock.toml")))
	plan, err := s.plan()
	assert.NoError(t, err)
	assert.Contains(t, strings.Join(plan.Warnings, "\n"), "has no lock.toml")
	plan.Close()
	s.sync()
	assert.Equal(t, before, tree(t, s.dst))
}

// Files that sync didn't make, or that aren't as it made them, are left alone
// with an error.
func TestSyncNeverReplacesWhatIsNotItsOwn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(*shelves)
		want   string
	}{
		"a file in the way": {func(s *shelves) {
			s.put("A/N/T1.note", "mine")
			s.book("N", "new")
		}, "in the way"},
		"a file where a folder goes": {func(s *shelves) {
			s.put("A/N", "mine")
			s.book("N", "new")
		}, "in the way"},
		"a changed copy": {func(s *shelves) {
			s.put("A/X/T1.note", "\n\nmine")
			s.rename("X", "X", "Q")
		}, "was changed by something else"},
		"a changed copy of a removed book": {func(s *shelves) {
			s.put("A/X/T1.note", "\n\nmine")
			s.remove("X")
		}, "was changed by something else"},
		"records that can't be read": {func(s *shelves) {
			found, err := filepath.Glob(filepath.Join(s.dst, ".jeeves/manifest/*"))
			assert.NoError(s.t, err)
			assert.NotZero(s.t, found)
			for _, path := range found {
				write(s.t, path, "nonsense")
			}
		}, "in the way"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			c.change(s)
			before := tree(t, s.dst)
			_, err := s.try()
			assert.Error(t, err)
			assert.Contains(t, err.Error(), c.want)
			assert.Equal(t, before, tree(t, s.dst))
		})
	}
}

func TestAnErrorInOneBookLeavesTheOthers(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	copied := tree(t, s.dst)["A/X/T1.note"]
	s.rename("X", "X", "Q")
	s.rename("Y", "Y", "R")
	note := filepath.Join(s.src, "X/1.note")
	assert.NoError(t, os.Rename(note, note+".away"))

	_, err := s.try()
	assert.Error(t, err)
	got := tree(t, s.dst)
	assert.Equal(t, copied, got["A/X/T1.note"])
	assert.NotZero(t, got["A/R/T1.note"])

	assert.NoError(t, os.Rename(note+".away", note))
	s.sync()
	s.assertSynced(s.want())
}

func TestTwoBooksCannotShareAFolder(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	before := tree(t, s.dst)
	s.rename("X", "X", "Z")
	_, err := s.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "needs the same folder")
	assert.Equal(t, before, tree(t, s.dst))
}

func TestAConversionThatFailsKeepsTheOldCopies(t *testing.T) {
	t.Parallel()
	s := newShelves(t, formats["converting"])
	before := tree(t, s.dst)
	// Each needs the folder of the other.
	s.book("X", "changed")
	s.book("Y", "changed too")
	s.rename("X", "X", "Y")
	s.rename("Y", "Y", "X")
	s.kind.broken = true
	_, err := s.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "the converter is broken")
	assert.Equal(t, before, tree(t, s.dst))

	s.kind.broken = false
	s.sync()
	s.assertSynced(s.want())
}

func TestASourceThatChangesAfterTheReviewIsNotSynced(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*shelves){
		"a note": func(s *shelves) {
			write(s.t, filepath.Join(s.src, "X/1.note"), "\n\nchanged")
		},
		"the overrides": func(s *shelves) {
			s.override("X", "[item]\ngenre = \"Pop\"\n")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			before := tree(t, s.dst)
			s.override("X", "[item]\ngenre = \"Jazz\"\n")
			plan, err := s.plan()
			assert.NoError(t, err)
			defer plan.Close()
			change(s)
			assert.NotZero(t, carryOut(plan))
			assert.Equal(t, before, tree(t, s.dst))
		})
	}
}

func TestOnlyIncludedBooksAreSynced(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "[sync]\ninclude = [\"X\", \"Y\", \"Nope\"]\nexclude = [\"Y\"]")
	got := tree(t, s.dst)
	assert.Equal(t, 2, len(got))
	assert.NotZero(t, got["A/X/T1.note"])
	plan, err := s.plan()
	assert.NoError(t, err)
	defer plan.Close()
	assert.Contains(t, strings.Join(plan.Warnings, "\n"), "matches no item")
}

func TestTheReviewSaysWhatASyncDoes(t *testing.T) {
	t.Parallel()
	s := newShelves(t, "")
	s.rename("X", "X", "Q")
	s.remove("Y")
	s.book("N", "new")
	plan, err := s.plan()
	assert.NoError(t, err)
	defer plan.Close()
	review := plan.Review(false)
	for _, want := range []string{
		"A/X: move to A/Q", "A/Y: remove", "A/N: copy 1 file",
	} {
		assert.Contains(t, review, want)
	}
	removed, items := plan.Removals()
	assert.Equal(t, []int{1, 4}, []int{removed, items})
}

// clone copies a library with its times.
func clone(t *testing.T, from, to string) {
	t.Helper()
	assert.NoError(t, tryClone(from, to))
}

func tryClone(from, to string) error {
	return filepath.WalkDir(from,
		func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			copied := filepath.Join(to, strings.TrimPrefix(path, from))
			if d.IsDir() {
				return os.Mkdir(copied, 0o755)
			}
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			err = os.WriteFile(copied, content, info.Mode())
			return errors.Join(err,
				os.Chtimes(copied, info.ModTime(), info.ModTime()))
		})
}

// snapshots returns a function that copies a library as it is, and the copies.
func snapshots(t *testing.T, root string) (take func(), taken *[]string) {
	t.Helper()
	// Files can be made at the same time, each by a goroutine that gets here.
	var one sync.Mutex
	folder := t.TempDir()
	taken = &[]string{}
	return func() {
		one.Lock()
		defer one.Unlock()
		to := filepath.Join(folder, strconv.Itoa(len(*taken)+1))
		err := tryClone(root, to)
		// Another one can rename a file before it waits here too.
		for errors.Is(err, fs.ErrNotExist) {
			if err = os.RemoveAll(to); err == nil {
				err = tryClone(root, to)
			}
		}
		assert.NoError(t, err)
		*taken = append(*taken, to)
	}, taken
}
