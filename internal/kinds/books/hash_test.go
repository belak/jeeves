package books

import (
	"archive/zip"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func hash(t *testing.T, c contents) core.ContentHash {
	t.Helper()
	got, err := Kind{}.Hash(epub(t, c))
	assert.NoError(t, err)
	return got
}

func textHash(text string) core.ContentHash {
	return core.ContentHash(
		fmt.Sprintf("epub-text-sha256:%x", sha256.Sum256([]byte(text))))
}

func TestTheHashIsOfTheTextAlone(t *testing.T) {
	t.Parallel()
	want := textHash("Tea&cake\u2014atfour.Theend")
	for name, c := range map[string]contents{
		"plain": {chapters: []string{
			"<p>Tea &amp; cake\u2014at four.</p>", "<p>The end</p>"}},
		"entities and white space": {chapters: []string{
			"<h1>Tea&nbsp;&amp;\n\tcake&mdash;at four.</h1>", "The\u00a0end"}},
		"markup, styles, and scripts": {chapters: []string{
			`<p>T<b>ea</b> &#38; <i class="x">cake</i>` + "\u2014" +
				`at<!-- or near --> four.<img src="a.jpg" alt="A clock"/></p>`,
			`<style>p {}</style><script>run()</script><p>The end</p>`}},
		"a KEPUB": {chapters: []string{
			`<div id="book-columns"><div id="book-inner"><p>` +
				`<span class="koboSpan" id="kobo.1.1">Tea &amp; cake</span>` +
				"<span class=\"koboSpan\" id=\"kobo.1.2\">\u2014at four.</span>" +
				`</p></div></div>`, `<p>The end</p>`}},
		"other chapters, metadata, files, and compression": {
			chapters: []string{"Tea &amp; cake", "\u2014at four. The ", "end"},
			metadata: "<dc:title>T</dc:title>", method: zip.Deflate,
			files: [][2]string{{"OEBPS/style.css", "p {}"}}},
		"another encoding": {pages: []string{
			`<?xml version="1.0" encoding="windows-1252"?>` +
				"<!DOCTYPE html PUBLIC \"-//W3C//DTD XHTML 1.1//EN\" \"x.dtd\">" +
				"<html><body>Tea &amp; cake\x97at four. The end</body></html>"}},
		"a cover in the reading order": {
			chapters: []string{"Tea &amp; cake\u2014at four. The end"},
			document: `<package><metadata/><manifest>` +
				`<item id="i" href="i.jpg" media-type="image/jpeg"/>` +
				`<item id="a" href="text/chapter a.xhtml#top" media-type="text/html"/>` +
				`</manifest><spine><itemref idref="i"/><itemref idref="a"/></spine></package>`},
	} {
		assert.Equal(t, want, hash(t, c), "%s", name)
	}
	assert.NotEqual(t, want, hash(t, contents{chapters: []string{
		"The end", "Tea &amp; cake\u2014at four."}}), "the order counts")
}

func TestABookWithoutTextIsKnownByItsImages(t *testing.T) {
	t.Parallel()
	comic := func(one, two string) contents {
		return contents{
			chapters: []string{`<img src="1.jpg"/>`, `<img src="2.jpg"/>`},
			manifest: `<item id="1" href="1.jpg" media-type="image/jpeg"/>` +
				`<item id="2" href="2.jpg" media-type="image/jpeg"/>`,
			files: [][2]string{{"OEBPS/1.jpg", one}, {"OEBPS/2.jpg", two}},
		}
	}
	same := hash(t, comic("one", "two"))
	assert.True(t, strings.HasPrefix(string(same), "epub-text-sha256:"))
	retitled := comic("one", "two")
	retitled.metadata, retitled.method = "<dc:title>T</dc:title>", zip.Deflate
	assert.Equal(t, same, hash(t, retitled))
	assert.NotEqual(t, same, hash(t, comic("one", "other")))
}

func TestWhatCannotBeHashed(t *testing.T) {
	t.Parallel()
	for want, c := range map[string]contents{
		"has no text or images": {chapters: []string{"<p> </p>"}},
		"OEBPS/text/chapter a.xhtml: isn't readable as text": {
			pages: []string{"\x8a\x01\xffencrypted\x00\x9c"}},
		"OEBPS/gone.xhtml: not found": {document: `<package><manifest>` +
			`<item id="a" href="gone.xhtml" media-type="application/xhtml+xml"/>` +
			`</manifest><spine><itemref idref="a"/></spine></package>`},
		"the reading order has an unknown item: b": {document: `<package>` +
			`<manifest/><spine><itemref idref="b"/></spine></package>`},
	} {
		_, err := Kind{}.Hash(epub(t, c))
		assert.Error(t, err, "%s", want)
		assert.Contains(t, err.Error(), want)
	}
}

func TestTheFingerprintCoversAllButTheMetadata(t *testing.T) {
	t.Parallel()
	fingerprint := func(change func(*contents)) string {
		c := contents{
			metadata: uid + `<dc:title>T</dc:title><meta name="cover" content="a"/>` +
				`<meta property="rendition:layout">reflowable</meta>`,
			manifest: `<item id="css" href="s.css" media-type="text/css"/>`,
			chapters: []string{"Text"},
			files:    [][2]string{{"OEBPS/s.css", "p {}"}, {"OEBPS/f.otf", "font"}},
		}
		change(&c)
		data := read(t, c)
		assert.Equal(t, core.HashSlow, data.HashType)
		assert.NotZero(t, data.Fingerprint)
		return data.Fingerprint
	}
	in := func(field *string, old, new string) {
		assert.Contains(t, *field, old)
		*field = strings.Replace(*field, old, new, 1)
	}
	want := fingerprint(func(*contents) {})
	for name, change := range map[string]func(*contents){
		"the title": func(c *contents) { in(&c.metadata, "T<", "Other<") },
		"more metadata": func(c *contents) {
			c.metadata += `<meta property="dcterms:modified">2027</meta>` +
				`<meta name="calibre:series" content="S"/>`
		},
		"the order of metadata": func(c *contents) {
			in(&c.metadata, uid, "")
			c.metadata = "\n" + c.metadata + uid
		},
		"compression": func(c *contents) { c.method = zip.Deflate },
		"the order of files": func(c *contents) {
			c.files[0], c.files[1] = c.files[1], c.files[0]
		},
		"how the package document is written": func(c *contents) {
			in(&c.manifest, `id="css" href="s.css" media-type="text/css"/>`,
				"media-type='text/css'\n id='css' href='s.css'></item><!-- x -->")
		},
	} {
		assert.Equal(t, want, fingerprint(change), "%s", name)
	}
	for name, change := range map[string]func(*contents){
		"a style":   func(c *contents) { c.files[0][1] = "p { color: red }" },
		"a font":    func(c *contents) { c.files[1][1] = "tnof" },
		"a chapter": func(c *contents) { c.chapters[0] = "<b>Text</b>" },
		"a new file": func(c *contents) {
			c.files = append(c.files, [2]string{"x", ""})
		},
		"the manifest": func(c *contents) { in(&c.manifest, "s.css", "t.css") },
		"the cover":    func(c *contents) { in(&c.metadata, `content="a"`, `content="b"`) },
		"no cover": func(c *contents) {
			in(&c.metadata, `<meta name="cover" content="a"/>`, "")
		},
		"the layout": func(c *contents) {
			in(&c.metadata, "reflowable", "pre-paginated")
		},
		"a media overlay": func(c *contents) {
			c.metadata += `<meta property="media:duration">0:01</meta>`
		},
	} {
		assert.NotEqual(t, want, fingerprint(change), "%s", name)
	}
}
