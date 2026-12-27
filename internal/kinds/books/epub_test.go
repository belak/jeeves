package books

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func parse(t *testing.T, metadata string) book {
	t.Helper()
	elements, err := parseElements(
		[]byte("<package><metadata>" + metadata + "</metadata></package>"))
	assert.NoError(t, err)
	return fromElements(elements)
}

func TestEPUB2WithCalibreSeries(t *testing.T) {
	got := parse(t, `<dc:title>Pride &amp; Prejudice &#x2013; A
	     Novel</dc:title>
	   <dc:creator opf:role="aut">Jane Austen</dc:creator>
	   <dc:creator opf:role="ill">Hugh Thomson</dc:creator>
	   <dc:date>1813-01-28T00:00:00+00:00</dc:date>
	   <meta name="calibre:series" content="Classics &amp; Co"/>
	   <meta name="calibre:series_index" content="2.0"/>`)
	assert.Equal(t, book{
		title:       "Pride & Prejudice \u2013 A Novel",
		authors:     []string{"Jane Austen"},
		date:        "1813-01-28",
		series:      "Classics & Co",
		seriesIndex: "2.0",
	}, got)
}

func TestEPUB3WithRefinements(t *testing.T) {
	got := parse(t, `<dc:title>Good Omens</dc:title>
	   <dc:creator id="a">Terry Pratchett</dc:creator>
	   <dc:creator id="b">Neil Gaiman</dc:creator>
	   <dc:creator id="c">Someone Else</dc:creator>
	   <meta refines="#a" property="role">aut</meta>
	   <meta refines="#c" property="role">trl</meta>
	   <meta property="belongs-to-collection" id="s">Omens</meta>
	   <meta refines="#s" property="group-position">1</meta>`)
	assert.Equal(t, book{
		title:       "Good Omens",
		authors:     []string{"Terry Pratchett", "Neil Gaiman"},
		series:      "Omens",
		seriesIndex: "1",
	}, got)
}

// epub writes an archive holding a package document.
func epub(t *testing.T, document string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "book.epub")
	file, err := os.Create(path)
	assert.NoError(t, err)
	archive := zip.NewWriter(file)
	for _, entry := range [][2]string{
		{"META-INF/container.xml",
			`<container><rootfile full-path="book.opf"/></container>`},
		{"book.opf", document},
	} {
		w, err := archive.Create(entry[0])
		assert.NoError(t, err)
		_, err = w.Write([]byte(entry[1]))
		assert.NoError(t, err)
	}
	assert.NoError(t, archive.Close())
	assert.NoError(t, file.Close())
	return path
}

func declared(encoding, version, title string) string {
	return `<?xml version="` + version + `" encoding="` + encoding + `"?>` +
		"<package><metadata><title>" + title + "</title></metadata></package>"
}

func TestDeclaredEncodings(t *testing.T) {
	for _, c := range []struct{ encoding, title, want string }{
		{"us-ascii", "Emma", "Emma"},
		{"US-ASCII", "Emma", "Emma"},
		{"iso-8859-1", "Les Mis\xe9rables", "Les Mis\u00e9rables"},
		{"UTF-8", "Les Mis\u00e9rables", "Les Mis\u00e9rables"},
	} {
		got, err := readEPUB(epub(t, declared(c.encoding, "1.0", c.title)))
		assert.NoError(t, err, "%s", c.encoding)
		assert.Equal(t, c.want, got.title, "%s", c.encoding)
	}
}

func TestUnknownEncodingsAndXML11AreErrors(t *testing.T) {
	_, err := readEPUB(epub(t, declared("klingon", "1.0", "Emma")))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), `unknown encoding: "klingon"`)

	_, err = readEPUB(epub(t, declared("us-ascii", "1.1", "Emma")))
	assert.Error(t, err)
}

func TestAnEntryThatIsTooLargeIsAnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "big.epub")
	file, err := os.Create(path)
	assert.NoError(t, err)
	archive := zip.NewWriter(file)
	w, err := archive.Create("META-INF/container.xml")
	assert.NoError(t, err)
	_, err = w.Write([]byte("<a>" + strings.Repeat(" ", maxXMLBytes) + "</a>"))
	assert.NoError(t, err)
	assert.NoError(t, archive.Close())
	assert.NoError(t, file.Close())

	_, err = readEPUB(path)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "too large")
}
