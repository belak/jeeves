//go:build testhooks

package e2e

// Random changes to an archive, with syncs in between, some of them killed,
// along library -> ipod -> dap. Both synced libraries must end up like new
// ones. A failure names its seed, which JEEVES_SEED runs again alone, and
// JEEVES_RANDOM=10m runs seeds from a random one for that long (with go test
// -timeout, and -v to see which).

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

const (
	// Albums that never change, so that no run removes more than half.
	fixed   = 4
	mutable = 3
	rounds  = 3
)

var (
	randomFolders = []string{"m", "b", "c/d", "c/e", "é", "f", "g/h/i", "k"}
	randomNames   = []string{"P", "Q", "R", "S", "T", "U", "V", "Ö"}
)

type randomAlbum struct {
	folder, name, genre, title, short string
	tones                             []int
	cover                             int // the seed of its cover, or 0
}

type world struct {
	t      *testing.T
	r      *rand.Rand
	s, dap synced
	albums []*randomAlbum
	notes  map[string]string // what the user put in the synced libraries
}

// made are the tracks by tone, since making one takes a while.
var made sync.Map

type madeTrack struct{ data, md5 string }

func (w *world) track(tone int) madeTrack {
	once, _ := made.LoadOrStore(tone, &sync.Once{})
	key := "track " + strconv.Itoa(tone)
	once.(*sync.Once).Do(func() {
		l := library{t: w.t, root: w.t.TempDir()}
		md5 := l.distinct("t.flac", tone)
		made.Store(key, madeTrack{l.read("t.flac"), md5})
	})
	track, ok := made.Load(key)
	assert.True(w.t, ok)
	return track.(madeTrack)
}

func (w *world) put(a *randomAlbum) {
	w.t.Helper()
	src, folder := w.s.src, "src/"+a.folder
	assert.NoError(w.t, os.RemoveAll(src.path(folder)))
	lock := "version = 1\nmetadata = \"none\"\n\n[item]\nalbum = \"" + a.name +
		"\"\nalbumartist = \"A\"\n"
	if a.genre != "" {
		lock += "genre = \"" + a.genre + "\"\n"
	}
	for i, tone := range a.tones {
		track := w.track(tone)
		file := fmt.Sprintf("t%d.flac", i+1)
		src.write(folder+"/"+file, track.data)
		title := "T" + strconv.Itoa(tone)
		if i == 0 && a.title != "" {
			title = a.title
		}
		lock += fmt.Sprintf("\n[file.\"1-0%d\"]\nname = \"%s\"\n"+
			"hash = \"flac-md5:%s\"\ntitle = \"%s\"\ndisc = 1\nnumber = %d\n",
			i+1, file, track.md5, title, i+1)
	}
	src.write(folder+"/.jeeves/lock.toml", lock)
	if a.short != "" {
		src.write(folder+"/.jeeves/overrides.toml",
			"[names]\nalbum = \""+a.short+"\"\n")
	}
	if a.cover != 0 {
		src.write(folder+"/cover.jpg",
			jpg(w.t, 40+a.cover, 40+a.cover, a.cover))
	}
}

// free is one of all that no album has.
func (w *world) free(all []string, of func(*randomAlbum) string) string {
	var free []string
	for _, one := range all {
		if !slices.ContainsFunc(w.albums, func(a *randomAlbum) bool {
			return of(a) == one
		}) {
			free = append(free, one)
		}
	}
	return free[w.r.IntN(len(free))]
}

func folderOf(a *randomAlbum) string { return a.folder }
func nameOf(a *randomAlbum) string   { return a.name }

// tones are few, so that albums share some audio.
func (w *world) tone() int { return 1 + w.r.IntN(10) }

func (w *world) add(folder, name string) *randomAlbum {
	a := &randomAlbum{folder: folder, name: name, tones: []int{w.tone()}}
	for range w.r.IntN(3) {
		a.tones = append(a.tones, w.tone())
	}
	w.albums = append(w.albums, a)
	w.put(a)
	return a
}

// prune removes folders that held an album, since an empty one is nothing.
func (w *world) prune() {
	for _, folder := range []string{"c", "g/h", "g"} {
		_ = os.Remove(w.s.src.path("src/" + folder))
	}
}

func (w *world) move(a *randomAlbum, to string) {
	w.s.t.Helper()
	w.s.mv("src/"+a.folder, "src/"+to)
	a.folder = to
	w.prune()
}

