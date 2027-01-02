package books

import (
	"fmt"
	"os"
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

// realWooster is the one that is installed, or "".
var realWooster string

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
	library.Scratch = t.TempDir()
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
	"a KEPUB": {kepubBook("3.0"), "x.kepub.epub", "cleaned up (kepub: markup)"},
	"an EPUB 2": {plainBook("2.0"), "x.epub",
		"cleaned up (epub2)"},
	"a KEPUB of an EPUB 2": {kepubBook("2.0"), "x.kepub",
		"cleaned up (kepub: markup, epub2)"},
}

func TestImportingBooksThatAreNotClean(t *testing.T) {
	wanted, err := Kind{}.Hash(epub(t, plainBook("3.0")))
	assert.NoError(t, err)
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			library, input := shop(t, map[string]contents{form.name: form.book})
			original, err := os.ReadFile(filepath.Join(input, form.name))
			assert.NoError(t, err)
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
			assert.NoError(t, checkClean(path))
			now, err := os.ReadFile(filepath.Join(input, form.name))
			assert.NoError(t, err)
			assert.Equal(t, original, now)
		})
	}
}

// A book that wooster is given is read by everything here afterwards.
func TestCleaningWithTheRealWooster(t *testing.T) {
	if realWooster == "" {
		t.Skip("wooster isn't installed")
	}
	folder := t.TempDir()
	assert.NoError(t, os.Symlink(realWooster, filepath.Join(folder, wooster)))
	t.Setenv("PATH", folder)
	wanted, err := Kind{}.Hash(epub(t, plainBook("3.0")))
	assert.NoError(t, err)
	for name, form := range forms {
		to := filepath.Join(t.TempDir(), "0")
		fixed, err := Kind{}.Clean(epub(t, form.book), to)
		assert.NoError(t, err, "%s", name)
		assert.NotZero(t, fixed, "%s", name)
		hash, err := Kind{}.Hash(to)
		assert.NoError(t, err)
		assert.Equal(t, wanted, hash, "%s", name)
		again, err := Kind{}.Clean(to, to+".again")
		assert.NoError(t, err)
		assert.Zero(t, again, "%s", name)
	}
}

// What is left in a book after wooster had it is an error.
func TestBooksThatWoosterDoesNotClean(t *testing.T) {
	kobo := kepubBook("2.0")
	kobo.files = append(kobo.files,
		[2]string{"rights.xml", "<rights><kdrm/></rights>"})
	for name, c := range map[string]struct {
		fault string
		book  contents
		want  string
	}{
		"a failure": {"failing", kobo, "wooster failed: exit status 1: oh no; and more"},
		"DRM":       {"idle", kobo, "is protected by DRM, which jeeves doesn't remove, also after wooster"},
		"DRM that wooster doesn't see": {"blind", kobo,
			"is protected by DRM, which jeeves doesn't remove, also after wooster"},
		"markup":  {"markup", kobo, "has Kobo's markup, also after wooster"},
		"version": {"version", kobo, "isn't an EPUB 3, also after wooster"},
		"fonts": {"", withFont(uid, obfuscations[0], "scrambled"),
			"has obfuscated fonts, also after wooster"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(faultVariable, c.fault)
			library, input := shop(t, map[string]contents{"x.epub": c.book})
			_, err := planImport(library, input)
			assert.Error(t, err)
			assert.Equal(t, filepath.Join(input, "x.epub")+": "+c.want, err.Error())
		})
	}
}

func TestWithoutWooster(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	library, input := shop(t, map[string]contents{"x.epub": plainBook("3.0")})
	plan, err := planImport(library, input)
	assert.NoError(t, err)
	assert.Zero(t, plan.Transforms)
	item, err := plan.Run()
	assert.NoError(t, err)
	assertSettled(t, library, item)

	locked := plainBook("3.0")
	locked.files = append(locked.files,
		[2]string{"rights.xml", "<rights><kdrm/></rights>"})
	for want, book := range map[string]contents{
		"is protected by DRM, which jeeves doesn't remove": locked,
		"isn't an EPUB 3":      plainBook("2.0"),
		"has Kobo's markup":    kepubBook("3.0"),
		"has obfuscated fonts": withFont(uid, obfuscations[0], "scrambled"),
	} {
		library, input := shop(t, map[string]contents{"x.epub": book})
		_, err := planImport(library, input)
		assert.Error(t, err)
		assert.Equal(t, filepath.Join(input, "x.epub")+": "+want+", and "+
			"wooster, which might fix that, isn't on the PATH", err.Error())
	}
}

// Kobo's store names books by ID, without an extension, all in one folder.
func TestImportingASingleBook(t *testing.T) {
	library, input := shop(t, map[string]contents{
		"0a1b": kepubBook("2.0"), "2c3d": novel("Mort", "", "")})
	plan, err := planImport(library, filepath.Join(input, "0a1b"))
	assert.NoError(t, err)
	assert.Equal(t, 1, plan.Files())
	assert.Zero(t, plan.Warnings)
	item, err := plan.Run()
	assert.NoError(t, err)
	assertSettled(t, library, item)
	assert.NoError(t, checkClean(
		filepath.Join(library.Root, item, "Nation.epub")))
}
