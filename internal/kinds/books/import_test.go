package books

import (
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

const ncx = `<ncx xmlns="http://www.daisy.org/z3986/2005/ncx/"><head>` +
	`<meta name="dtb:uid" content="urn:uuid:045ed7a3"/></head><docTitle>` +
	`<text>T</text></docTitle><navMap><navPoint id="n" playOrder="1"><navLabel>` +
	`<text>A</text></navLabel><content src="text/chapter%20a.xhtml"/></navPoint>` +
	`</navMap></ncx>`

// plainBook is what every other form of this book should become.
func plainBook(version string) contents {
	c := contents{version: version,
		metadata: uid + `<dc:title>Nation</dc:title>` +
			`<dc:creator>Terry Pratchett</dc:creator><dc:language>en</dc:language>` +
			`<dc:source>urn:isbn:0-8044-2957-X</dc:source>` +
			`<dc:description>Marketing</dc:description>`,
		pages: []string{
			`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>A</title></head>` +
				`<body><p>The first chapter, and <a href="chapter%20b.xhtml#end">a ` +
				`link</a>.</p></body></html>`,
			`<html xmlns="http://www.w3.org/1999/xhtml"><head><title>B</title></head>` +
				`<body><p>The other chapter.</p><p id="end">The end. ` +
				`<a href="gone.xhtml">Broken.</a></p></body></html>`,
		},
		manifest: `<item id="ncx" href="toc.ncx" ` +
			`media-type="application/x-dtbncx+xml"/>`,
		spine: ` toc="ncx"`,
		files: [][2]string{{"OEBPS/toc.ncx", ncx}},
	}
	return c
}

// kepubBook is the same book with Kobo's markup, whose spans hold only text.
func kepubBook(version string) contents {
	c := plainBook(version)
	n := 0
	for i, page := range c.pages {
		head, body, _ := strings.Cut(page, "<body>")
		head = strings.Replace(head, "</head>", `<style type="text/css" `+
			`id="kobostylehacks">div#book-inner { margin-top: 0; }</style>`+
			`<!-- kobo-style --><script type="text/javascript" `+
			`src="../../js/kobo.js"/></head>`, 1)
		body = regexp.MustCompile(`>[^<]+<`).ReplaceAllStringFunc(body,
			func(text string) string {
				n++
				return fmt.Sprintf(`><span class="koboSpan" id="kobo.%d.1">%s</span><`,
					n, text[1:len(text)-1])
			})
		c.pages[i] = head + `<body><div id="book-columns"><div id="book-inner">` +
			strings.Replace(body, "</body>", "</div></div></body>", 1)
	}
	c.manifest += `<item id="js" href="../js/kobo.js" ` +
		`media-type="application/javascript"/>`
	c.files = append(c.files, [2]string{"js/kobo.js", "kobo()"})
	return c
}

// shop is an empty library, and a folder with these books to import into it.
func shop(t *testing.T, books map[string]contents) (*core.Library, string) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	return openShop(t, books)
}

// openShop is shop for tests that run at the same time.
func openShop(t *testing.T, books map[string]contents) (*core.Library, string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	root, input := filepath.Join(base, "library"), filepath.Join(base, "input")
	assert.NoError(t, os.Mkdir(root, 0o755))
	kinds := map[string]core.Kind{"books": Kind{}}
	_, err = core.Init(root, "books", kinds)
	assert.NoError(t, err)
	for name, c := range books {
		write(t, filepath.Join(input, name), c)
	}
	library, err := core.Open(root, kinds)
	assert.NoError(t, err)
	return library, input
}

func planImport(library *core.Library, input string) (*core.Import, error) {
	read, err := library.ReadInput(input)
	if err != nil {
		return nil, err
	}
	draft, err := library.Unmatched(read)
	if err != nil {
		return nil, err
	}
	return draft.Plan()
}

