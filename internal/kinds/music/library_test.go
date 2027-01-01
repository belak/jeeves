//go:build testhooks

package music_test

// Real files in a library, which core plans and changes in this process. TagLib
// reads and writes the files on the side of the tests.

import (
	"crypto/md5"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
	"github.com/belak/jeeves/internal/kinds/music"
)

func TestMain(m *testing.M) { os.Exit(runMain(m)) }

func runMain(m *testing.M) int {
	// Each program that starts makes the whole heap slow to write to again, so
	// a small one is faster.
	debug.SetGCPercent(25)
	cache, err := os.MkdirTemp("", "jeeves-music")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(cache) }()
	for name, value := range map[string]string{
		// The tests must not touch the user's cache.
		"XDG_CACHE_HOME": cache,
		fakes:            filepath.Join(cache, "fakes"),
		// Flush as on a disk that can't empty its own cache.
		"JEEVES_FAIL_AT": fmt.Sprintf("1:%d", syscall.ENOTSUP),
	} {
		if err := os.Setenv(name, value); err != nil {
			panic(err)
		}
	}
	archive = httptest.NewServer(http.HandlerFunc(answer))
	defer archive.Close()
	if err := os.Setenv("JEEVES_COVERART_URL", archive.URL); err != nil {
		panic(err)
	}
	return m.Run()
}

const (
	config = `version = 1
kind = "music"

[names]
path = ["{{ albumartist }}", "{{ album }}"]
file = "{{ number | pad(2) }}. {{ title }}"
`
	item    = "A/Album"
	oneFLAC = item + "/01. T1.flac"
	twoMP3  = item + "/02. T2.mp3"
)

type library struct {
	t    *testing.T
	root string
	kind core.Kind
}

// newLibrary is an empty library, with room beside it.
func newLibrary(t *testing.T) library {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	l := library{t, filepath.Join(base, "library"), music.Kind{}}
	l.write(".jeeves/library.toml", config)
	return l
}

func (l library) path(path string) string { return filepath.Join(l.root, path) }

func (l library) write(path, content string) {
	l.t.Helper()
	full := l.path(path)
	assert.NoError(l.t, os.MkdirAll(filepath.Dir(full), 0o755))
	assert.NoError(l.t, os.WriteFile(full, []byte(content), 0o644))
}

func (l library) read(path string) string {
	l.t.Helper()
	content, err := os.ReadFile(l.path(path))
	assert.NoError(l.t, err)
	return string(content)
}

func (l library) remove(path string) {
	l.t.Helper()
	assert.NoError(l.t, os.RemoveAll(l.path(path)))
}

func (l library) override(text string) {
	l.t.Helper()
	l.write(item+"/.jeeves/overrides.toml", text)
}

func (l library) settings(text string) {
	l.t.Helper()
	l.write(".jeeves/library.toml", config+"\n[normalize]\n"+text+"\n")
}

// files are those below a folder of the library with their content or link
// target.
func (l library) files(folder string) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	root := l.path(folder)
	assert.NoError(l.t, filepath.WalkDir(root,
		func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			name, err := filepath.Rel(root, path)
			switch {
			case err != nil:
				return err
			case d.Type()&fs.ModeSymlink != 0:
				out[name], err = os.Readlink(path)
				return err
			case !d.Type().IsRegular():
				out[name] = d.Type().String()
				return nil
			}
			content, err := os.ReadFile(path)
			out[name] = string(content)
			return err
		}))
	return out
}

// states say whether anything changed, without reading what files hold.
func (l library) states() map[string]string {
	l.t.Helper()
	out := map[string]string{}
	assert.NoError(l.t, filepath.WalkDir(l.path(".."),
		func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			out[path] = fmt.Sprint(info.Mode(), info.Size(),
				info.ModTime().UnixNano(), info.Sys().(*syscall.Stat_t).Ino)
			return nil
		}))
	return out
}

// assertSame compares files without printing what they hold.
func assertSame(t *testing.T, want, got map[string]string) {
	t.Helper()
	sums := func(files map[string]string) map[string]string {
		out := map[string]string{}
		for name, content := range files {
			out[name] = sum(content)
		}
		return out
	}
	assert.Equal(t, sums(want), sums(got))
}

