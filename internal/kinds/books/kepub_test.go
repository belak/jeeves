package books

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

// realKepubify is where the real one is, or "". The tests find a stand-in on
// the PATH.
var realKepubify string

// kepubifyFault says what the stand-in does wrong.
const kepubifyFault = "KEPUBIFY_FAULT"

// fakeKepubify adds what the real one does, in a simpler way.
func fakeKepubify(args []string) error {
	if len(args) != 3 || args[0] != "-o" ||
		!strings.HasSuffix(args[1], ".kepub.epub") {
		return fmt.Errorf("unexpected: %q", args)
	}
	mode := os.Getenv(kepubifyFault)
	switch mode {
	case "failing":
		return errors.New("oh no")
	case "idle":
		return nil
	case "garbage":
		return os.WriteFile(args[1], []byte("garbage"), 0o600)
	}
	return rework(args[2], args[1], func(name, text string) string {
		if !strings.HasSuffix(name, ".xhtml") {
			return text
		}
		switch mode {
		case "text":
			text = strings.Replace(text, "text", "test", 1)
		case "markup":
			return text
		}
		n := 0
		text = regexp.MustCompile(`>[^<]+<`).ReplaceAllStringFunc(
			text[strings.Index(text, "<body>"):], func(text string) string {
				n++
				return fmt.Sprintf(`><span class="koboSpan" id="kobo.%d.1">%s</span><`,
					n, text[1:len(text)-1])
			})
		return `<html><head><title>T</title></head>` + strings.NewReplacer(
			"<body>", `<body><div id="book-columns"><div id="book-inner">`,
			"</body>", "</div></div></body>").Replace(text)
	}, nil)
}

func convertWith(t *testing.T, program string, c contents) (*book, error) {
	t.Helper()
	folder := t.TempDir()
	assert.NoError(t, os.Symlink(program, filepath.Join(folder, kepubify)))
	t.Setenv("PATH", folder)
	target, err := Kind{}.Syncing("kepub", nil)
	assert.NoError(t, err)
	assert.NoError(t, target.Conversion.Ready())
	from, to := epub(t, c), filepath.Join(t.TempDir(), "0.epub")
	_, err = target.Conversion.Check(from)
	assert.NoError(t, err)
	before, err := os.ReadFile(from)
	assert.NoError(t, err)
	err = target.Conversion.Convert(from, to)
	now, readErr := os.ReadFile(from)
	assert.NoError(t, readErr)
	assert.Equal(t, before, now, "the original changed")
	left, readErr := os.ReadDir(filepath.Dir(to))
	assert.NoError(t, readErr)
	if err != nil {
		for _, entry := range left {
			assert.Equal(t, "0.epub", entry.Name())
		}
		return nil, err
	}
	assert.Equal(t, 1, len(left), "only the book is left")
	info, err := os.Stat(to)
	assert.NoError(t, err)
	assert.Equal(t, 0o044, info.Mode()&0o044, "others can read it")
	made, err := openEPUB(to)
	assert.NoError(t, err)
	t.Cleanup(made.close)
	return made, nil
}

// The books that real ones are like: what kepubify tidies up is no error.
func TestConvertingWithTheRealKepubify(t *testing.T) {
	if realKepubify == "" {
		t.Skip("kepubify isn't installed")
	}
	untidy := plainBook("3.0")
	untidy.pages[0] = strings.NewReplacer("The first", "Lost \ufffd: the first",
		"chapter%20b", "Chapter%20B").Replace(untidy.pages[0])
	images := contents{metadata: uid, chapters: []string{`<img src="../a.png"/>`},
		manifest: `<item id="i" href="a.png" media-type="image/png"/>`,
		files:    [][2]string{{"OEBPS/a.png", "an image"}}}
	for name, c := range map[string]contents{
		"a book": plainBook("3.0"), "an untidy book": untidy,
		"a short book": {metadata: uid, chapters: []string{"Short."}},
		"a comic":      images,
	} {
		t.Run(name, func(t *testing.T) {
			made, err := convertWith(t, realKepubify, c)
			assert.NoError(t, err)
			assert.True(t, made.isKEPUB())
			// Its metadata can still be written.
			fields := full()
			path := filepath.Join(t.TempDir(), "written.epub")
			var copied bytes.Buffer
			assert.NoError(t, made.copyWith(&copied, nil))
			assert.NoError(t, os.WriteFile(path, copied.Bytes(), 0o600))
			hash, err := made.hash()
			assert.NoError(t, err)
			assert.NoError(t, Kind{}.Write(path, fields, nil, nil))
			data, err := Kind{}.Read(path)
			assert.NoError(t, err)
			assert.Equal(t, fields, data.Fields)
			assert.Equal(t, made.fingerprint(), data.Fingerprint)
			after, err := Kind{}.Hash(path)
			assert.NoError(t, err)
			assert.Equal(t, hash, after)
		})
	}
}