func TestImportingABook(t *testing.T) {
	library, input := shop(t, map[string]contents{"x.epub": plainBook("3.0")})
	plan, err := planImport(library, input)
	assert.NoError(t, err)
	assert.Zero(t, plan.Transforms)
	assert.Equal(t, `Terry Pratchett/Nation
  b01 isbn:
    - 0-8044-2957-X
    + 9780804429573
  b01 description:
    - Marketing
  b01 filename:
    - x.epub
    + Nation.epub

3 changes
`, core.Render(schema, plan.Target, plan.Changes, nil, true))
	item, err := plan.Run()
	assert.NoError(t, err)
	assertSettled(t, library, item)
	// It is known by its ID then.
	copied := filepath.Join(input, "x.epub")
	data, err := os.ReadFile(filepath.Join(library.Root, item, "Nation.epub"))
	assert.NoError(t, err)
	assert.NoError(t, os.WriteFile(copied, data, 0o600))
	_, err = library.ReadInput(input)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "already in the library")
}

func TestImportingASeries(t *testing.T) {
	book := func(title, index, isbn string) contents {
		return contents{chapters: []string{title}, metadata: `<dc:identifier ` +
			`id="uid">` + isbn + `</dc:identifier><dc:title>` + title +
			` (Discworld #` + index + `)</dc:title><dc:creator>Tee Pee</dc:creator>` +
			`<meta name="calibre:series" content="Discworld"/>` +
			`<meta name="calibre:series_index" content="` + index + `.0"/>`}
	}
	library, input := shop(t, map[string]contents{
		"a.epub": book("Sourcery", "5", "urn:isbn:9780393339819"),
		"b.epub": book("Mort", "4", "x")})
	plan, err := planImport(library, input)
	assert.NoError(t, err)
	item, err := plan.Run()
	assert.NoError(t, err)
	assert.Equal(t, "Tee Pee/Discworld", item)
	assertSettled(t, library, item)
	text, err := os.ReadFile(filepath.Join(
		library.Root, item, ".jeeves/overrides.toml"))
	assert.NoError(t, err)
	// The ISBN is that of the unique identifier.
	assert.Equal(t, `[item]
series = 'Discworld'
series_author = 'Tee Pee'

[file.'b01']
title = 'Sourcery'
author = ['Tee Pee']
series_index = '5'
isbn = '9780393339819'

[file.'b02']
title = 'Mort'
author = ['Tee Pee']
series_index = '4'
`, string(text))
}

func TestBooksOfSeveralSeriesAreRefused(t *testing.T) {
	book := func(series string) contents {
		return contents{chapters: []string{series}, metadata: uid +
			`<dc:title>T</dc:title><meta name="calibre:series" content="` +
			series + `"/>`}
	}
	library, input := shop(t, map[string]contents{
		"a.epub": book("A"), "b.epub": book("B")})
	_, err := planImport(library, input)
	assert.Error(t, err)
	assert.Equal(t, input+": these books aren't all of one series, so import "+
		"them one at a time", err.Error())
}

var forms = map[string]struct {
	book contents
	name string
	want string
}{
	"a KEPUB": {kepubBook("3.0"), "x.kepub.epub", "freed of Kobo's markup"},
	"an EPUB 2": {plainBook("2.0"), "x.epub",
		"upgraded to EPUB 3"},
	"a KEPUB of an EPUB 2": {kepubBook("2.0"), "x.kepub",
		"freed of Kobo's markup and upgraded to EPUB 3"},
}

