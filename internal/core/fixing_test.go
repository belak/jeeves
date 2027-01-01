//go:build testhooks

package core_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
	"github.com/pelletier/go-toml/v2"

	"github.com/belak/jeeves/internal/core"
)

// shelf is a library, with the folder of the one book that tests change.
type shelf struct {
	t    *testing.T
	root string
	book string
	ids  bool      // whether files hold IDs
	kind core.Kind // instead of plain notes, if set
}

// newShelf has the book X in the folder in/x, which isn't where it belongs.
// Neither its two notes nor their names are what they should be.
func newShelf(t *testing.T) *shelf {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	s := &shelf{t: t, root: filepath.Join(base, "library"), book: "in/x"}
	assert.NoError(t, os.Mkdir(s.root, 0o755))
	_, err = core.Init(s.root, "notes", s.kinds())
	assert.NoError(t, err)
	writeBook(t, s.root, s.book, "X", "one", "two")
	s.write("log.txt", "mine")
	return s
}

// settledShelf has the same book as it should be.
func settledShelf(t *testing.T) *shelf {
	t.Helper()
	s := newShelf(t)
	assert.NoError(t, s.fix())
	return s
}

func (s *shelf) kinds() map[string]core.Kind {
	if s.kind != nil {
		return map[string]core.Kind{"notes": s.kind}
	}
	return map[string]core.Kind{"notes": &notes{ids: s.ids}}
}

// path is that of a file in the book.
func (s *shelf) path(name string) string {
	return filepath.Join(s.root, s.book, name)
}

func (s *shelf) write(name, content string) {
	s.t.Helper()
	write(s.t, s.path(name), content)
}

const (
	lockName      = ".jeeves/lock.toml"
	overridesName = ".jeeves/overrides.toml"
)

func (s *shelf) override(text string) {
	s.t.Helper()
	s.write(overridesName, text)
}

func (s *shelf) library() *core.Library {
	s.t.Helper()
	library, err := core.Open(s.root, s.kinds())
	assert.NoError(s.t, err)
	return library
}

func (s *shelf) plan() (*core.Plan, error) {
	s.t.Helper()
	library, err := core.Open(s.root, s.kinds())
	if err != nil {
		return nil, err
	}
	return library.Plan(s.book)
}

// fix finishes what an earlier fix left, and makes the changes that are needed.
func (s *shelf) fix() error {
	s.t.Helper()
	library := s.library()
	item, _, err := library.Recover(s.book)
	if err != nil {
		return err
	}
	s.book = item
	plan, err := library.Plan(item)
	if err != nil || len(plan.Changes) == 0 {
		return err
	}
	if item, err = library.Apply(plan); err == nil {
		s.book = item
	}
	return err
}

// everything is every file below a folder with its content or link target, and
// every folder but the one that Jeeves makes its copies in, which can stay.
func everything(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	assert.NoError(t, filepath.WalkDir(root,
		func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir():
				if d.Name() != "staging" {
					out[path] = "a folder"
				}
				return nil
			case d.Type()&fs.ModeSymlink != 0:
				out[path], err = os.Readlink(path)
				return err
			}
			content, err := os.ReadFile(path)
			out[path] = string(content)
			return err
		}))
	return out
}

// assertRefused checks that do fails with this message, and changes nothing in
// the library or beside it.
func (s *shelf) assertRefused(message string, do func() error) {
	s.t.Helper()
	before := everything(s.t, filepath.Dir(s.root))
	err := do()
	assert.Error(s.t, err)
	assert.Contains(s.t, err.Error(), message)
	assert.Equal(s.t, before, everything(s.t, filepath.Dir(s.root)))
}