func sum(content string) string {
	return fmt.Sprintf("%d bytes, %x", len(content), md5.Sum([]byte(content)))
}

func (l library) open() *core.Library {
	l.t.Helper()
	opened, err := core.Open(l.root, map[string]core.Kind{"music": l.kind})
	assert.NoError(l.t, err)
	return opened
}

// plan works out the changes to the only item, and checks that this changes
// nothing.
func (l library) plan() (*core.Library, *core.Plan, error) {
	l.t.Helper()
	before := l.states()
	opened := l.open()
	found, err := opened.Items([]string{l.root})
	assert.NoError(l.t, err)
	assert.Equal(l.t, 1, len(found.Items))
	plan, err := opened.Plan(found.Items[0])
	assert.Equal(l.t, before, l.states())
	return opened, plan, err
}

// review is what a fix would show, which is empty if there is nothing to do.
func (l library) review() string {
	l.t.Helper()
	_, plan, err := l.plan()
	assert.NoError(l.t, err)
	if len(plan.Changes) == 0 {
		return ""
	}
	return core.Render(
		l.kind.Schema(), plan.Item, plan.Changes, plan.Unused, false)
}

func (l library) warnings() string {
	l.t.Helper()
	_, plan, err := l.plan()
	assert.NoError(l.t, err)
	return strings.Join(plan.Warnings, "\n")
}

func (l library) try() error {
	l.t.Helper()
	opened, plan, err := l.plan()
	if err == nil {
		_, err = opened.Apply(plan)
	}
	return err
}

// fix makes the changes to the only item, after which none can be left.
func (l library) fix() {
	l.t.Helper()
	assert.NoError(l.t, l.try())
	l.assertSettled()
}

func (l library) assertSettled() {
	l.t.Helper()
	assert.Equal(l.t, "", l.review())
}

// assertRefused checks that the item can't be fixed, and stays as it is.
func (l library) assertRefused(problem string) {
	l.t.Helper()
	before := l.files("..")
	err := l.try()
	assert.Error(l.t, err)
	assert.Contains(l.t, err.Error(), problem)
	assertSame(l.t, before, l.files(".."))
}

// samples are half a second of 16-bit mono, which differ by tone.
func samples(tone int) []byte {
	var out []byte
	for i := range 22_050 {
		out = binary.LittleEndian.AppendUint16(out,
			uint16(int16(i%(90+tone)*100)))
	}
	return out
}

func program(t *testing.T, name string, args ...string) string {
	t.Helper()
	out, err := exec.Command(name, args...).CombinedOutput()
	assert.NoError(t, err, "%s", out)
	return string(out)
}

// made has files that programs made, which only the first test that needs one
// waits for.
var made sync.Map

type file struct {
	once    sync.Once
	content string
}

// once returns what the first call for this name made.
func once(t *testing.T, name string, build func(path string)) string {
	t.Helper()
	value, _ := made.LoadOrStore(name, &file{})
	f := value.(*file)
	f.once.Do(func() {
		path := filepath.Join(t.TempDir(), name)
		build(path)
		content, err := os.ReadFile(path)
		assert.NoError(t, err)
		f.content = string(content)
	})
	assert.NotZero(t, f.content, "%s could not be made", name)
	return f.content
}

// flac and mp3 are files without tags.
func flac(t *testing.T, tone int) string {
	t.Helper()
	return once(t, fmt.Sprintf("%d.flac", tone), func(path string) {
		pcm := path + ".pcm"
		assert.NoError(t, os.WriteFile(pcm, samples(tone), 0o600))
		program(t, "flac", "--silent", "--force-raw-format", "--sign=signed",
			"--endian=little", "--channels=1", "--bps=16",
			"--sample-rate=44100", "-o", path, pcm)
	})
}

func mp3(t *testing.T, tone int) string {
	t.Helper()
	return once(t, fmt.Sprintf("%d.mp3", tone), func(path string) {
		pcm := path + ".pcm"
		assert.NoError(t, os.WriteFile(pcm, samples(tone), 0o600))
		program(t, "lame", "--silent", "-r", "-s", "44.1", "-m", "m", pcm, path)
	})
}

