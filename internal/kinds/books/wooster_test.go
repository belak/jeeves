package books

// A stand-in for wooster, which is the test program itself under its name. It
// knows no more markup than the books of these tests have.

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
)

// faultVariable says what the stand-in does wrong.
const faultVariable = "WOOSTER_FAULT"

func TestMain(m *testing.M) {
	var err error
	switch filepath.Base(os.Args[0]) {
	case wooster:
		err = fakeWooster(os.Args[1:])
	case kepubify:
		err = fakeKepubify(os.Args[1:])
	default:
		os.Exit(runTests(m))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// runTests keeps the tests away from the user's cache and programs, also those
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
	realWooster, _ = exec.LookPath(wooster)
	self, err := os.Executable()
	for _, name := range []string{kepubify, wooster} {
		if err == nil {
			err = os.Symlink(self, filepath.Join(cache, name))
		}
	}
	if err == nil {
		err = os.Setenv("PATH", cache+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	if err != nil {
		panic(err)
	}
	return m.Run()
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

var koboMarkup = regexp.MustCompile(`<div id="book-(?:columns|inner)">|` +
	`<span class="koboSpan"[^>]*>|</span>|</div></div>|` +
	`<!-- kobo-style --><script [^>]*>|<style [^>]*>[^<]*</style>|` +
	`<item id="js" [^>]*>`)

// fakeWooster finds Kobo's markup, EPUB 2, and a leftover license.
func fakeWooster(args []string) error {
	mode := os.Getenv(faultVariable)
	if mode == "failing" {
		return fmt.Errorf("wooster: %s: oh no\nwooster: %[1]s: and more",
			args[len(args)-1])
	}
	if len(args) == 2 && args[0] == "--check" {
		found := map[string]bool{}
		err := rework(args[1], os.DevNull, func(name, text string) string {
			found["kepub: markup"] = found["kepub: markup"] ||
				koboMarkup.MatchString(text)
			found["epub2"] = found["epub2"] || strings.Contains(text, `version="2.0"`)
			found["rights: not needed"] = found["rights: not needed"] ||
				name == "rights.xml"
			return text
		}, nil)
		if err != nil || mode == "blind" {
			return err
		}
		clean := true
		for _, finding := range []string{
			"rights: not needed", "kepub: markup", "epub2"} {
			if found[finding] {
				clean = false
				fmt.Println(finding)
			}
		}
		if !clean {
			os.Exit(1)
		}
		return nil
	}
	if len(args) != 3 || args[1] != "-o" {
		return fmt.Errorf("unexpected: %q", args)
	}
	return rework(args[0], args[2], func(name, text string) string {
		switch {
		case mode == "idle":
			return text
		case name == "rights.xml", strings.HasSuffix(name, "kobo.js"):
			return ""
		}
		if mode != "markup" {
			text = koboMarkup.ReplaceAllString(text, "")
		}
		if mode != "version" {
			text = strings.Replace(text, `version="2.0"`, `version="3.0"`, 1)
		}
		return text
	}, nil)
}