// assertFixed checks that the library holds this and nothing of Jeeves's but
// the texts of its items, that the folder the book was in is gone if it is
// empty, and that fixing again finds nothing to do.
func (s *shelf) assertFixed(want map[string]string) {
	s.t.Helper()
	assert.Equal(s.t, want, tree(s.t, s.root))
	before := everything(s.t, s.root)
	for path := range before {
		if folder, name := filepath.Split(path); strings.HasSuffix(
			folder, "/.jeeves/") {
			assert.SliceContains(s.t,
				[]string{"library.toml", "lock.toml", "overrides.toml"}, name)
		}
	}
	for _, folder := range []string{"in", ".in"} {
		_, there := before[filepath.Join(s.root, folder)]
		_, needed := want[folder+"/mine.txt"]
		assert.Equal(s.t, needed, there, "%s", folder)
	}
	plan, err := s.plan()
	assert.NoError(s.t, err)
	assert.Zero(s.t, plan.Changes)
	assert.NoError(s.t, s.fix())
	assert.Equal(s.t, before, everything(s.t, s.root))
}

// note is a note of the book X, with more fields before its shelf.
func note(title, body string, more ...string) string {
	return "book: X\n" + strings.Join(more, "") + "shelf: A\ntitle: " +
		title + "\n\n" + body
}