func (w *world) change() {
	w.t.Helper()
	changing := w.albums[fixed:]
	kind := w.r.IntN(14)
	if kind == 0 || len(changing) < 2 {
		if len(changing) < mutable {
			a := w.add(w.free(randomFolders, folderOf), w.free(randomNames, nameOf))
			w.t.Logf("add %v", *a)
			return
		}
		kind = 1
	}
	i := w.r.IntN(len(changing))
	a, b := changing[i], changing[(i+1)%len(changing)]
	w.t.Logf("change %d of %v, with %v", kind, *a, *b)
	switch kind {
	case 1:
		assert.NoError(w.t, os.RemoveAll(w.s.src.path("src/"+a.folder)))
		w.albums = slices.DeleteFunc(w.albums,
			func(o *randomAlbum) bool { return o == a })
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
		a.tones[w.r.IntN(len(a.tones))] = w.tone()
		w.put(a)
	case 7:
		if len(a.tones) > 1 && w.r.IntN(2) == 0 {
			a.tones = a.tones[:len(a.tones)-1]
		} else if len(a.tones) < 4 {
			a.tones = append(a.tones, w.tone())
		}
		w.put(a)
	case 8:
		a.title = []string{"", "New", "Other"}[w.r.IntN(3)]
		w.put(a)
	case 9:
		a.genre = []string{"", "Jazz", "Pop"}[w.r.IntN(3)]
		w.put(a)
	case 10:
		a.cover = w.r.IntN(4)
		w.put(a)
	case 11:
		a.short = []string{"", a.name + a.name}[w.r.IntN(2)]
		// A name can have left its short one with another album, and two
		// can't share a folder.
		if slices.ContainsFunc(w.albums, func(o *randomAlbum) bool {
			return o != a && o.short == a.short
		}) {
			a.short = ""
		}
		w.put(a)
	case 12:
		w.note()
	case 13:
		w.settings()
	}
}

// note puts a file of the user in an item's folder of a synced library.
func (w *world) note() {
	s := []synced{w.s, w.dap}[w.r.IntN(2)]
	var folders []string
	for _, name := range s.files() {
		if !strings.HasSuffix(name, ".txt") {
			folders = append(folders, filepath.Dir(name))
		}
	}
	if len(folders) == 0 {
		return
	}
	folder := folders[w.r.IntN(len(folders))]
	name := fmt.Sprintf("%s/%d.txt", folder, len(w.notes))
	s.dst.write(name, name)
	w.notes[s.dst.path(name)] = name
}

// settings changes those of one of the synced libraries.
func (w *world) settings() {
	s := []synced{w.s, w.dap}[w.r.IntN(2)]
	text := s.dst.read(".jeeves/library.toml")
	switch w.r.IntN(3) {
	case 0:
		if strings.Contains(text, ". {{ title }}") {
			text = strings.Replace(text, ". {{ title }}", " {{ title }}", 1)
		} else {
			text = strings.Replace(text, " {{ title }}", ". {{ title }}", 1)
		}
	case 1:
		if strings.Contains(text, "\ncover_file = true") {
			text = strings.Replace(text, "\ncover_file = true", "", 1)
		} else {
			text = strings.Replace(text,
				"\n[sync]", "\n[sync]\ncover_file = true", 1)
		}
	case 2:
		// One album isn't chosen, or is again.
		if a := w.albums[len(w.albums)-1]; strings.Contains(text, "\nexclude") {
			start := strings.Index(text, "\nexclude")
			end := start + 1 + strings.Index(text[start+1:], "\n")
			text = text[:start] + text[end:]
		} else if len(w.albums) > fixed {
			folder := "src/" + a.folder
			if s.dst.root == w.dap.dst.root {
				folder = "A/" + a.name
			}
			text = strings.Replace(text, "\n[sync]",
				"\n[sync]\nexclude = [\""+folder+"\"]", 1)
		}
	}
	s.dst.write(".jeeves/library.toml", text)
}

// killed runs a sync that is killed at a random point, unless it is done
// before that.
func (w *world) killed(s synced) {
	w.t.Helper()
	at := 1 + w.r.IntN(30)
	cmd := jeevesCommand("sync", "--yes")
	cmd.Dir = s.dst.root
	cmd.Env = append(slices.Clone(s.env), "JEEVES_CRASH_AT="+strconv.Itoa(at))
	if w.r.IntN(4) == 0 {
		cmd.Env = append(cmd.Env, s.onCard()...)
	}
	out := killable(cmd)
	status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
	signaled := ok && status.Signaled()
	w.t.Logf("%s killed at %d: %v\n%s",
		filepath.Base(s.dst.root), at, signaled, out)
	assert.NotContains(w.t, string(out), "panic:")
	if !signaled {
		assert.True(w.t, cmd.ProcessState.ExitCode() <= 1, "%s", out)
	}
}

// device syncs the dap, whatever state the ipod is in.
func (w *world) device() {
	w.t.Helper()
	if w.r.IntN(2) == 0 {
		w.killed(w.dap)
		return
	}
	unfinished := w.s.dst.exists(".jeeves/syncing")
	out := w.dap.jeeves("sync", "--yes")
	w.t.Logf("dap: %d\n%s%s", out.code, out.stdout, out.stderr)
	assert.True(w.t, out.code <= 1, "%s", out.stderr)
	if unfinished {
		assert.NotContains(w.t, out.stdout, "removed ")
	}
}

