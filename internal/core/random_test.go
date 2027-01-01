//go:build testhooks

package core_test

// Random changes to a library, with syncs in between, some of them killed,
// along library -> mid -> device. Both synced libraries must end up like new
// ones. A failure names its seed, which JEEVES_SEED runs again alone, and
// JEEVES_RANDOM=10m runs seeds from a random one for that long (with go test
// -timeout, and -v to see which).

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

const (
	// Books that never change, so that no run removes more than half.
	fixedBooks   = 4
	mutableBooks = 3
	rounds       = 3
)

var (
	randomFolders = []string{"m", "b", "c/d", "c/e", "é", "f", "g/h/i", "k"}
	randomNames   = []string{"P", "Q", "R", "S", "T", "U", "V", "Ö"}
)

type randomBook struct {
	folder, name, genre, title, short string
	bodies                            []int
	// ids are those of the notes, or nil if it was never fixed since files have
	// them.
	ids []string
}

type world struct {
	t           *testing.T
	r           *rand.Rand
	mid, device *shelves
	books       []*randomBook
	lastID      int
}

// stamp gives the notes of a book that have no ID one.
func (w *world) stamp(b *randomBook) {
	for len(b.ids) < len(b.bodies) {
		w.lastID++
		b.ids = append(b.ids, fmt.Sprintf("id-%d", w.lastID))
	}
}

func (w *world) source(folder string) string {
	return filepath.Join(w.mid.src, folder)
}

func (w *world) put(b *randomBook) {
	w.t.Helper()
	assert.NoError(w.t, os.RemoveAll(w.source(b.folder)))
	lock := "version = 1\nmetadata = \"none\"\n\n[item]\nshelf = \"A\"\n" +
		"book = \"" + b.name + "\"\n"
	if b.genre != "" {
		lock += "genre = \"" + b.genre + "\"\n"
	}
	for i, body := range b.bodies {
		n := strconv.Itoa(i + 1)
		text := "about " + strconv.Itoa(body)
		title := "T" + n + "-" + strconv.Itoa(body)
		if i == 0 && b.title != "" {
			title = b.title
		}
		head := "\n"
		if b.ids != nil {
			head = "id: " + b.ids[i] + "\n"
		}
		write(w.t, filepath.Join(w.source(b.folder), n+".note"), head+"\n"+text)
		lock += "\n[file." + n + "]\nname = \"" + n + ".note\"\nhash = \"" +
			string(core.NewData([]byte(text), "").Hash) +
			"\"\ntitle = \"" + title + "\"\n"
		if b.ids != nil {
			lock += "id = \"" + b.ids[i] + "\"\n"
		}
	}
	write(w.t, filepath.Join(w.source(b.folder), lockName), lock)
	if b.short != "" {
		write(w.t, filepath.Join(w.source(b.folder), overridesName),
			"[item.path]\nbook = \""+b.short+"\"\n")
	}
}

// free is one of all that no book has.
func (w *world) free(all []string, of func(*randomBook) string) string {
	var free []string
	for _, one := range all {
		if !slices.ContainsFunc(w.books, func(b *randomBook) bool {
			return of(b) == one
		}) {
			free = append(free, one)
		}
	}
	return free[w.r.IntN(len(free))]
}

func folderOf(b *randomBook) string { return b.folder }
func nameOf(b *randomBook) string   { return b.name }

// body is one of few, so that books share some content.
func (w *world) body() int { return 1 + w.r.IntN(10) }

func (w *world) add() {
	b := &randomBook{folder: w.free(randomFolders, folderOf),
		name: w.free(randomNames, nameOf), bodies: []int{w.body()}}
	for range w.r.IntN(3) {
		b.bodies = append(b.bodies, w.body())
	}
	switch w.r.IntN(4) {
	case 0: // It has no IDs yet.
	case 1:
		// As a copy of the folder of another book has.
		if other := w.books[len(w.books)-1]; other.ids != nil {
			b.ids = slices.Clone(other.ids[:min(len(other.ids), len(b.bodies))])
		}
		w.stamp(b)
	default:
		w.stamp(b)
	}
	w.books = append(w.books, b)
	w.put(b)
}

// prune removes folders that held a book, since an empty one is nothing.
func (w *world) prune() {
	for _, folder := range []string{"c", "g/h", "g"} {
		_ = os.Remove(w.source(folder))
	}
}

