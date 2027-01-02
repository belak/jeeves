package books

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

const (
	opfSpace = "http://www.idpf.org/2007/opf"
	fullUID  = `<dc:identifier id="uid">urn:uuid:045ed7a3</dc:identifier>` +
		`<meta refines="#uid" property="identifier-type">15</meta>`
	kept = fullUID + `<meta property="dcterms:modified">2018-09-18T11:38:00Z</meta>` +
		`<meta name="cover" content="c"/>` +
		`<meta property="rendition:layout">pre-paginated</meta>` +
		`<meta property="media:duration" refines="#title">0:01:00</meta>`
)

// full has every field that a file can hold.
func full() core.Fields {
	return core.Fields{
		"title":        core.Text("Good Omens & <More>"),
		"subtitle":     core.Text("The \"Nice\" Prophecies"),
		"author":       core.List{"Terry Pratchett", "Neil Gaiman"},
		"author_sort":  core.List{"Pratchett, Terry", "Gaiman, Neil"},
		"translator":   core.List{"Someone", "Someone Else"},
		"series":       core.Text("Omens"),
		"series_index": core.Text("2.5"),
		"isbn":         core.Text("9780393339819"),
		"date":         core.Text("1990-05"),
		"publisher":    core.Text("Gollancz"),
		"language":     core.Text("en-GB"),
		"description":  core.Text("One.\n\n\tTwo ]]> & three."),
		"id":           core.Text(id),
	}
}

func entries(t *testing.T, path string) (names []string, texts map[string]string) {
	t.Helper()
	archive, err := zip.OpenReader(path)
	assert.NoError(t, err)
	defer func() { _ = archive.Close() }()
	texts = map[string]string{}
	for _, file := range archive.File {
		r, err := file.Open()
		assert.NoError(t, err)
		data, err := io.ReadAll(r)
		assert.NoError(t, err)
		names = append(names, file.Name)
		texts[file.Name] = string(data)
	}
	return names, texts
}

// assertWritten writes these fields to a book, and returns its new package
// document after checking that nothing but the fields changed.
func assertWritten(t *testing.T, path string, fields core.Fields) string {
	t.Helper()
	before, err := Kind{}.Read(path)
	assert.NoError(t, err)
	hash, err := Kind{}.Hash(path)
	assert.NoError(t, err)
	names, texts := entries(t, path)

	assert.NoError(t, Kind{}.Check(path, fields))
	assert.NoError(t, Kind{}.Write(path, fields, nil, nil))

	after, err := Kind{}.Read(path)
	assert.NoError(t, err)
	assert.Equal(t, fields, after.Fields)
	assert.Zero(t, after.Extra)
	assert.Equal(t, before.Fingerprint, after.Fingerprint)
	again, err := Kind{}.Hash(path)
	assert.NoError(t, err)
	assert.Equal(t, hash, again)

	newNames, newTexts := entries(t, path)
	assert.Equal(t, names, newNames)
	document := newTexts["OEBPS/book.opf"]
	delete(texts, "OEBPS/book.opf")
	delete(newTexts, "OEBPS/book.opf")
	assert.Equal(t, texts, newTexts)
	return document
}