// assertConverted imports every form of the book with the calibre that there
// is.
func assertConverted(t *testing.T) {
	t.Helper()
	wanted, err := Kind{}.Hash(epub(t, plainBook("3.0")))
	assert.NoError(t, err)
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			library, input := shop(t, map[string]contents{form.name: form.book})
			plan, err := planImport(library, input)
			assert.NoError(t, err)
			assert.Equal(t, []core.ArchiveReview{
				{Description: form.want, Files: []string{"Nation.epub"}}},
				plan.Transforms)
			item, err := plan.Run()
			assert.NoError(t, err)
			assertSettled(t, library, item)

			path := filepath.Join(library.Root, item, "Nation.epub")
			info, err := os.Stat(path)
			assert.NoError(t, err)
			assert.Equal(t, 0o044, info.Mode()&0o044, "others can read it")
			hash, err := Kind{}.Hash(path)
			assert.NoError(t, err)
			assert.Equal(t, wanted, hash)
			_, texts := entries(t, path)
			assert.Equal(t, ncx, texts["OEBPS/toc.ncx"])
			book, err := openEPUB(path)
			assert.NoError(t, err)
			defer book.close()
			assert.Equal(t, "3.0", book.document.version)
			// What the table of contents names stays as it was.
			assert.Contains(t, texts["OEBPS/book.opf"], ">urn:uuid:045ed7a3</")
			assert.Contains(t, texts["OEBPS/book.opf"], `toc="ncx"`)
			assert.Contains(t, texts["OEBPS/book.opf"], `id="ncx"`)
			for name, text := range texts {
				assert.NotContains(t, strings.ToLower(text), "kobo", "%s", name)
				assert.NotContains(t, text, "book-inner", "%s", name)
			}
		})
	}
}

func TestConvertingBooks(t *testing.T) {
	fakeCalibre(t, "")
	assertConverted(t)
}

func needCalibre(t *testing.T) {
	t.Helper()
	for _, program := range []string{"calibre-debug", "ebook-polish"} {
		if _, err := exec.LookPath(program); err != nil {
			t.Skip("calibre isn't installed")
		}
	}
}

func TestConvertingBooksWithCalibre(t *testing.T) {
	needCalibre(t)
	assertConverted(t)
}

// calibre loses text that is followed by an element in the same span, which
// Kobo doesn't write, but others could.
func TestTextThatCalibreLosesIsNoticed(t *testing.T) {
	needCalibre(t)
	book := kepubBook("3.0")
	book.pages[0] = strings.Replace(book.pages[0], "<p>", `<p><span `+
		`class="koboSpan" id="kobo.9.1">One</span><span class="koboSpan" `+
		`id="kobo.9.2">, two, <i>three</i></span>`, 1)
	library, input := shop(t, map[string]contents{"x.epub": book})
	plan, err := planImport(library, input)
	assert.NoError(t, err)
	_, err = plan.Run()
	assert.Error(t, err)
	assert.Contains(t, err.Error(),
		"calibre changed the text of OEBPS/text/chapter a.xhtml")
}

func TestACalibreThatDoesNotWork(t *testing.T) {
	for fault, want := range map[string]string{
		"failing": "calibre-debug failed: exit status 1: ValueError: oh no",
		"idle":    "calibre-debug made nothing",
		"markup":  "calibre left some of Kobo's markup",
		"text":    "calibre changed the text of OEBPS/text/chapter a.xhtml",
		"links":   "calibre changed the links of OEBPS/text/chapter a.xhtml",
		"targets": "calibre broke a link to OEBPS/text/chapter b.xhtml#end",
		"version": "calibre didn't make it an EPUB 3",
	} {
		t.Run(fault, func(t *testing.T) {
			fakeCalibre(t, fault)
			library, input := shop(t,
				map[string]contents{"x.epub": kepubBook("2.0")})
			plan, err := planImport(library, input)
			assert.NoError(t, err)
			_, err = plan.Run()
			assert.Error(t, err)
			assert.Equal(t, filepath.Join(input, "x.epub")+": "+want, err.Error())
			left, err := os.ReadDir(library.Root)
			assert.NoError(t, err)
			assert.Equal(t, 1, len(left), "only .jeeves")
		})
	}
}

// It is said before the review, and only for books that need it.
func TestWithoutCalibre(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	library, input := shop(t, map[string]contents{"x.epub": plainBook("2.0")})
	_, err := planImport(library, input)
	assert.Error(t, err)
	assert.Equal(t, filepath.Join(input, "x.epub")+": needs calibre to be "+
		"converted, and its ebook-polish isn't on the PATH", err.Error())

	library, input = shop(t, map[string]contents{"x.epub": plainBook("3.0")})
	_, err = planImport(library, input)
	assert.NoError(t, err)
}