func (w *world) move(b *randomBook, to string) {
	w.t.Helper()
	assert.NoError(w.t, os.MkdirAll(filepath.Dir(w.source(to)), 0o755))
	assert.NoError(w.t, os.Rename(w.source(b.folder), w.source(to)))
	b.folder = to
	w.prune()
}

func (w *world) change() {
	w.t.Helper()
	changing := w.books[fixedBooks:]
	kind := w.r.IntN(14)
	if kind == 0 || len(changing) < 2 {
		if len(changing) < mutableBooks {
			w.add()
			w.t.Logf("add %v", *w.books[len(w.books)-1])
			return
		}
		kind = 1
	}
	i := w.r.IntN(len(changing))
	a, b := changing[i], changing[(i+1)%len(changing)]
	w.t.Logf("change %d of %v, with %v", kind, *a, *b)
	switch kind {
	case 1:
		assert.NoError(w.t, os.RemoveAll(w.source(a.folder)))
		w.books = slices.DeleteFunc(w.books,
			func(o *randomBook) bool { return o == a })
		w.prune()
	case 2:
		w.move(a, w.free(randomFolders, folderOf))
	case 3:
		from, to := a.folder, b.folder
		w.move(a, "swapping")
		w.move(b, from)
		w.move(a, to)
	case 4:
		a.name = w.free(randomNames, nameOf)
		w.put(a)
	case 5:
		a.name, b.name = b.name, a.name
		w.put(a)
		w.put(b)
	case 6:
		a.bodies[w.r.IntN(len(a.bodies))] = w.body()
		w.put(a)
	case 7:
		if len(a.bodies) > 1 && w.r.IntN(2) == 0 {
			a.bodies = a.bodies[:len(a.bodies)-1]
			a.ids = a.ids[:min(len(a.ids), len(a.bodies))]
		} else if len(a.bodies) < 4 {
			a.bodies = append(a.bodies, w.body())
			if a.ids != nil {
				w.stamp(a)
			}
		}
		w.put(a)
	case 8:
		a.title = []string{"", "New", "Other"}[w.r.IntN(3)]
		w.put(a)
	case 9:
		a.genre = []string{"", "Jazz", "Pop"}[w.r.IntN(3)]
		w.put(a)
	case 10:
		a.short = []string{"", a.name + a.name}[w.r.IntN(2)]
		// A name can have left its short one with another book, and two
		// can't share a folder.
		if slices.ContainsFunc(w.books, func(o *randomBook) bool {
			return o != a && o.short == a.short
		}) {
			a.short = ""
		}
		w.put(a)
	case 11:
		w.note()
	case 12:
		w.settings()
	case 13:
		w.stamp(a)
		w.put(a)
	}
}

func (w *world) either() *shelves {
	return []*shelves{w.mid, w.device}[w.r.IntN(2)]
}

// note puts a file of the user in an item's folder of a synced library.
func (w *world) note() {
	s := w.either()
	var folders []string
	for name := range tree(w.t, s.dst) {
		if !strings.HasSuffix(name, ".log") {
			folders = append(folders, filepath.Dir(name))
		}
	}
	if len(folders) == 0 {
		return
	}
	slices.Sort(folders)
	folder := folders[w.r.IntN(len(folders))]
	name := fmt.Sprintf("%s/%d.log", folder, len(s.own))
	s.put(name, name)
}

// settings changes those of one of the synced libraries.
func (w *world) settings() {
	s := w.either()
	path := filepath.Join(s.dst, ".jeeves/library.toml")
	content, err := os.ReadFile(path)
	assert.NoError(w.t, err)
	text := string(content)
	toggle := func(old, new string) {
		if strings.Contains(text, old) {
			text = strings.Replace(text, old, new, 1)
		} else {
			text = strings.Replace(text, new, old, 1)
		}
	}
	switch w.r.IntN(3) {
	case 0:
		toggle("\"{{ title }}\"", "\"- {{ title }}\"")
	case 1:
		toggle("\nindex = true", "\nindex = false")
	case 2:
		// One book isn't chosen, or is again.
		if start := strings.Index(text, "\nexclude"); start >= 0 {
			end := start + 1 + strings.Index(text[start+1:], "\n")
			text = text[:start] + text[end:]
		} else if len(w.books) > fixedBooks {
			b := w.books[len(w.books)-1]
			folder := b.folder
			if s == w.device {
				folder = "A/" + b.name
			}
			text = strings.Replace(text, "\n[sync]",
				"\n[sync]\nexclude = [\""+folder+"\"]", 1)
		}
	}
	write(w.t, path, text)
}

