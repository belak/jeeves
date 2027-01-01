package books

import (
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

const (
	uid = `<dc:identifier id="uid">urn:uuid:045ed7a3</dc:identifier>`
	id  = "0b9f6c1e-6a5c-4d0b-8f43-0d7f6c1f9a11"
)

func TestMetadata(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		metadata string
		want     core.Fields
		extra    []core.Extra
	}{
		"EPUB 2 from calibre": {
			uid + `<dc:title>Pride &amp; Prejudice &#x2013; A
			     Novel</dc:title>
			   <dc:creator opf:role="aut" opf:file-as="Austen, Jane">Jane Austen</dc:creator>
			   <dc:creator opf:role="ill">Hugh Thomson</dc:creator>
			   <dc:contributor opf:role="bkp">calibre</dc:contributor>
			   <dc:date>1813-01-28T00:00:00+00:00</dc:date>
			   <dc:publisher>Egerton</dc:publisher>
			   <dc:language>en</dc:language>
			   <dc:identifier opf:scheme="calibre">c70decf4</dc:identifier>
			   <dc:identifier opf:scheme="ISBN">1401323820</dc:identifier>
			   <dc:format/>
			   <meta name="calibre:timestamp" content="2025-01-17"/>
			   <meta name="calibre:series" content="Classics &amp; Co"/>
			   <meta name="calibre:series_index" content="2.0"/>
			   <meta name="price" content=""/>
			   <meta name="cover" content="cover"/>`,
			core.Fields{
				"title":        core.Text("Pride & Prejudice \u2013 A Novel"),
				"author":       core.List{"Jane Austen"},
				"author_sort":  core.List{"Austen, Jane"},
				"date":         core.Text("1813-01-28"),
				"publisher":    core.Text("Egerton"),
				"language":     core.Text("en"),
				"isbn":         core.Text("1401323820"),
				"series":       core.Text("Classics & Co"),
				"series_index": core.Text("2.0"),
			},
			[]core.Extra{
				{Name: "dc:creator", Value: core.Text("Hugh Thomson")},
				{Name: "dc:contributor", Value: core.Text("calibre")},
				{Name: "dc:identifier", Value: core.Text("c70decf4")},
				{Name: "calibre:timestamp", Value: core.Text("2025-01-17")},
			},
		},
		// Kobo replaces the identifier, but not what says that it is an ISBN.
		"EPUB 3 from Kobo": {
			`<meta refines="#uid" property="identifier-type" scheme="onix:codelist5">15</meta>
			   <dc:source id="src">urn:isbn:9781984854278</dc:source>
			   <meta refines="#src" property="identifier-type" scheme="onix:codelist5">15</meta>
			   <dc:title id="s">Little Pep Talks</dc:title>
			   <meta refines="#s" property="title-type">subtitle</meta>
			   <dc:title id="t">Gmorning, Gnight!</dc:title>
			   <meta refines="#t" property="title-type">main</meta>
			   <meta refines="#t" property="display-seq">1</meta>
			   <dc:creator id="a">Lin-Manuel Miranda</dc:creator>
			   <meta refines="#a" property="role" scheme="marc:relators">aut</meta>
			   <meta refines="#a" property="file-as">Miranda, Lin-Manuel</meta>
			   <dc:creator id="b">Jonny Sun</dc:creator>
			   <meta refines="#b" property="role" scheme="marc:relators">ill</meta>
			   <meta property="dcterms:modified">2018-09-18T11:38:00Z</meta>
			   <meta property="schema:accessMode">textual</meta>
			   <meta property="schema:accessMode">visual</meta>
			   <meta property="rendition:layout">pre-paginated</meta>
			   <meta property="media:duration" refines="#smil">0:01:00</meta>
			   <link rel="record" href="record.xml"/>` + uid,
			core.Fields{
				"title":       core.Text("Gmorning, Gnight!"),
				"subtitle":    core.Text("Little Pep Talks"),
				"author":      core.List{"Lin-Manuel Miranda"},
				"author_sort": core.List{"Miranda, Lin-Manuel"},
				"isbn":        core.Text("9781984854278"),
			},
			[]core.Extra{
				{Name: "display-seq", Value: core.Text("1")},
				{Name: "dc:creator", Value: core.Text("Jonny Sun")},
				{Name: "schema:accessMode", Value: core.List{"textual", "visual"}},
				{Name: "link record", Value: core.Text("record.xml")},
			},
		},
		"EPUB 3 with a collection": {
			`<dc:title>Good Omens</dc:title>
			   <dc:creator id="a">Terry Pratchett</dc:creator>
			   <meta refines="#a" property="file-as">Pratchett, Terry</meta>
			   <dc:creator>Neil Gaiman</dc:creator>
			   <dc:contributor id="c">Someone Else</dc:contributor>
			   <meta refines="#c" property="role">trl</meta>
			   <meta property="belongs-to-collection" id="x">A Box</meta>
			   <meta refines="#x" property="collection-type">set</meta>
			   <meta property="belongs-to-collection" id="s">Omens</meta>
			   <meta refines="#s" property="collection-type">series</meta>
			   <meta refines="#s" property="group-position">1</meta>
			   <meta name="calibre:series" content="Omens"/>
			   <meta name="calibre:series_index" content="1.0"/>`,
			core.Fields{
				"title":  core.Text("Good Omens"),
				"author": core.List{"Terry Pratchett", "Neil Gaiman"},
				// Keeps its place beside the author without one.
				"author_sort":  core.List{"Pratchett, Terry", "Neil Gaiman"},
				"translator":   core.List{"Someone Else"},
				"series":       core.Text("Omens"),
				"series_index": core.Text("1"),
			},
			[]core.Extra{{Name: "belongs-to-collection", Value: core.Text("A Box")}},
		},
		"two series that disagree": {
			`<meta property="belongs-to-collection">Tiffany Aching</meta>
			   <meta name="calibre:series" content="Discworld"/>
			   <meta name="calibre:series_index" content="30"/>`,
			core.Fields{"series": core.Text("Tiffany Aching")},
			[]core.Extra{
				{Name: "calibre:series", Value: core.Text("Discworld")},
				{Name: "calibre:series_index", Value: core.Text("30")},
			},
		},
		"an anthology": {
			`<dc:contributor opf:role="edt">Gardner Dozois</dc:contributor>`,
			core.Fields{"author": core.List{"Gardner Dozois"}}, nil,
		},
		"an editor beside an author": {
			`<dc:creator>A</dc:creator><dc:creator opf:role="edt">E</dc:creator>`,
			core.Fields{"author": core.List{"A"}},
			[]core.Extra{{Name: "dc:creator", Value: core.Text("E")}},
		},
		"dates of several events": {
			`<dc:date opf:event="modification">2020</dc:date>
			   <dc:date opf:event="publication">1987</dc:date>`,
			core.Fields{"date": core.Text("1987")},
			[]core.Extra{{Name: "dc:date", Value: core.Text("2020")}},
		},
		"several titles and no types": {
			`<dc:title>One</dc:title><dc:title>Two</dc:title>`,
			core.Fields{"title": core.Text("One")},
			[]core.Extra{{Name: "dc:title", Value: core.Text("Two")}},
		},
		"a description with paragraphs and markup": {
			"<dc:description> <p>One.</p>\n\n<p>Two.</p> </dc:description>",
			core.Fields{"description": core.Text("One.\n\nTwo.")}, nil,
		},
		// It can't be removed, so it would be a change that never settles.
		"an ISBN as the unique identifier": {
			`<dc:identifier id="uid">urn:isbn:9780393339819</dc:identifier>`,
			core.Fields{}, nil,
		},
		"an ISBN without a scheme": {
			uid + `<dc:source>An old manuscript</dc:source>
			   <dc:identifier>978-0-393-33981-9</dc:identifier>
			   <dc:source>9781984854278</dc:source>`,
			core.Fields{"isbn": core.Text("978-0-393-33981-9")},
			[]core.Extra{{Name: "dc:source",
				Value: core.List{"An old manuscript", "9781984854278"}}},
		},
		"our ID in EPUB 2": {
			uid + `<dc:identifier opf:scheme="JEEVES">` + id + `</dc:identifier>`,
			core.Fields{"id": core.Text(id)}, nil,
		},
		"our ID in EPUB 3": {
			uid + `<dc:identifier>jeeves:` + id + `</dc:identifier>
			   <dc:identifier>jeeves:other</dc:identifier>`,
			core.Fields{"id": core.Text(id)},
			[]core.Extra{{Name: "dc:identifier", Value: core.Text("jeeves:other")}},
		},
		"a language that isn't known": {
			`<dc:language>UND</dc:language><dc:language>fr</dc:language>`,
			core.Fields{"language": core.Text("fr")}, nil,
		},
		"old wrappers": {
			`<dc-metadata><dc:title>One</dc:title></dc-metadata>
			   <x-metadata><meta name="x" content="y"/></x-metadata>`,
			core.Fields{"title": core.Text("One")},
			[]core.Extra{{Name: "x", Value: core.Text("y")}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := read(t, contents{metadata: c.metadata})
			assert.Equal(t, c.want, got.Fields)
			assert.Equal(t, c.extra, got.Extra)
		})
	}
}
