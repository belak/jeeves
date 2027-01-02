package books

// A stand-in for calibre, which is the test program itself under the names of
// calibre's. It knows no more markup than the books of these tests have.

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// faultVariable says what the stand-in does wrong.
const faultVariable = "CALIBRE_FAULT"

func TestMain(m *testing.M) {
	var err error
	switch filepath.Base(os.Args[0]) {
	case "calibre-debug":
		err = fakeUnkepubify(os.Args[1:])
	case "ebook-polish":
		err = fakeUpgrade(os.Args[1:])
	case kepubify:
		err = fakeKepubify(os.Args[1:])
	default:
		os.Exit(runTests(m))
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "Traceback:\n  somewhere\n%v\n", err)
		os.Exit(1)
	}
}

// runTests keeps the tests away from the user's cache and kepubify, also those
// that run at the same time, and so can't set this themselves.
func runTests(m *testing.M) int {
	cache, err := os.MkdirTemp("", "jeeves-books")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(cache) }()
	if err := os.Setenv("XDG_CACHE_HOME", cache); err != nil {
		panic(err)
	}
	realKepubify, _ = exec.LookPath(kepubify)
	self, err := os.Executable()
	if err == nil {
		err = os.Symlink(self, filepath.Join(cache, kepubify))
	}
	if err == nil {
		err = os.Setenv("PATH", cache+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if err != nil {
		panic(err)
	}
	return m.Run()
}

// fakeCalibre puts the stand-in first on the PATH.
func fakeCalibre(t *testing.T, fault string) {
	t.Helper()
	self, err := os.Executable()
	assert.NoError(t, err)
	folder := t.TempDir()
	for _, name := range []string{"calibre-debug", "ebook-polish"} {
		assert.NoError(t, os.Symlink(self, filepath.Join(folder, name)))
	}
	t.Setenv("PATH", folder)
	t.Setenv(faultVariable, fault)
}

// rework copies a book with each file changed. An empty result leaves it out.
func rework(
	from, to string, change func(name, text string) string, more [][2]string,
) error {
	in, err := zip.OpenReader(from)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	file, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	out := zip.NewWriter(file)
	for _, entry := range in.File {
		r, err := entry.Open()
		if err != nil {
			return err
		}
		text, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if changed := change(entry.Name, string(text)); changed != "" {
			more = append(more, [2]string{entry.Name, changed})
		}
	}
	for _, entry := range more {
		w, err := out.Create(entry[0])
		if err != nil {
			return err
		}
		if _, err := io.WriteString(w, entry[1]); err != nil {
			return err
		}
	}
	return errors.Join(out.Close(), file.Close())
}

// fault applies what goes wrong in a chapter with either program.
func fault(name, text string) string {
	if !strings.Contains(name, "/text/") {
		return text
	}
	switch os.Getenv(faultVariable) {
	case "text":
		return strings.Replace(text, "chapter", "chaptre", 1)
	case "links":
		return strings.Replace(text, `href="chapter%20b.xhtml#end"`, `href="#x"`, 1)
	case "targets":
		return strings.Replace(text, `id="end"`, ``, 1)
	}
	return text
}

var koboMarkup = regexp.MustCompile(`<div id="book-(?:columns|inner)">|` +
	`<span class="koboSpan"[^>]*>|</span>|</div></div>|` +
	`<!-- kobo-style --><script [^>]*>|<style [^>]*>[^<]*</style>|` +
	`<item id="js" [^>]*>`)

func fakeUnkepubify(args []string) error {
	if len(args) != 2 || args[0] != "--un-kepubify" ||
		!strings.HasSuffix(args[1], ".kepub.epub") ||
		os.Getenv("CALIBRE_CONFIG_DIRECTORY") == "" {
		return fmt.Errorf("unexpected: %q", args)
	}
	mode := os.Getenv(faultVariable)
	switch mode {
	case "failing":
		return errors.New("ValueError: oh no")
	case "idle":
		return nil
	}
	to := strings.TrimSuffix(args[1], ".kepub.epub") + ".epub"
	return rework(args[1], to, func(name, text string) string {
		if strings.HasSuffix(name, "kobo.js") {
			return ""
		}
		if mode == "markup" && strings.HasSuffix(name, "chapter b.xhtml") {
			return text
		}
		return fault(name, koboMarkup.ReplaceAllString(text, ""))
	}, nil)
}

func fakeUpgrade(args []string) error {
	if len(args) != 3 || args[0] != "--upgrade-book" ||
		os.Getenv("CALIBRE_CONFIG_DIRECTORY") == "" {
		return fmt.Errorf("unexpected: %q", args)
	}
	const nav = `<html xmlns:epub="http://www.idpf.org/2007/ops"><body>` +
		`<nav epub:type="toc"><ol><li><a href="text/chapter%20a.xhtml">A</a></li>` +
		`</ol></nav></body></html>`
	return rework(args[1], args[2], func(name, text string) string {
		if strings.HasSuffix(name, ".ncx") {
			return ""
		}
		if !strings.HasSuffix(name, ".opf") {
			return fault(name, text)
		}
		if os.Getenv(faultVariable) != "version" {
			text = strings.Replace(text, `version="2.0"`, `version="3.0"`, 1)
		}
		text = strings.ReplaceAll(text, "urn:uuid:", "uuid:")
		text = strings.Replace(text, ` toc="ncx"`, "", 1)
		text = regexp.MustCompile(`<item id="ncx"[^>]*>`).ReplaceAllString(text, "")
		return strings.Replace(text, "</manifest>", `<item id="nav" `+
			`href="nav.xhtml" media-type="application/xhtml+xml" `+
			`properties="nav"/></manifest>`, 1)
	}, [][2]string{{"OEBPS/nav.xhtml", nav}})
}