// syncOnce syncs, and returns how many files were removed.
func (w *world) syncOnce(s *shelves) (removed int, problems []error) {
	w.t.Helper()
	plan, err := s.plan()
	if err != nil {
		return 0, []error{err}
	}
	defer plan.Close()
	problems = plan.Errors
	_, removed, err = plan.Run(func(err error) {
		problems = append(problems, err)
	})
	if err != nil {
		problems = append(problems, err)
	}
	w.t.Logf("%s: removed %d, %v\n%s", filepath.Base(s.dst), removed,
		problems, plan.Review(false))
	return removed, problems
}

// killed syncs, and leaves the library as it was at a random crash point,
// which is what being killed there leaves. If the sync is done before that
// point, it isn't killed.
func (w *world) killed(s *shelves) {
	w.t.Helper()
	at := 1 + w.r.IntN(30)
	card := w.r.IntN(4) == 0
	copied := filepath.Join(w.t.TempDir(), "killed")
	// Files are made at the same time.
	var one sync.Mutex
	points := 0
	kill := func() {
		one.Lock()
		defer one.Unlock()
		if points++; points == at {
			clone(w.t, s.dst, copied)
		}
	}
	if card {
		w.t.Setenv("JEEVES_FAT", s.dst)
		defer w.t.Setenv("JEEVES_FAT", "")
	}
	s.kind.midway = kill
	defer func() { s.kind.midway = nil }()
	core.AtEveryCrashPoint(kill, func() { w.syncOnce(s) })
	w.t.Logf("killed at %d: %v", at, points >= at)
	if points >= at {
		assert.NoError(w.t, os.RemoveAll(s.dst))
		assert.NoError(w.t, os.Rename(copied, s.dst))
	}
}

// syncDevice syncs the device, whatever state the library between is in.
func (w *world) syncDevice() {
	w.t.Helper()
	if w.r.IntN(2) == 0 {
		w.killed(w.device)
		return
	}
	_, err := os.Stat(filepath.Join(w.mid.dst, ".jeeves/syncing"))
	unfinished := err == nil
	removed, _ := w.syncOnce(w.device)
	if unfinished {
		assert.Zero(w.t, removed)
	}
}

// broken syncs while one book can't be read, which keeps its copy.
func (w *world) broken() {
	w.t.Helper()
	// One that isn't chosen is removed, also if it can't be read.
	settings, err := os.ReadFile(
		filepath.Join(w.mid.dst, ".jeeves/library.toml"))
	assert.NoError(w.t, err)
	chosen := slices.DeleteFunc(slices.Clone(w.books),
		func(b *randomBook) bool {
			return strings.Contains(string(settings),
				"\nexclude = [\""+b.folder+"\"]")
		})
	b := chosen[w.r.IntN(len(chosen))]
	record := "source = '" + b.folder + "'\n"
	recorded := func() bool {
		found, err := filepath.Glob(
			filepath.Join(w.mid.dst, ".jeeves/manifest/*.toml"))
		assert.NoError(w.t, err)
		return slices.ContainsFunc(found, func(path string) bool {
			content, err := os.ReadFile(path)
			assert.NoError(w.t, err)
			return strings.Contains(string(content), record)
		})
	}
	if !recorded() {
		return
	}
	lock := filepath.Join(w.source(b.folder), lockName)
	good, err := os.ReadFile(lock)
	assert.NoError(w.t, err)
	write(w.t, lock, "nonsense")
	_, problems := w.syncOnce(w.mid)
	assert.NotZero(w.t, problems)
	assert.True(w.t, recorded(), "the copy of %s went", b.folder)
	write(w.t, lock, string(good))
}

// records are the manifests without what differs between two copies.
func records(t *testing.T, root string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(root, ".jeeves/manifest/*.toml"))
	assert.NoError(t, err)
	var out []string
	for _, path := range found {
		content, err := os.ReadFile(path)
		assert.NoError(t, err)
		lines := slices.DeleteFunc(strings.Split(string(content), "\n"),
			func(line string) bool {
				return strings.HasPrefix(line, "modified = ")
			})
		out = append(out, strings.Join(lines, "\n"))
	}
	slices.Sort(out)
	return out
}

