//go:build testhooks

package e2e

// Books from a fake Hardcover. The tests in internal/kinds/books have the cases.

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// epub writes a book with this title and ISBN.
func (l library) epub(path, title, isbn string) {
	l.t.Helper()
	l.write(path, "")
	file, err := os.Create(l.path(path))
	assert.NoError(l.t, err)
	out := zip.NewWriter(file)
	for _, entry := range [][2]string{
		{"mimetype", "application/epub+zip"},
		{"META-INF/container.xml", `<container version="1.0" ` +
			`xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles>` +
			`<rootfile full-path="book.opf" ` +
			`media-type="application/oebps-package+xml"/></rootfiles></container>`},
		{"book.opf", `<package xmlns="http://www.idpf.org/2007/opf" ` +
			`version="3.0" unique-identifier="uid"><metadata ` +
			`xmlns:dc="http://purl.org/dc/elements/1.1/">` +
			`<dc:identifier id="uid">x</dc:identifier><dc:title>` + title +
			`</dc:title><dc:language>en</dc:language><dc:source>urn:isbn:` + isbn +
			`</dc:source><meta property="dcterms:modified">2020-01-01T00:00:00Z` +
			`</meta></metadata><manifest><item id="a" href="a.xhtml" ` +
			`media-type="application/xhtml+xml"/></manifest><spine>` +
			`<itemref idref="a"/></spine></package>`},
		{"a.xhtml", `<html xmlns="http://www.w3.org/1999/xhtml"><head><title>` +
			`A</title></head><body><p>` + title + `</p></body></html>`},
	} {
		method := zip.Deflate
		if entry[0] == "mimetype" {
			method = zip.Store
		}
		w, err := out.CreateHeader(&zip.FileHeader{Name: entry[0], Method: method})
		assert.NoError(l.t, err)
		_, err = w.Write([]byte(entry[1]))
		assert.NoError(l.t, err)
	}
	assert.NoError(l.t, out.Close())
	assert.NoError(l.t, file.Close())
}

const hardcoverToken = "very-secret"

// hardcover answers with a series of two books, as the environment of a command
// that uses it. asked counts the questions, and limited ends the day.
func hardcover(t *testing.T) (env []string, asked *atomic.Int32, limited *atomic.Bool) {
	t.Helper()
	asked, limited = &atomic.Int32{}, &atomic.Bool{}
	const series = `{"id": 1, "name": "Discworld", "canonical_id": null,
		"author": {"name": "Terry Pratchett"}}`
	book := func(id int, title string) string {
		return fmt.Sprintf(`{"id": %d, "title": %q, "release_date": "1987-11-12",
			"contributions": [{"contribution": null,
				"author": {"name": "Terry Pratchett"}}],
			"featured_book_series": {"position": %d, "series": %s}}`,
			id, title, id, series)
	}
	place := func(id int, title string) string {
		return fmt.Sprintf(`{"position": %d, "series": %s, "book": %s}`,
			id, series, book(id, title))
	}
	path := fmt.Sprintf("/server-%d", servers.Add(1))
	server := httptest.NewServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			asked.Add(1)
			if r.Header.Get("Authorization") != "Bearer "+hardcoverToken ||
				r.URL.Path != path+"/graphql" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if limited.Load() {
				w.Header().Set("Retry-After", "51234")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			var question struct{ Query string }
			if json.NewDecoder(r.Body).Decode(&question) != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			answer := ""
			switch {
			case strings.Contains(question.Query, "BooksInSeries"):
				answer = `"book_series": [` + place(4, "Mort") + "," +
					place(5, "Sourcery") + `]`
			case strings.Contains(question.Query, "BooksOfISBNs"):
				answer = `"editions": [{"isbn_13": "9780393339819",
					"book": {"id": 5}}]`
			case strings.Contains(question.Query, "FindBooks"):
				answer = `"books": [` + book(5, "Sourcery") + `]`
			}
			_, _ = io.WriteString(w, `{"data": {`+answer+`}}`)
		}))
	t.Cleanup(server.Close)
	return []string{"JEEVES_HARDCOVER_URL=" + server.URL + path,
		"HARDCOVER_TOKEN=" + hardcoverToken}, asked, limited
}