// hash is the content hash of a file without tags.
func hash(t *testing.T, content string) string {
	t.Helper()
	if strings.HasPrefix(content, "fLaC") {
		return fmt.Sprintf("flac-md5:%x", content[4+4+18:4+4+34])
	}
	return fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(content)))
}

// album writes an item of files without tags, which its lockfile names by their
// position.
func (l library) album(contents ...string) {
	l.t.Helper()
	lock := "version = 1\nmetadata = \"none\"\n\n[item]\n" +
		"album = \"Album\"\nalbumartist = \"A\"\n"
	for i, content := range contents {
		ext := "mp3"
		if strings.HasPrefix(content, "fLaC") {
			ext = "flac"
		}
		name := fmt.Sprintf("0%d. T%d.%s", i+1, i+1, ext)
		l.write(item+"/"+name, content)
		lock += fmt.Sprintf("\n[file.\"1-0%d\"]\nname = %q\nhash = %q\n"+
			"title = \"T%d\"\ndisc = 1\nnumber = %d\n",
			i+1, name, hash(l.t, content), i+1, i+1)
	}
	l.write(item+"/.jeeves/lock.toml", lock)
}

var settledDuo struct {
	once  sync.Once
	files map[string]string
}

// duo is an album of a FLAC and an MP3 with nothing left to change.
func duo(t *testing.T) library {
	t.Helper()
	l := newLibrary(t)
	settledDuo.once.Do(func() {
		l.album(flac(t, 1), mp3(t, 2))
		l.fix()
		settledDuo.files = l.files(".")
	})
	assert.NotZero(t, settledDuo.files, "the album could not be made")
	for path, content := range settledDuo.files {
		l.write(path, content)
	}
	return l
}

// tags are a file's tags as TagLib sees them.
func (l library) tags(path string) map[string][]string {
	l.t.Helper()
	tags, err := taglib.ReadTags(l.path(path))
	assert.NoError(l.t, err)
	return tags
}

type pic struct{ kind, desc, data string }

func front(data string) pic { return pic{"Front Cover", "", data} }

func back(data string) pic { return pic{"Back Cover", "", data} }

func (l library) pictures(path string) []taglib.ImageDesc {
	l.t.Helper()
	properties, err := taglib.ReadProperties(l.path(path))
	assert.NoError(l.t, err)
	return properties.Images
}

// embed replaces a file's pictures.
func (l library) embed(path string, pictures ...pic) {
	l.t.Helper()
	for range l.pictures(path) {
		assert.NoError(l.t,
			taglib.WriteImageOptions(l.path(path), nil, 0, "", "", ""))
	}
	for i, p := range pictures {
		mime := "image/jpeg"
		if strings.HasPrefix(p.data, "\x89PNG") {
			mime = "image/png"
		}
		assert.NoError(l.t, taglib.WriteImageOptions(
			l.path(path), []byte(p.data), i, p.kind, p.desc, mime))
	}
	// TagLib also adds an ID3v1 tag to an MP3.
	content := l.read(path)
	if at := len(content) - 128; strings.HasPrefix(content[at:], "TAG") {
		l.write(path, content[:at])
	}
}

// covers lists a file's pictures as TagLib sees them.
func (l library) covers(path string) []string {
	l.t.Helper()
	var out []string
	for i, desc := range l.pictures(path) {
		data, err := taglib.ReadImageOptions(l.path(path), i)
		assert.NoError(l.t, err)
		out = append(out, shown(desc.Type, desc.MIMEType, desc.Description,
			string(data)))
	}
	return out
}

func shown(kind, mime, desc, data string) string {
	return strings.Join([]string{kind, mime, desc, sum(data)}, ", ")
}

// only is how covers shows a file whose only picture is this cover.
func only(data string) []string {
	return []string{shown("Front Cover", "image/jpeg", "", data)}
}

// source is the real kind with one release, which has this image as its cover.
type source struct {
	music.Kind
	image string
	err   error
	asked *int
}

func (s source) Fetch(id string, _ fetch.Cache) (core.Entry, error) {
	entry := core.Entry{ID: id, Fields: core.Fields{
		"album": core.Text("Album"), "albumartist": core.Text("A")}}
	for i := 1; i <= 2; i++ {
		entry.Parts = append(entry.Parts, core.Part{
			Key: core.FileKey(fmt.Sprintf("1-0%d", i)), ID: fmt.Sprint(i),
			Fields: core.Fields{"title": core.Text(fmt.Sprintf("T%d", i)),
				"disc": core.Int(1), "number": core.Int(i)}})
	}
	return entry, nil
}