func TestWritingEveryField(t *testing.T) {
	t.Parallel()
	for name, metadata := range map[string]string{
		"a new book":      fullUID,
		"what is kept":    kept,
		"white space":     "\n    " + fullUID + "\n    <dc:title>T</dc:title>\n  ",
		"old wrappers":    `<dc-metadata><dc:title>T</dc:title>` + fullUID + `</dc-metadata>`,
		"comments, CDATA": `<!-- <dc:title> --><dc:title><![CDATA[</metadata>]]></dc:title>` + fullUID,
		"every field and more": fullUID + `<dc:title id="t">Old</dc:title>
			<meta refines="#t" property="title-type">main</meta>
			<meta refines="#t" property="alternate-script">Alt</meta>
			<dc:title>Another</dc:title><dc:creator opf:role="ill">I</dc:creator>
			<dc:creator>A</dc:creator><dc:rights>Mine</dc:rights><dc:date/>
			<dc:source>urn:isbn:9781984854278</dc:source>
			<dc:identifier>jeeves:other</dc:identifier>
			<dc:language>en</dc:language><dc:language>fr</dc:language>
			<meta property="belongs-to-collection" id="s">A Box</meta>
			<meta refines="#s" property="collection-type">set</meta>
			<meta name="calibre:series" content="Other"/>
			<link rel="record" href="record.xml"/>`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := epub(t, contents{metadata: metadata, method: zip.Deflate,
				chapters: []string{"Text"}})
			once := assertWritten(t, path, full())
			assert.Equal(t, once, assertWritten(t, path, full()), "it settles")
		})
	}
}

func TestWritingFewFields(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]core.Fields{
		"only a title":    {},
		"a series":        {"series": core.Text("S")},
		"an author":       {"author": core.List{"A", "A"}},
		"a sort name":     {"author": core.List{"A"}, "author_sort": core.List{"A"}},
		"an invalid ISBN": {"isbn": core.Text("isbn:x")},
		"an ISBN-10":      {"isbn": core.Text("0-8044-2957-X")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := epub(t, contents{metadata: kept, chapters: []string{"Text"}})
			assertWritten(t, path, full())
			change["title"] = core.Text("T")
			assertWritten(t, path, change)
		})
	}
}

func TestWritingOnlyTouchesTheMetadata(t *testing.T) {
	t.Parallel()
	const (
		head = "\ufeff<?xml version='1.0'?>\n<!-- a --><package version=\"3.0\"\n" +
			" unique-identifier='uid' xmlns='" + opfSpace + "'><metadata >"
		stays = `<dc:identifier xmlns:dc="http://purl.org/dc/elements/1.1/"` +
			` id='uid' >x&#x20;y</dc:identifier>`
		tail = "</metadata ><manifest  ><item id=\"title\" href='text/chapter%20a.xhtml'" +
			" media-type='application/xhtml+xml'/></manifest>" +
			"<spine><itemref idref='title'/></spine></package>\n<!-- z -->\n"
	)
	path := epub(t, contents{chapters: []string{"Text"},
		document: head + stays + "\n <title>T</title>" + tail})
	document := assertWritten(t, path, full())
	assert.True(t, strings.HasPrefix(document, head+stays+"\n"), "%s", document)
	assert.True(t, strings.HasSuffix(document, tail), "%s", document)
	assert.Equal(t, 1, strings.Count(document, `id="title"`), "an ID that is taken")
}

// Our reader doesn't look at namespaces, but others do.
func TestWrittenElementsHaveTheirNamespaces(t *testing.T) {
	t.Parallel()
	const body = `<X:metadata><X:meta property="dcterms:modified">2020</X:meta>` +
		`</X:metadata><X:manifest><X:item id="a" href="text/chapter%20a.xhtml"/>` +
		`</X:manifest><X:spine><X:itemref idref="a"/></X:spine></X:package>`
	for name, document := range map[string]string{
		"a default": `<package version="3.0" xmlns="` + opfSpace + `"` + dcAttrs +
			`>` + strings.ReplaceAll(body, "X:", ""),
		"a prefix": `<o:package version="3.0" xmlns:o="` + opfSpace + `">` +
			strings.ReplaceAll(body, "X:", "o:"),
		"dc for something else": `<package version="3.0" xmlns="` + opfSpace +
			`" xmlns:dc="urn:x">` + strings.ReplaceAll(body, "X:", ""),
	} {
		path := epub(t, contents{document: document, chapters: []string{"Text"}})
		decoder := xml.NewDecoder(strings.NewReader(
			assertWritten(t, path, full())))
		for {
			token, err := decoder.Token()
			if errors.Is(err, io.EOF) {
				break
			}
			assert.NoError(t, err)
			start, ok := token.(xml.StartElement)
			if !ok {
				continue
			}
			want := "http://purl.org/dc/elements/1.1/"
			if strings.Contains("package metadata meta manifest item spine itemref",
				start.Name.Local) {
				want = opfSpace
			}
			assert.Equal(t, want, start.Name.Space, "%s: %s", name, start.Name.Local)
		}
	}
}