// broken syncs while one album can't be read, which keeps its copy.
func (w *world) broken() {
	w.t.Helper()
	// One that isn't chosen is removed, also if it can't be read.
	settings := w.s.dst.read(".jeeves/library.toml")
	chosen := slices.DeleteFunc(slices.Clone(w.albums),
		func(a *randomAlbum) bool {
			return strings.Contains(settings,
				"\nexclude = [\"src/"+a.folder+"\"]")
		})
	a := chosen[w.r.IntN(len(chosen))]
	lock := "src/" + a.folder + "/.jeeves/lock.toml"
	good := w.s.src.read(lock)
	var had []string
	record := "source = 'src/" + a.folder + "'\n"
	for _, m := range w.s.manifests() {
		if strings.Contains(m, record) {
			had = append(had, m)
		}
	}
	if len(had) == 0 {
		return
	}
	w.s.src.write(lock, "nonsense")
	out := w.s.jeeves("sync", "--yes")
	w.t.Logf("broken %s: %d\n%s%s", a.folder, out.code, out.stdout, out.stderr)
	assert.Equal(w.t, 1, out.code)
	assert.True(w.t, slices.ContainsFunc(
		slices.Collect(maps.Values(w.s.manifests())), func(m string) bool {
			return strings.Contains(m, record)
		}), "the copy of %s went", a.folder)
	w.s.src.write(lock, good)
}

// finish syncs both, which has to work, and compares them with new ones.
func (w *world) finish() {
	w.t.Helper()
	for _, s := range []synced{w.s, w.dap} {
		out := s.jeeves("sync", "--yes")
		w.t.Logf("%s: %d\n%s%s", filepath.Base(s.dst.root), out.code,
			out.stdout, out.stderr)
		assert.Equal(w.t, 0, out.code, "%s", out.stderr)
		s.settled()
		s.sameAsNew()
	}
	for path, written := range w.notes {
		content, err := os.ReadFile(path)
		assert.NoError(w.t, err)
		assert.Equal(w.t, written, string(content), "%s", path)
	}
}

func runWorld(t *testing.T, seed uint64) {
	t.Helper()
	t.Logf("run it again with JEEVES_SEED=%d", seed)
	w := &world{t: t, r: rand.New(rand.NewPCG(seed, 1)),
		notes: map[string]string{}}
	src := newLibrary(t, music)
	pick := func(all ...string) string { return all[w.r.IntN(len(all))] }
	// Only the source is needed to make the albums.
	w.s = synced{t: t, src: src}
	for i := range fixed {
		a := &randomAlbum{folder: fmt.Sprintf("fixed%d", i),
			name: fmt.Sprintf("Fixed %d", i), tones: []int{11 + i}}
		w.albums = append(w.albums, a)
		w.put(a)
	}
	for range 2 {
		w.add(w.free(randomFolders, folderOf), w.free(randomNames, nameOf))
	}
	convert := pick("", "convert = \"mp3-v9\"\n")
	w.s = newSynced(t, src, convert+pick("[sync]", "[sync]\ncover_file = true",
		"[sync]\ncover_size = 42"))
	w.s.sync()
	w.dap = newSyncedAs(t, w.s.dst, "dap", pick("", "convert = \"mp3-v9\"\n")+
		pick("[sync]", "[sync]\ncover_file = true", "[sync]\ncover_size = 41"))
	w.dap.dst.edit(".jeeves/library.toml", ". {{ title }}", " {{ title }}", 1)
	w.dap.sync()

	for range rounds {
		for range 1 + w.r.IntN(4) {
			w.change()
		}
		if w.r.IntN(4) == 0 {
			w.broken()
		}
		for range w.r.IntN(4) {
			w.killed(w.s)
			if w.r.IntN(2) == 0 {
				w.device()
			}
			if w.r.IntN(3) == 0 {
				w.change()
			}
		}
		if w.r.IntN(2) == 0 {
			w.device()
		}
		w.finish()
		if t.Failed() {
			return
		}
	}
}

func TestRandomChanges(t *testing.T) {
	t.Parallel()
	if text := os.Getenv("JEEVES_SEED"); text != "" {
		seed, err := strconv.ParseUint(text, 10, 64)
		assert.NoError(t, err)
		runWorld(t, seed)
		return
	}
	var long time.Duration
	seeds, atOnce := uint64(3), uint64(3)
	if text := os.Getenv("JEEVES_RANDOM"); text != "" {
		var err error
		long, err = time.ParseDuration(text)
		assert.NoError(t, err)
		seeds, atOnce = 1<<62, 6
	}
	from := uint64(1)
	if long > 0 {
		from = 1 + rand.Uint64N(1<<40)
		fmt.Printf("seeds from %d\n", from)
	}
	start := time.Now()
	for first := from; first < from+seeds && !t.Failed(); first += atOnce {
		if long > 0 && time.Since(start) > long {
			fmt.Printf("ran seeds %d to %d\n", from, first-1)
			break
		}
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			for seed := first; seed < first+atOnce; seed++ {
				t.Run(fmt.Sprint(seed), func(t *testing.T) {
					t.Parallel()
					runWorld(t, seed)
				})
			}
		})
	}
}