func (s source) Supply(string) (*core.Supply, error) {
	*s.asked++
	if s.err != nil || s.image == "" {
		return nil, s.err
	}
	return &core.Supply{From: "the archive", Content: []byte(s.image)}, nil
}

const release = "musicbrainz:11111111-2222-3333-4444-555555555555"

// rip is a library beside a rip of two FLACs, which becomes the item.
func rip(t *testing.T) library {
	t.Helper()
	l := newLibrary(t)
	l.write("../rip/1.flac", tagged(t, 1))
	l.write("../rip/2.flac", tagged(t, 2))
	return l
}

// tagged is a FLAC with what the item's file of this number has to hold.
func tagged(t *testing.T, number int) string {
	t.Helper()
	return once(t, fmt.Sprintf("tagged-%d.flac", number), func(path string) {
		assert.NoError(t, os.WriteFile(path, []byte(flac(t, number)), 0o600))
		name(t, path, number)
	})
}

// name gives a file the tags that put it in the item.
func name(t *testing.T, path string, number int) {
	t.Helper()
	assert.NoError(t, taglib.WriteTags(path, map[string][]string{
		"ALBUM": {"Album"}, "ALBUMARTIST": {"A"},
		"TITLE":       {fmt.Sprintf("T%d", number)},
		"TRACKNUMBER": {fmt.Sprint(number)},
	}, taglib.Clear))
}

// choice is how to import: with a cover of the user's, and the source's
// metadata instead of the tags.
type choice struct {
	cover  string
	source bool
}

// result is what an import showed.
type result struct{ review, warnings string }

func (l library) tryImport(c choice) (result, error) {
	l.t.Helper()
	opened := l.open()
	var chosen *core.Offer
	var err error
	if c.cover != "" {
		chosen, err = opened.ReadChoice(
			l.kind.(core.Chooser), l.path(c.cover), false)
		if err != nil {
			return result{}, err
		}
	}
	input, err := opened.ReadInput(l.path("../rip"))
	if err != nil {
		return result{}, err
	}
	input.Choose(chosen)
	var draft *core.Draft
	if c.source {
		entry, fetchErr := l.kind.(core.Source).Fetch(release, fetch.Cache{})
		assert.NoError(l.t, fetchErr)
		draft, err = opened.Match(input, entry)
	} else {
		draft, err = opened.Unmatched(input)
	}
	if err != nil {
		return result{}, err
	}
	plan, err := draft.Plan()
	if err != nil {
		return result{}, err
	}
	out := result{core.Render(l.kind.Schema(), plan.Target, plan.Changes,
		plan.Unused, true), strings.Join(plan.Warnings, "\n")}
	for _, transform := range plan.Transforms {
		out.review += fmt.Sprintf(
			"%d will be %s\n", len(transform.Files), transform.Description)
	}
	_, err = plan.Run()
	return out, err
}

// imports imports the rip, which stays as it is, and leaves nothing to fix.
func (l library) imports(c choice) result {
	l.t.Helper()
	before := l.files("../rip")
	out, err := l.tryImport(c)
	assert.NoError(l.t, err)
	assertSame(l.t, before, l.files("../rip"))
	l.assertSettled()
	return out
}

// refusesImport checks that the rip can't be imported, and that nothing
// changes.
func (l library) refusesImport(c choice, problem string) {
	l.t.Helper()
	before := l.files("..")
	_, err := l.tryImport(c)
	assert.Error(l.t, err)
	assert.Contains(l.t, err.Error(), problem)
	assertSame(l.t, before, l.files(".."))
}

// images are the files of the item that aren't media or Jeeves's.
func (l library) images() map[string]string {
	l.t.Helper()
	out := l.files(item)
	maps.DeleteFunc(out, func(name, _ string) bool {
		return strings.HasPrefix(name, ".jeeves/") ||
			slices.Contains([]string{".flac", ".mp3"}, filepath.Ext(name))
	})
	return out
}

func skipRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Skip("root can read anything")
	}
}

var errOutage = errors.New("the archive is down")