func TestWritingABookInAnotherEncoding(t *testing.T) {
	t.Parallel()
	path := epub(t, contents{chapters: []string{"Text"}, document: `<?xml version="1.0" ` +
		`encoding="iso-8859-1" standalone="yes"?><package version="3.0" ` +
		`unique-identifier="u"><metadata><identifier id="u">` + "\xe9" +
		`</identifier></metadata><manifest><item id="a" ` +
		`href="text/chapter%20a.xhtml"/></manifest><spine><itemref idref="a"/>` +
		"</spine><x y=\"\xe9\"/></package>"})
	fields := full()
	fields["title"] = core.Text("Les Mis\u00e9rables \u2014 \u65e5\u672c")
	document := assertWritten(t, path, fields)
	assert.Contains(t, document, `encoding="UTF-8" standalone="yes"?>`)
	assert.Contains(t, document, `<identifier id="u">é</identifier>`)
}

// EPUB requires a language, so a book without one says that it isn't known.
func TestABookWithoutALanguage(t *testing.T) {
	t.Parallel()
	path := epub(t, contents{chapters: []string{"Text"},
		metadata: uid + `<dc:language>en</dc:language>`})
	document := assertWritten(t, path, core.Fields{"title": core.Text("T")})
	assert.Contains(t, document, `<dc:language>und</dc:language>`)
}

func TestWhatCannotBeWritten(t *testing.T) {
	t.Parallel()
	good := contents{metadata: uid, chapters: []string{"Text"}}
	document := func(version string) contents {
		return contents{document: `<package ` + version + `><metadata>` + uid +
			`</metadata></package>`}
	}
	for name, c := range map[string]struct {
		book   contents
		change core.Fields
		want   string
	}{
		"EPUB 2": {document(`version="2.0"`), nil,
			"is EPUB 2.0, and only EPUB 3 can be written: " +
				"import the book again to convert it"},
		"no version": {document(""), nil, "doesn't say which version of EPUB it is"},
		"no metadata": {contents{document: `<package version="3.0"><metadata/>` +
			`</package>`}, nil, "OEBPS/book.opf: has no metadata"},
		"too few sort names": {good, core.Fields{"author_sort": core.List{"A"}},
			"author_sort has to be as long as author: 1 and 2"},
		"sort names alone": {good, core.Fields{"author": nil},
			"author_sort has to be as long as author: 2 and 0"},
		"extra spaces": {good, core.Fields{"title": core.Text("A  B")},
			`title can't be "A  B" in an EPUB, which would hold "A B"`},
		"a space in a list": {good, core.Fields{"translator": core.List{"A\n", "B"}},
			`translator can't be ["A\n" "B"] in an EPUB, which would hold ["A" "B"]`},
		"a description that ends in a line break": {good,
			core.Fields{"description": core.Text("A\n")},
			`description can't be "A\n" in an EPUB, which would hold "A"`},
		"our word for no language": {good, core.Fields{"language": core.Text("und")},
			`language can't be "und" in an EPUB, which would hold nothing`},
		"a place in no series": {good, core.Fields{"series": nil},
			`series_index can't be "2.5" in an EPUB, which would hold nothing`},
		"a control character": {good, core.Fields{"publisher": core.Text("A\x01")},
			"publisher has a character that can't be written"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fields := full()
			for name, value := range c.change {
				fields[name] = value
				if value == nil {
					delete(fields, name)
				}
			}
			path := epub(t, c.book)
			before, err := os.ReadFile(path)
			assert.NoError(t, err)
			for _, err := range []error{Kind{}.Check(path, fields),
				Kind{}.Write(path, fields, nil, nil)} {
				assert.Error(t, err)
				assert.Equal(t, c.want, err.Error())
			}
			after, err := os.ReadFile(path)
			assert.NoError(t, err)
			assert.Equal(t, before, after)
		})
	}
}