func TestAKepubifyThatDoesNotWork(t *testing.T) {
	self, err := os.Executable()
	assert.NoError(t, err)
	for fault, want := range map[string]string{
		"failing": "kepubify failed: exit status 1: oh no",
		"idle":    "kepubify made nothing",
		"garbage": "what kepubify made can't be read: zip: not a valid zip file",
		"markup":  "kepubify didn't add Kobo's markup",
		"text":    "kepubify changed the text of OEBPS/text/chapter a.xhtml",
	} {
		t.Run(fault, func(t *testing.T) {
			t.Setenv(kepubifyFault, fault)
			_, err := convertWith(t, self, novel("Mort", "", ""))
			assert.Error(t, err)
			assert.Equal(t, want, err.Error())
		})
	}
}

// Nothing of a book that can't be converted gets to the device, and its copy
// from before stays.
func TestAFailedConversionChangesNothing(t *testing.T) {
	r := newReader(t, "kepub", false)
	before := held(t, r.device)
	r.adds(discworldItem, novel("Eric", "Discworld", "9"))
	t.Setenv(kepubifyFault, "failing")
	_, err := r.try()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "09 - Eric.epub: kepubify failed")
	assert.Equal(t, before, held(t, r.device))
	t.Setenv(kepubifyFault, "")
	r.sync()
	assert.Equal(t, "", r.sync())
}

func TestWithoutKepubify(t *testing.T) {
	r := newReader(t, "kepub", false)
	ready := func() error {
		t.Helper()
		kinds := map[string]core.Kind{"books": Kind{}}
		library, err := core.Open(r.device, kinds)
		assert.NoError(t, err)
		plan, err := library.PlanSync("", kinds)
		assert.NoError(t, err)
		defer plan.Close()
		return plan.Ready()
	}
	self, err := os.Executable()
	assert.NoError(t, err)
	folder := t.TempDir()
	assert.NoError(t, os.Symlink(self, filepath.Join(folder, wooster)))
	t.Setenv("PATH", folder)
	// It is only needed for a book that is converted.
	r.edits(discworldItem, "title = 'Mort'", "title = 'Mort!'")
	assert.NoError(t, ready())
	r.adds(discworldItem, novel("Eric", "Discworld", "9"))
	err = ready()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "converting needs kepubify")
	assert.True(t, errors.Is(err, exec.ErrNotFound))
}

func TestWhatASyncedLibraryOfBooksCanSay(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		convert  string
		settings map[string]any
		want     string
	}{
		{"mobi", nil, "convert must be: kepub"},
		{"kepub", map[string]any{"cover_size": 5}, "[sync] unknown key: cover_size"},
	} {
		_, err := Kind{}.Syncing(c.convert, c.settings)
		assert.Error(t, err)
		assert.Equal(t, c.want, err.Error())
	}
}

// An EPUB 2 is refused before the review.
func TestAnEPUB2IsNotConverted(t *testing.T) {
	t.Parallel()
	target, err := Kind{}.Syncing("kepub", nil)
	assert.NoError(t, err)
	_, err = target.Conversion.Check(epub(t, plainBook("2.0")))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "only EPUB 3 can be converted")
}

// asKEPUB is a name or review of plain copies for a library of KEPUBs, which
// were converted or copied from another one.
func asKEPUB(text string, converted bool) string {
	text = strings.ReplaceAll(text, ".epub", ".kepub.epub")
	if !converted {
		return text
	}
	text = regexp.MustCompile(`copy (\d+ files?)`).
		ReplaceAllString(text, "convert $1 to kepub")
	return strings.ReplaceAll(text, ": copy\n", ": convert\n")
}
