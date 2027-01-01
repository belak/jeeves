package books

import (
	"archive/zip"
	"cmp"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

const (
	container = `<container version="1.0" ` +
		`xmlns="urn:oasis:names:tc:opendocument:xmlns:container"><rootfiles>` +
		`<rootfile full-path="OEBPS/book.opf" ` +
		`media-type="application/oebps-package+xml"/>` +
		`</rootfiles></container>`
	dcAttrs = ` xmlns:dc="http://purl.org/dc/elements/1.1/"` +
		` xmlns:opf="http://www.idpf.org/2007/opf"`
)

// contents describes an EPUB. What is left out gets a default.
type contents struct {
	metadata string
	manifest string // items besides the chapters
	// chapters are the bodies, in reading order. pages are whole documents
	// instead.
	chapters, pages []string
	files           [][2]string // other entries, by name
	document        string      // replaces the whole package document
	version         string      // of EPUB, which is 3.0 by default
	spine           string      // attributes of the spine
	method          uint16
}

// epub writes a book.
func epub(t *testing.T, c contents) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "book.epub")
	write(t, path, c)
	return path
}

func write(t *testing.T, path string, c contents) {
	t.Helper()
	pages := c.pages
	for _, body := range c.chapters {
		pages = append(pages, `<html><head><title>Ignored</title></head><body>`+
			body+`</body></html>`)
	}
	var items, spine strings.Builder
	entries := [][2]string{{"META-INF/container.xml", container}}
	for i, page := range pages {
		name := "chapter " + string(rune('a'+i))
		items.WriteString(`<item id="` + name[8:] + `" href="text/` +
			strings.ReplaceAll(name, " ", "%20") +
			`.xhtml" media-type="application/xhtml+xml"/>`)
		spine.WriteString(`<itemref idref="` + name[8:] + `"/>`)
		entries = append(entries, [2]string{"OEBPS/text/" + name + ".xhtml", page})
	}
	document := cmp.Or(c.document, `<package version="`+
		cmp.Or(c.version, "3.0")+`" xmlns="http://www.idpf.org/2007/opf" unique-identifier="uid"`+
		dcAttrs+`><metadata>`+c.metadata+`</metadata><manifest>`+items.String()+
		c.manifest+`</manifest><spine`+c.spine+`>`+spine.String()+`</spine></package>`)
	entries = append(entries, [2]string{"OEBPS/book.opf", document})

	assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	file, err := os.Create(path)
	assert.NoError(t, err)
	archive := zip.NewWriter(file)
	for _, entry := range append(entries, c.files...) {
		w, err := archive.CreateHeader(
			&zip.FileHeader{Name: entry[0], Method: c.method})
		assert.NoError(t, err)
		_, err = w.Write([]byte(entry[1]))
		assert.NoError(t, err)
	}
	assert.NoError(t, archive.Close())
	assert.NoError(t, file.Close())
}

func read(t *testing.T, c contents) core.FileData {
	t.Helper()
	data, err := Kind{}.Read(epub(t, c))
	assert.NoError(t, err)
	return data
}

func declared(encoding, version, title string) contents {
	return contents{document: `<?xml version="` + version + `" encoding="` +
		encoding + `"?>` + "<package><metadata><title>" + title +
		"</title></metadata></package>"}
}

func TestDeclaredEncodings(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ encoding, title, want string }{
		{"us-ascii", "Emma", "Emma"},
		{"US-ASCII", "Emma", "Emma"},
		{"iso-8859-1", "Les Mis\xe9rables", "Les Mis\u00e9rables"},
		{"UTF-8", "Les Mis\u00e9rables", "Les Mis\u00e9rables"},
	} {
		got := read(t, declared(c.encoding, "1.0", c.title))
		assert.Equal[core.Value](t, core.Text(c.want), got.Fields["title"],
			"%s", c.encoding)
	}
}

func TestBrokenBooksAreErrors(t *testing.T) {
	t.Parallel()
	for want, c := range map[string]contents{
		`unknown encoding: "klingon"`: declared("klingon", "1.0", "Emma"),
		"1.1":                         declared("us-ascii", "1.1", "Emma"),
		"no package":                  {document: "<html/>"},
		"too large": {document: "<package>" +
			strings.Repeat(" ", maxXMLBytes) + "</package>"},
	} {
		_, err := Kind{}.Read(epub(t, c))
		assert.Error(t, err, "%s", want)
		assert.Contains(t, err.Error(), "OEBPS/book.opf: ")
		assert.Contains(t, err.Error(), want)
	}
}