// fix makes the changes that an item needs, and returns where it then is.
func fix(t *testing.T, library *core.Library, item string) string {
	t.Helper()
	plan, err := library.Plan(item)
	assert.NoError(t, err)
	item, err = library.Apply(plan)
	assert.NoError(t, err)
	assertSettled(t, library, item)
	return item
}

func assertSettled(t *testing.T, library *core.Library, item string) {
	t.Helper()
	plan, err := library.Plan(item)
	assert.NoError(t, err)
	assert.Zero(t, plan.Changes)
}

func TestFixingASeriesSettles(t *testing.T) {
	library := shelve(t, series, "")
	item := fix(t, library, "x")
	assert.Equal(t, "Terry Pratchett/Discworld", item)
	data, err := Kind{}.Read(filepath.Join(library.Root, item, "05 - Sourcery.epub"))
	assert.NoError(t, err)
	assert.NotZero(t, data.Fields["id"])
	delete(data.Fields, "id")
	assert.Equal(t, core.Fields{
		"title": core.Text("Sourcery"), "author": core.List{"Terry Pratchett"},
		"series": core.Text("Discworld"), "series_index": core.Text("5"),
	}, data.Fields)
	assert.Zero(t, data.Extra)
}

func TestEditingASeriesSettles(t *testing.T) {
	library := shelve(t, series+"language = 'en'\nauthor_sort = ['P', 'G']\n", "")
	item := fix(t, library, "x")
	edit, err := library.Edit(item)
	assert.NoError(t, err)
	// Without its own sort names, the other author would get the old ones.
	plan, err := edit.Plan([]byte("[file.b02]\nauthor = [\"Someone\"]\n" +
		"language = \"\"\n"))
	assert.NoError(t, err)
	item, err = library.Apply(plan)
	assert.NoError(t, err)
	assertSettled(t, library, item)
	data, err := Kind{}.Read(
		filepath.Join(library.Root, item, "02.5 - A Story.epub"))
	assert.NoError(t, err)
	assert.Equal[core.Value](t, core.List{"Someone"}, data.Fields["author"])
	assert.Zero(t, data.Fields["author_sort"])
	assert.Zero(t, data.Fields["language"])
}

func TestAPlanSaysWhatCannotBeWritten(t *testing.T) {
	library := shelve(t, series, "[file.b02]\nauthor_sort = [\"P\"]\n")
	_, err := library.Plan("x")
	assert.Error(t, err)
	assert.Equal(t, filepath.Join(library.Root, "x/two.epub")+
		": author_sort has to be as long as author: 1 and 2", err.Error())
}

// Some programs compress folders, which makes two bytes of nothing.
func TestWritingABookWithFolders(t *testing.T) {
	t.Parallel()
	c := plainBook("3.0")
	c.method = zip.Deflate
	c.files = append(c.files, [2]string{"META-INF+", ""})
	path := epub(t, c)
	// archive/zip can't make one, so it gets its slash afterwards.
	data, err := os.ReadFile(path)
	assert.NoError(t, err)
	data = bytes.ReplaceAll(data, []byte("META-INF+"), []byte("META-INF/"))
	assert.NoError(t, os.WriteFile(path, data, 0o600))
	before, err := Kind{}.Read(path)
	assert.NoError(t, err)

	assert.NoError(t, Kind{}.Write(path, full(), nil, nil))
	after, err := Kind{}.Read(path)
	assert.NoError(t, err)
	assert.Equal(t, full(), after.Fields)
	assert.Equal(t, before.Fingerprint, after.Fingerprint)
}