func TestABookFromHardcover(t *testing.T) {
	t.Parallel()
	l := library{t: t, root: t.TempDir()}
	assert.Equal(t, 0, l.jeeves("init", "books").code)
	l.epub("../input/x.epub", "Sourcery: A Novel", "978-0-393-33981-9")
	env, asked, limited := hardcover(t)
	s := newServer(t)

	out := s.typedEnv(l, env, "1\ny\n", "import", "../input")
	assert.Contains(t, out, "1. Discworld | Terry Pratchett | series with Sourcery")
	assert.Contains(t, out, "1 of 2 books")
	assert.Contains(t, out, "imported Terry Pratchett/Discworld")
	l.read("Terry Pratchett/Discworld/05 - Sourcery.epub")
	assert.Equal(t, int32(3), asked.Load())
	assert.Equal(t, "1 item\n", l.jeeves("status").stdout)

	got, err := l.jeevesEnv(env, "update", "--yes")
	assert.NoError(t, err)
	assert.Contains(t, got, "no changes")

	// The token is nowhere that was written or printed.
	assert.NotContains(t, out+got, hardcoverToken)
	for _, dir := range []string{l.root,
		filepath.Join(os.Getenv("XDG_CACHE_HOME"), "jeeves/responses/hardcover")} {
		for path, content := range snapshot(t, dir) {
			assert.NotContains(t, content, hardcoverToken, "%s", path)
		}
	}

	limited.Store(true)
	got, err = l.jeevesEnv(env, "update", "--yes")
	assert.Error(t, err)
	assert.Contains(t, got, "error: can't read from Hardcover: its limit for "+
		"the day is reached, which leaves 1 item unchecked\n")

	for token, want := range map[string]string{
		"":      "HARDCOVER_TOKEN isn't set. You can make a token at https://",
		"wrong": "it doesn't accept the token in HARDCOVER_TOKEN",
	} {
		got, err = l.jeevesEnv([]string{env[0], "HARDCOVER_TOKEN=" + token},
			"update", "--yes")
		assert.Error(t, err)
		assert.Contains(t, got, "can't read from Hardcover: "+want)
	}
}

func TestAddingBooksToASeries(t *testing.T) {
	t.Parallel()
	l := library{t: t, root: t.TempDir()}
	assert.Equal(t, 0, l.jeeves("init", "books").code)
	l.epub("../first/x.epub", "Sourcery", "978-0-393-33981-9")
	l.epub("../second/x.epub", "Mort", "")
	l.epub("../third/x.epub", "Fan Fiction", "")
	env, asked, _ := hardcover(t)
	const item = "Terry Pratchett/Discworld"
	_, err := l.jeevesEnv(env, "import", "--yes",
		"--metadata", "hardcover:series/1", "../first")
	assert.NoError(t, err)

	// The item says which series it is, so nobody has to.
	got, err := l.jeevesEnv(env, "import", "--yes", "--to", item, "../second")
	assert.NoError(t, err, "%s", got)
	assert.Contains(t, got, "adding to an item that exists\n")
	assert.Contains(t, got, "added 1 file to "+item+"\n")
	l.read(item + "/04 - Mort.epub")

	// The fake server has no such book.
	got, err = l.jeevesEnv(env, "import", "--yes", "--to", item, "../third")
	assert.Error(t, err)
	assert.Contains(t, got, "files don't match hardcover:series/1")
	assert.Contains(t, got, "or use none with --keep-tags")
	before := asked.Load()
	got, err = l.jeevesEnv(nil,
		"import", "--yes", "--keep-tags", "--to", item, "../third")
	assert.NoError(t, err, "%s", got)
	l.read(item + "/Fan Fiction.epub")
	assert.Equal(t, before, asked.Load())
	assert.Equal(t, "1 item\n", l.jeeves("status").stdout)

	got, err = l.jeevesEnv(env, "import", "--to", item, "--metadata",
		"series/1", "../third")
	assert.Error(t, err)
	assert.Contains(t, got, "--to and --metadata can't be used together")
}