// finish syncs both, which has to work, and compares them with new ones.
func (w *world) finish() {
	w.t.Helper()
	for _, s := range []*shelves{w.mid, w.device} {
		_, problems := w.syncOnce(s)
		assert.NoError(w.t, errors.Join(problems...))
		fresh := s.at(w.t, filepath.Join(w.t.TempDir(), "fresh"))
		config, err := os.ReadFile(
			filepath.Join(s.dst, ".jeeves/library.toml"))
		assert.NoError(w.t, err)
		write(w.t, filepath.Join(fresh.dst, ".jeeves/library.toml"),
			string(config))
		fresh.sync()
		want := tree(w.t, fresh.dst)
		for path, content := range s.own {
			_, err := os.Stat(filepath.Join(s.dst, path))
			assert.False(w.t, errors.Is(err, fs.ErrNotExist),
				"%s is gone", path)
			want[path] = content
		}
		s.assertSynced(want)
		assert.Equal(w.t, records(w.t, fresh.dst), records(w.t, s.dst))
	}
}

func runWorld(t *testing.T, seed uint64) {
	t.Helper()
	t.Logf("run it again with JEEVES_SEED=%d", seed)
	w := &world{t: t, r: rand.New(rand.NewPCG(seed, 1))}
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	shelvesIn := func(src, dst string) *shelves {
		s := &shelves{t: t, kind: &notes{ids: true}, own: map[string]string{},
			src: filepath.Join(base, src), dst: filepath.Join(base, dst)}
		assert.NoError(t, os.Mkdir(s.dst, 0o755))
		return s
	}
	settings := func() string {
		convert := []string{"", "convert = 'memo'\n"}[w.r.IntN(2)]
		index := []string{"false", "true"}[w.r.IntN(2)]
		return convert + "[sync]\nindex = " + index
	}
	w.mid = shelvesIn("src", "mid")
	assert.NoError(t, os.Mkdir(w.mid.src, 0o755))
	_, err = core.Init(w.mid.src, "notes", w.mid.kinds())
	assert.NoError(t, err)
	for i := range fixedBooks {
		b := &randomBook{folder: fmt.Sprintf("fixed%d", i),
			name: fmt.Sprintf("Fixed %d", i), bodies: []int{11 + i}}
		if i%2 == 0 {
			w.stamp(b)
		}
		w.books = append(w.books, b)
		w.put(b)
	}
	w.add()
	w.add()
	w.mid.start(settings())
	w.device = shelvesIn("mid", "device")
	w.device.start(settings())

	for range rounds {
		for range 1 + w.r.IntN(4) {
			w.change()
		}
		if w.r.IntN(4) == 0 {
			w.broken()
		}
		for range w.r.IntN(4) {
			w.killed(w.mid)
			if w.r.IntN(2) == 0 {
				w.syncDevice()
			}
			if w.r.IntN(3) == 0 {
				w.change()
			}
		}
		if w.r.IntN(2) == 0 {
			w.syncDevice()
		}
		w.finish()
		if t.Failed() {
			return
		}
	}
}

// It can't be parallel, since kills are stood in for by a hook.
func TestRandomChanges(t *testing.T) {
	from, seeds := uint64(1), uint64(10)
	if testing.Short() {
		seeds = 3
	}
	var long time.Duration
	if text := os.Getenv("JEEVES_SEED"); text != "" {
		var err error
		from, err = strconv.ParseUint(text, 10, 64)
		assert.NoError(t, err)
		seeds = 1
	} else if text := os.Getenv("JEEVES_RANDOM"); text != "" {
		var err error
		long, err = time.ParseDuration(text)
		assert.NoError(t, err)
		from, seeds = 1+rand.Uint64N(1<<40), 1<<62
		fmt.Printf("seeds from %d\n", from)
	}
	start := time.Now()
	for seed := from; seed < from+seeds && !t.Failed(); seed++ {
		if long > 0 && time.Since(start) > long {
			fmt.Printf("ran seeds %d to %d\n", from, seed-1)
			break
		}
		t.Run(fmt.Sprint(seed), func(t *testing.T) { runWorld(t, seed) })
	}
}