// fixes are books that aren't as they should be, and what the library then has
// to hold.
var fixes = []struct {
	name   string
	change func(*shelf)
	want   map[string]string
}{
	{"everything", func(*shelf) {}, map[string]string{
		"A/X/T1.note": note("T1", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	{"names that swap", func(s *shelf) {
		assert.NoError(s.t, s.fix())
		s.override("[file.1]\ntitle = \"T2\"\n[file.2]\ntitle = \"T1\"\n")
	}, map[string]string{
		"A/X/T1.note": note("T1", "two"), "A/X/T2.note": note("T2", "one"),
		"A/X/log.txt": "mine",
	}},
	{"another letter case, and names that swap", func(s *shelf) {
		assert.NoError(s.t, s.fix())
		s.override("[item.path]\nshelf = \"a\"\nbook = \"x\"\n" +
			"[file.1.path]\ntitle = \"t2\"\n[file.2.path]\ntitle = \"t1\"\n")
	}, map[string]string{
		"a/x/t1.note": note("T2", "two"), "a/x/t2.note": note("T1", "one"),
		"a/x/log.txt": "mine",
	}},
	{"a folder with a name of its own", func(s *shelf) {
		s.move(`in/AC\DC`)
	}, map[string]string{
		"A/X/T1.note": note("T1", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	{"a hidden folder", func(s *shelf) { s.move(".in/x") }, map[string]string{
		"A/X/T1.note": note("T1", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	{"names for templates", func(s *shelf) {
		s.override("[item.path]\nbook = \"Short\"\n" +
			"[file.1.path]\ntitle = \"First\"\n")
	}, map[string]string{
		"A/Short/First.note": note("T1", "one"),
		"A/Short/T2.note":    note("T2", "two"),
		"A/Short/log.txt":    "mine",
	}},
	// The item's wins over the lockfile's for a file, and the file's over both.
	{"overrides", func(s *shelf) {
		replace(s.t, s.path(lockName), "title = \"T1\"",
			"title = \"T1\"\nauthor = \"Locked\"\npages = 3")
		s.override("[item]\nauthor = \"Item\"\n" +
			"[file.1]\npages = \"\"\n[file.2]\nauthor = \"File\"\n")
	}, map[string]string{
		"A/X/T1.note": "author: Item\n" + note("T1", "one"),
		"A/X/T2.note": "author: File\n" + note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	{"every type of field", func(s *shelf) {
		s.override("[item]\nwritten = \"1959-08\"\nfinished = true\n" +
			"topics = [\"a\", \"\", \"b\"]\npages = 0\n")
	}, map[string]string{
		"A/X/T1.note": "book: X\nfinished: true\npages: 0\nshelf: A\n" +
			"title: T1\ntopics: a; b\nwritten: 1959-08\n\none",
		"A/X/T2.note": "book: X\nfinished: true\npages: 0\nshelf: A\n" +
			"title: T2\ntopics: a; b\nwritten: 1959-08\n\ntwo",
		"A/X/log.txt": "mine",
	}},
	{"fields that no longer apply", func(s *shelf) {
		assert.NoError(s.t, s.fix())
		s.write("T1.note", "mood: calm\ngenre: Jazz\n"+note("T1", "one"))
	}, map[string]string{
		"A/X/T1.note": note("T1", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	// The book's own setting wins over the library's.
	{"tidy-up rules", func(s *shelf) {
		replace(s.t, filepath.Join(s.root, ".jeeves/library.toml"),
			"[names]", "[normalize]\ntitles = \"kept\"\n[names]")
		replace(s.t, s.path(lockName), "\"T1\"", "\"a\"")
		s.override("[normalize]\ntitles = \"upper\"\n" +
			"[file.2]\ntitle = \"b\"\n")
	}, map[string]string{
		"A/X/A.note": note("A", "one"), "A/X/b.note": note("b", "two"),
		"A/X/log.txt": "mine",
	}},
	{"tidy-up rules that the book turns off", func(s *shelf) {
		replace(s.t, filepath.Join(s.root, ".jeeves/library.toml"),
			"[names]", "[normalize]\ntitles = \"upper\"\n[names]")
		replace(s.t, s.path(lockName), "\"T1\"", "\"a\"")
		s.override("[normalize]\ntitles = \"kept\"\n")
	}, map[string]string{
		"A/X/a.note": note("a", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	{"junk above", func(s *shelf) {
		s.move("in/deep/x")
		write(s.t, filepath.Join(s.root, "in/.DS_Store"), "x")
		write(s.t, filepath.Join(s.root, "in/deep/._x"), "x")
	}, map[string]string{
		"A/X/T1.note": note("T1", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine",
	}},
	{"files of the user above", func(s *shelf) {
		write(s.t, filepath.Join(s.root, "in/.DS_Store"), "x")
		write(s.t, filepath.Join(s.root, "in/mine.txt"), "x")
	}, map[string]string{
		"A/X/T1.note": note("T1", "one"), "A/X/T2.note": note("T2", "two"),
		"A/X/log.txt": "mine", "in/.DS_Store": "x", "in/mine.txt": "x",
	}},
}

// move puts the book in another folder by hand.
func (s *shelf) move(folder string) {
	s.t.Helper()
	to := filepath.Join(s.root, folder)
	assert.NoError(s.t, os.MkdirAll(filepath.Dir(to), 0o755))
	assert.NoError(s.t, os.Rename(s.path(""), to))
	// Only goes if the book was all that it held.
	_ = os.Remove(filepath.Dir(s.path("")))
	s.book = folder
}

func TestFix(t *testing.T) {
	t.Parallel()
	for _, c := range fixes {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newShelf(t)
			c.change(s)
			assert.NoError(t, s.fix())
			s.assertFixed(c.want)
		})
	}
}

// Books that disagree about a folder's spelling don't rename it back and forth.
func TestBooksThatShareAFolderSettle(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	other := *s
	other.book = "in/y"
	writeBook(t, s.root, other.book, "Y", "three")
	other.override("[item.path]\nshelf = \"a\"\n")
	assert.NoError(t, other.fix())
	want := tree(t, s.root)
	assert.Equal(t, 4, len(want))
	s.assertFixed(want)
	other.assertFixed(want)
}

func TestFixKeepsPermissions(t *testing.T) {
	t.Parallel()
	s := newShelf(t)
	want := map[string]fs.FileMode{
		"1.note": 0o444, "2.note": 0o640, lockName: 0o600}
	for name, mode := range want {
		assert.NoError(t, os.Chmod(s.path(name), mode))
	}
	assert.NoError(t, s.fix())
	for before, after := range map[string]string{
		"1.note": "T1.note", "2.note": "T2.note", lockName: lockName,
	} {
		info, err := os.Stat(s.path(after))
		assert.NoError(t, err)
		assert.Equal(t, want[before], info.Mode().Perm(), "%s", after)
	}
}

// Saving new names in the lockfile loses nothing else that it says.
func TestTheLockfileKeepsItsValues(t *testing.T) {
	t.Parallel()
	s := newShelf(t)
	replace(t, s.path(lockName), "metadata = \"none\"",
		"metadata = \"none\"\nfetched = 2026-12-24")
	replace(t, s.path(lockName), "[item]", "[item]\ngenre = \"\"\n"+
		"finished = false\nwritten = \"1959\"\n"+
		"topics = [\"a\", \"b \\\"c\\\" \\\\ \\u007f\"]")
	replace(t, s.path(lockName), "title = \"T1\"",
		"title = \"T1\"\npages = 3\nauthor = \"one\\ntwo\\t\"\ntopics = []")
	decode := func() (out map[string]any) {
		content, err := os.ReadFile(s.path(lockName))
		assert.NoError(t, err)
		assert.NoError(t, toml.Unmarshal(content, &out))
		return out
	}
	want := decode()
	files := want["file"].(map[string]any)
	files["1"].(map[string]any)["name"] = "Other.note"
	files["2"].(map[string]any)["name"] = "T2.note"
	// The kind can't store a line break, so the file gets another value.
	s.override("[file.1]\nauthor = \"\"\n[file.1.path]\ntitle = \"Other\"\n")
	assert.NoError(t, s.fix())
	assert.Equal(t, want, decode())
}

// refusals are problems that fixing can't solve, and what it says.
var refusals = []struct {
	want   string
	change func(*shelf)
}{
	{"missing: 1.note (1)", func(s *shelf) {
		assert.NoError(s.t, os.Rename(s.path("1.note"), s.path("new.note")))
	}},
	{"content doesn't match the lockfile", func(s *shelf) {
		s.write("1.note", "\n\ntwo")
	}},
	{"1.note: not a note", func(s *shelf) { s.write("1.note", "no") }},
	{"needs a name that is taken", func(s *shelf) {
		s.write("t1.NOTE", "theirs")
	}},
	{"would both be named", func(s *shelf) {
		s.override("[file.1]\ntitle = \"t2\"\n")
	}},
	{"already exists", func(s *shelf) {
		write(s.t, filepath.Join(s.root, "A/X/theirs"), "")
	}},
	{"can't move inside itself", func(s *shelf) { s.move("A") }},
	{"is inside another item", func(s *shelf) {
		write(s.t, filepath.Join(s.root, "A", lockName), "version = 1\n")
	}},
	{"is behind a link", func(s *shelf) {
		outside := filepath.Join(filepath.Dir(s.root), "outside")
		assert.NoError(s.t, os.Mkdir(outside, 0o755))
		assert.NoError(s.t, os.Symlink(outside, filepath.Join(s.root, "A")))
	}},
	{"folder isn't empty", func(s *shelf) {
		s.write(".jeeves/renaming/0", "theirs")
	}},
}

func TestFixRefusesWhatItCannotSolve(t *testing.T) {
	t.Parallel()
	for _, c := range refusals {
		t.Run(c.want, func(t *testing.T) {
			t.Parallel()
			s := newShelf(t)
			c.change(s)
			s.assertRefused(c.want, s.fix)
		})
	}
}

// Whatever changes between the review and the approval stops the fix.
func TestAChangeAfterTheReviewStopsTheFix(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*shelf){
		"a field": func(s *shelf) { s.write("1.note", "genre: Jazz\n\none") },
		"the overrides": func(s *shelf) {
			s.override("[item]\ngenre = \"Jazz\"\n")
		},
		"the lockfile": func(s *shelf) {
			replace(s.t, s.path(lockName), "version = 1", "version = 1 # new")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelf(t)
			plan, err := s.plan()
			assert.NoError(t, err)
			change(s)
			s.assertRefused("changed since it was read", func() error {
				_, err := s.library().Apply(plan)
				return err
			})
		})
	}
}

// Media that the lockfile doesn't name is reported, and nothing else is.
func TestUnmanagedMediaIsReported(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	s.write("bonus.note", "\n\nbonus")
	s.write("Scans/back.jpg", "jpg")
	plan, err := s.plan()
	assert.NoError(t, err)
	assert.Equal(t, []string{"bonus.note"}, plan.Unmanaged)
	assert.Zero(t, plan.Changes)
}

// What an interrupted run left is data from disk, and can say anything.
func TestAHostilePendingFileIsRefused(t *testing.T) {
	t.Parallel()
	file := func(step, key, from, to string) string {
		return "step = \"" + step + "\"\n[file." + key + "]\nfrom = \"" + from +
			"\"\nto = \"" + to + "\"\n"
	}
	folder := func(from, to string) string {
		return "step = \"place\"\n[folder]\nfrom = \"" + from + "\"\nto = \"" +
			to + "\"\n"
	}
	for name, pending := range map[string]string{
		"from outside":        file("collect", "1", "../x", "y"),
		"to outside":          file("collect", "1", "T1.note", "../x"),
		"to an absolute path": file("collect", "1", "T1.note", "/tmp/x"),
		"over its own folder": file("collect", "1", "T1.note", ".JEEVES"),
		"an unknown file":     file("collect", "9", "log.txt", "y"),
		"a file of the user":  file("collect", "1", "log.txt", "y"),
		"one name for two": file("collect", "1", "T1.note", "z") +
			"[file.2]\nfrom = \"T2.note\"\nto = \"Z\"\n",
		"a file that is gone":     file("place", "1", "T1.note", "gone"),
		"a folder outside":        folder("A/X", "../out"),
		"an absolute folder":      folder("A/X", "/tmp/out"),
		"a folder in .jeeves":     folder("A/X", "a/.jeeves/b"),
		"a hidden folder":         folder("A/X", "a/.hidden"),
		"from a folder outside":   folder("../x", "y"),
		"a folder in the item":    folder("x", "A/X/below"),
		"an unknown step":         "step = \"sideways\"\n",
		"something else entirely": "nonsense",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := settledShelf(t)
			s.write(".jeeves/pending.toml", pending)
			s.assertRefused("pending.toml", s.fix)
		})
	}
}

// Renames go through a folder, which mustn't lead anywhere else.
func TestLinksInRenamingAreRefused(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"collect", "place"} {
		for name, setUp := range map[string]func(s *shelf, renaming, theirs string){
			"the folder": func(s *shelf, renaming, theirs string) {
				assert.NoError(s.t, os.Symlink(filepath.Dir(theirs), renaming))
			},
			"a file": func(s *shelf, renaming, theirs string) {
				assert.NoError(s.t, os.Mkdir(renaming, 0o755))
				assert.NoError(s.t,
					os.Symlink(theirs, filepath.Join(renaming, "0")))
			},
			"a folder for a file": func(s *shelf, renaming, _ string) {
				write(s.t, filepath.Join(renaming, "0/x"), "theirs")
			},
		} {
			t.Run(step+"/"+name, func(t *testing.T) {
				t.Parallel()
				s := settledShelf(t)
				s.write(".jeeves/pending.toml", "step = \""+step+"\"\n"+
					"[file.1]\nfrom = \"T1.note\"\nto = \"new.note\"\n")
				theirs := filepath.Join(filepath.Dir(s.root), "outside/0")
				write(t, theirs, "theirs")
				setUp(s, s.path(".jeeves/renaming"), theirs)
				s.assertRefused("renaming", s.fix)
			})
		}
	}
}

// Someone else moved the book, so the folder it was in isn't Jeeves's to remove.
func TestOnlyFoldersThatHeldTheBookAreRemoved(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	empty := filepath.Join(s.root, "empty/deep")
	assert.NoError(t, os.MkdirAll(empty, 0o755))
	want := tree(t, s.root)
	s.write(".jeeves/pending.toml", "step = \"place\"\n"+
		"[folder]\nfrom = \"empty/deep/x\"\nto = \"elsewhere\"\n")
	assert.NoError(t, s.fix())
	s.assertFixed(want)
	_, err := os.Stat(empty)
	assert.NoError(t, err)
}

func TestBadOverridesAreErrors(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	for _, c := range []struct{ overrides, want string }{
		{"[item]\ngerne = \"Jazz\"", "[item] unknown field: gerne"},
		{"[file.9]\ntitle = \"X\"", "no such file in the lockfile"},
		{"[item]\ntitle = \"X\"", "title must be set for each file"},
		{"[item]\nwritten = 1959", "written must be a quoted date"},
		{"[item]\nwritten = 1959-08-17", "written must be a quoted date"},
		{"[item]\nwritten = \"59\"", "written must be a quoted date"},
		{"[item]\npages = -1", "pages must be a whole number, 0 or more"},
		{"[item]\nfinished = 1", "finished must be true or false"},
		{"[item]\ngenre = [\"a\"]", "genre must be a string"},
		{"[item]\ntopics = \"a\"", "topics must be a list of strings"},
		{"[item]\nbook = \"\"", "1: book is missing"},
		{"[item.path]\ntitle = \"X\"", "title must be set for each file"},
		{"[item.path]\nshelf = \"\"", "name is empty"},
		{"[file.1.path]\ntitel = \"X\"", "path] unknown field: titel"},
		{"[normalize]\ntitles = \"x\"", "must be one of: kept, upper"},
		{"[normalize]\nfoo = \"x\"", "unknown setting: foo"},
		{"[file.2]\ntitle = \"t1\"", "1 and 2"},
		{"[itme]\n", "unknown key: itme"},
		{"[names]\nbook = \"x\"", "unknown key: names"},
		{"[item]\npath = 1", "path must be a table"},
		{"file = 1", "file must be a table"},
		{"[file]\n1 = 1", "1 must be a table"},
		{"[item]\ngenre = \"a\"\ngenre = \"b\"", "overrides.toml: "},
	} {
		s.override(c.overrides)
		_, err := s.plan()
		assert.Error(t, err, "%s", c.overrides)
		assert.Contains(t, err.Error(), c.want, "%s", c.overrides)
	}
}

func TestBadLockfilesAreErrors(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	content, err := os.ReadFile(s.path(lockName))
	assert.NoError(t, err)
	for _, c := range []struct{ old, new, want string }{
		{"version = 1", "version = 9", "unsupported version: 9"},
		{"version = 1\n", "", "version is missing"},
		{"version = 1", "version = \"1\"", "version is missing"},
		{"version = 1", "version = 1\nextra = 1", "unknown key: extra"},
		{"version = 1", "version = 1\nfetched = 1", "fetched must be a date"},
		{"sha256:", "sha256:zz", "hash isn't valid"},
		{"T1.note", "../x.note", "name must be a plain file name"},
		{"T2.note", "T1.note", "another file has the same name"},
		{"[item]", "[item]\nfoo = 1", "unknown field: foo"},
		{"[item]", "[item]\ntitle = \"x\"", "title must be set for each file"},
	} {
		assert.Contains(t, string(content), c.old)
		s.write(lockName, strings.Replace(string(content), c.old, c.new, 1))
		_, err := s.plan()
		assert.Error(t, err, "%s", c.new)
		assert.Contains(t, err.Error(), c.want, "%s", c.new)
	}
}

func TestBadConfigsAreErrors(t *testing.T) {
	t.Parallel()
	s := newShelf(t)
	config := (&notes{}).DefaultConfig()
	for _, c := range []struct{ old, new, want string }{
		{"version = 1", "version = 2", "unsupported version: 2"},
		{`"notes"`, `"video"`, "unknown kind: video"},
		{"[names]", "extra = 1\n[names]", "unknown key: extra"},
		{"[names]", "[names]\nextra = 1", "unknown key: extra"},
		{"[names]", "[names]\nascii = 1", "ascii must be true or false"},
		{"[names]", "convert = \"memo\"\n[names]", "convert needs sync_from"},
		{"[names]", "sync_from = \"x\"\n[names]",
			"sync_from must be an absolute path"},
		{"[names]", "[other]", "unknown key: other"},
		{"{{ book }}", "{{ bok }}", "path 2 template: unknown field: bok"},
	} {
		assert.Contains(t, config, c.old)
		write(t, filepath.Join(s.root, ".jeeves/library.toml"),
			strings.Replace(config, c.old, c.new, 1))
		_, err := core.Open(s.root, s.kinds())
		assert.Error(t, err, "%s", c.new)
		assert.Contains(t, err.Error(), c.want, "%s", c.new)
	}
}

// Items are found from inside them and from above, and hidden folders are only
// looked in when named.
func TestFindingItems(t *testing.T) {
	t.Parallel()
	s := settledShelf(t)
	s.write("Scans/back.jpg", "jpg")
	writeBook(t, s.root, "B/Y", "Y", "three")
	writeBook(t, s.root, ".hidden/Z", "Z", "four")
	assert.NoError(t, os.MkdirAll(filepath.Join(s.root, "lost/.jeeves"), 0o755))
	write(t, filepath.Join(s.root, "other/.jeeves/library.toml"), "")
	find := func(paths ...string) (core.Found, error) {
		for i := range paths {
			paths[i] = filepath.Join(s.root, paths[i])
		}
		return s.library().Items(paths)
	}
	for _, c := range []struct {
		paths, items, unlocked []string
	}{
		{[]string{"."}, []string{"A/X", "B/Y"}, []string{"lost"}},
		{[]string{"A"}, []string{"A/X"}, nil},
		{[]string{"A/X/Scans", "A", "B"}, []string{"A/X", "B/Y"}, nil},
		{[]string{".hidden"}, []string{".hidden/Z"}, nil},
		{[]string{"lost"}, nil, []string{"lost"}},
	} {
		found, err := find(slices.Clone(c.paths)...)
		assert.NoError(t, err)
		assert.Equal(t, core.Found{Items: c.items, Unlocked: c.unlocked},
			found, "%v", c.paths)
	}

	// Another spelling is the same folder where the filesystem says so.
	if _, err := os.Stat(filepath.Join(s.root, "a/x")); err == nil {
		found, err := find("a/x")
		assert.NoError(t, err)
		assert.Equal(t, []string{"A/X"}, found.Items)
	}
	_, err := find("..")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "not in the library")

	s.write("inner/.jeeves/lock.toml", "version = 1\n")
	_, err = find(".")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "is an item inside another one, A/X")
}

func skipRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root can read and write anything")
	}
}

// lock changes a folder's permissions until the test ends.
func lock(t *testing.T, folder string, mode fs.FileMode) {
	t.Helper()
	assert.NoError(t, os.Chmod(folder, mode))
	t.Cleanup(func() { _ = os.Chmod(folder, 0o755) })
}

func TestAFolderThatCannotBeReadIsLeftOut(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	s := settledShelf(t)
	closed := filepath.Join(s.root, "Closed")
	assert.NoError(t, os.Mkdir(closed, 0o755))
	lock(t, closed, 0)
	found, err := s.library().Items([]string{s.root})
	assert.NoError(t, err)
	assert.Equal(t, core.Found{
		Items: []string{"A/X"}, Unreadable: []string{"Closed"}}, found)
}

func TestInitOnlyMakesNewLibraries(t *testing.T) {
	t.Parallel()
	s := newShelf(t)
	for _, folder := range []string{s.root, s.path("")} {
		s.assertRefused("already in the library", func() error {
			_, err := core.Init(folder, "notes", s.kinds())
			return err
		})
	}
	outside := filepath.Join(filepath.Dir(s.root), "new")
	assert.NoError(t, os.Mkdir(outside, 0o755))
	s.assertRefused("unknown kind: films", func() error {
		_, err := core.Init(outside, "films", s.kinds())
		return err
	})
}

// removal removes notes of the book by name.
func (s *shelf) removal(names ...string) ([]string, error) {
	s.t.Helper()
	removal, err := s.library().Removal(s.book, names)
	if err != nil {
		return nil, err
	}
	return removal.Run()
}

func TestRemoving(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*shelf){
		"a note": func(*shelf) {},
		"one that is gone": func(s *shelf) {
			assert.NoError(s.t, os.Remove(s.path("T1.note")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := settledShelf(t)
			s.override("[file.1]\ntitle = \"T1\"\n[file.2]\ntitle = \"T2\"\n")
			change(s)
			_, err := s.removal("T1.note")
			assert.NoError(t, err)
			s.assertFixed(map[string]string{
				"A/X/T2.note": note("T2", "two"), "A/X/log.txt": "mine"})
			s.assertRefused("no files would be left", func() error {
				_, err := s.removal("T2.note")
				return err
			})
		})
	}
}

func TestRemovingRefusesWhatIsInDoubt(t *testing.T) {
	t.Parallel()
	t.Run("a file of the user", func(t *testing.T) {
		t.Parallel()
		s := settledShelf(t)
		s.assertRefused("not in the lockfile", func() error {
			_, err := s.removal("log.txt")
			return err
		})
	})
	t.Run("another letter case", func(t *testing.T) {
		t.Parallel()
		s := settledShelf(t)
		assert.NoError(t, os.Rename(s.path("T1.note"), s.path("t1.note")))
		if _, err := os.Stat(s.path("T1.note")); err != nil {
			t.Skip("the filesystem tells letter cases apart")
		}
		s.assertRefused("spelled another way", func() error {
			_, err := s.removal("T1.note")
			return err
		})
	})
	t.Run("a change after the review", func(t *testing.T) {
		t.Parallel()
		s := settledShelf(t)
		removal, err := s.library().Removal(s.book, []string{"T1.note"})
		assert.NoError(t, err)
		s.write("T1.note", note("T1", "something else"))
		s.assertRefused("changed since it was read", func() error {
			_, err := removal.Run()
			return err
		})
	})
}

// Saving would put a file of its own in the place of a link.
func TestLinkedTextsAreRefused(t *testing.T) {
	t.Parallel()
	for _, name := range []string{lockName, overridesName} {
		s := settledShelf(t)
		s.override("[item]\n")
		theirs := filepath.Join(filepath.Dir(s.root), "linked")
		assert.NoError(t, os.Rename(s.path(name), theirs))
		assert.NoError(t, os.Symlink(theirs, s.path(name)))
		s.assertRefused("not a regular file", func() error {
			_, err := s.removal("T1.note")
			return err
		})
		s.assertRefused("not a regular file", func() error {
			_, err := s.library().Edit(s.book)
			return err
		})
	}
}

// An edit is saved before the files are written, and the error says so.
func TestAnEditThatFailsAfterSavingSaysSo(t *testing.T) {
	t.Parallel()
	skipRoot(t)
	s := settledShelf(t)
	edit, err := s.library().Edit(s.book)
	assert.NoError(t, err)
	plan, err := edit.Plan([]byte("[item]\ngenre = \"Jazz\"\n"))
	assert.NoError(t, err)
	lock(t, s.path(""), 0o555)
	_, err = s.library().Apply(plan)
	var saved *core.SavedError
	assert.True(t, errors.As(err, &saved), "%v", err)

	lock(t, s.path(""), 0o755)
	assert.NoError(t, s.fix())
	s.assertFixed(map[string]string{
		"A/X/T1.note": note("T1", "one", "genre: Jazz\n"),
		"A/X/T2.note": note("T2", "two", "genre: Jazz\n"),
		"A/X/log.txt": "mine",
	})
}
