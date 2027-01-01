package books

import (
	"regexp"
	"slices"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

// metaName is the name of a <meta>: property in EPUB 3, and name in EPUB 2.
func metaName(e element) string {
	if name := e.attr("property"); name != "" {
		return name
	}
	return e.attr("name")
}

func metaValue(e element) string {
	if e.attr("property") == "" {
		return strings.Join(strings.Fields(e.attr("content")), " ")
	}
	return e.words()
}

// changesDisplay says whether an element is about how the book is shown, so
// that it isn't metadata to rewrite.
func changesDisplay(e element) bool {
	name := metaName(e)
	return e.Local == "meta" && (name == "cover" ||
		strings.HasPrefix(name, "rendition:") || strings.HasPrefix(name, "media:"))
}

// metadata is what a package document says about the book. Elements are marked
// as used once a field has what they say, or if they always stay.
type metadata struct {
	elements []element
	used     []bool
}

// readMetadata sorts a book's metadata into fields and what belongs to none.
func readMetadata(d document) (core.Fields, []core.Extra) {
	m := metadata{d.metadata, make([]bool, len(d.metadata))}
	m.skipKept(d.unique)
	fields := core.Fields{}
	put := func(name, text string) {
		if text != "" {
			fields[name] = core.Text(text)
		}
	}
	list := func(name string, values []string) {
		if len(values) > 0 {
			fields[name] = core.List(values)
		}
	}

	put("title", m.take(m.title()))
	put("subtitle", m.take(m.find("title", func(i int) bool {
		return m.refined(i, "title-type", "subtitle")
	})))
	authors := m.people("aut")
	if len(authors) == 0 {
		authors = m.people("edt")
	}
	list("author_sort", m.sortNames(authors))
	list("author", m.names(authors))
	list("translator", m.names(m.people("trl")))
	series, index := m.series()
	put("series", series)
	put("series_index", index)
	put("isbn", m.isbn())
	put("id", m.id())
	// Dates often carry a time, as in 1813-01-28T00:00:00+00:00.
	date, _, _ := strings.Cut(m.take(m.date()), "T")
	put("date", date)
	put("publisher", m.take(m.find("publisher", nil)))
	for i, e := range m.elements {
		if e.Local == "language" && strings.EqualFold(e.words(), noLanguage) {
			m.used[i] = true
		}
	}
	put("language", m.take(m.find("language", nil)))
	if i := m.find("description", nil); i >= 0 {
		m.used[i] = true
		put("description", strings.TrimSpace(m.elements[i].text))
	}
	return fields, m.extra()
}

// skipKept marks what always stays in a book, which is never a change.
func (m *metadata) skipKept(unique string) {
	for i, e := range m.elements {
		if unique != "" && e.Local == "identifier" && e.attr("id") == unique {
			m.used[i] = true
			for _, j := range m.refinements(i) {
				m.used[j] = true
			}
		}
		if changesDisplay(e) || e.Local == "meta" && e.attr("refines") == "" &&
			metaName(e) == "dcterms:modified" {
			m.used[i] = true
		}
	}
}

// find returns the first unused element with this name and a text that
// matches, or -1.
func (m *metadata) find(name string, match func(int) bool) int {
	for i, e := range m.elements {
		if e.Local == name && !m.used[i] && e.words() != "" &&
			(match == nil || match(i)) {
			return i
		}
	}
	return -1
}

// named returns the first <meta name="..."> that has a value, or -1.
func (m *metadata) named(name string) int {
	return slices.IndexFunc(m.elements, func(e element) bool {
		return e.Local == "meta" && e.attr("name") == name && metaValue(e) != ""
	})
}

// take marks an element as used and returns its text, which is "" for -1.
func (m *metadata) take(i int) string {
	if i < 0 {
		return ""
	}
	m.used[i] = true
	return m.elements[i].words()
}

// refinements are the elements that say more about one, as EPUB 3 does with
// <meta refines="#id" property="...">.
func (m *metadata) refinements(i int) []int {
	id := m.elements[i].attr("id")
	if id == "" {
		return nil
	}
	var out []int
	for j, e := range m.elements {
		if e.Local == "meta" && e.attr("refines") == "#"+id {
			out = append(out, j)
		}
	}
	return out
}

// refinement returns the first thing of a kind that is said about an element,
// and marks it as used.
func (m *metadata) refinement(i int, property string) string {
	for _, j := range m.refinements(i) {
		if e := m.elements[j]; e.attr("property") == property && e.words() != "" {
			return m.take(j)
		}
	}
	return ""
}

// refined says whether an element is said to be something, and marks what says
// so as used.
func (m *metadata) refined(i int, property, value string) bool {
	for _, j := range m.refinements(i) {
		if e := m.elements[j]; e.attr("property") == property &&
			strings.EqualFold(e.words(), value) {
			m.used[j] = true
			return true
		}
	}
	return false
}

// says returns everything of a kind that is said about an element.
func (m *metadata) says(i int, property string) []string {
	var out []string
	for _, j := range m.refinements(i) {
		if e := m.elements[j]; e.attr("property") == property {
			out = append(out, e.words())
		}
	}
	return out
}

// title is the main title, or else the first that has no type.
func (m *metadata) title() int {
	i := m.find("title", func(i int) bool {
		return m.refined(i, "title-type", "main")
	})
	if i < 0 {
		i = m.find("title", func(i int) bool {
			return len(m.says(i, "title-type")) == 0
		})
	}
	return i
}

// date is when the book was published, rather than changed.
func (m *metadata) date() int {
	event := func(names ...string) int {
		return m.find("date", func(i int) bool {
			return slices.Contains(names,
				strings.ToLower(m.elements[i].attr("event")))
		})
	}
	if i := event("publication", "original-publication"); i >= 0 {
		return i
	}
	return event("")
}

// people returns those with a role, which is a MARC code. A creator without one
// is an author.
func (m *metadata) people(role string) []int {
	var out []int
	for i, e := range m.elements {
		if e.Local != "creator" && e.Local != "contributor" ||
			m.used[i] || e.words() == "" {
			continue
		}
		stated := e.attr("role")
		switch {
		case stated != "":
			if !strings.EqualFold(stated, role) {
				continue
			}
		case len(m.says(i, "role")) > 0:
			if !m.refined(i, "role", role) {
				continue
			}
		case e.Local != "creator" || role != "aut":
			continue
		}
		out = append(out, i)
	}
	return out
}

func (m *metadata) names(people []int) []string {
	var out []string
	for _, i := range people {
		out = append(out, m.take(i))
	}
	return out
}

// sortNames returns what people are sorted by, if any of them has that. The
// others keep their place with their name.
func (m *metadata) sortNames(people []int) []string {
	var out []string
	found := false
	for _, i := range people {
		name := m.elements[i].attr("file-as")
		if name == "" {
			name = m.refinement(i, "file-as")
		}
		found = found || name != ""
		if name == "" {
			name = m.elements[i].words()
		}
		out = append(out, name)
	}
	if !found {
		return nil
	}
	return out
}

// series returns the series and the book's place in it. EPUB 3 has collections,
// which can also be a set, and calibre a way of its own for EPUB 2. calibre's is
// used up if it says the same as the collection.
func (m *metadata) series() (name, index string) {
	value := func(i int) string {
		if i < 0 {
			return ""
		}
		return metaValue(m.elements[i])
	}
	calibre, place := m.named("calibre:series"), m.named("calibre:series_index")
	i := m.find("meta", func(i int) bool {
		e := m.elements[i]
		return e.attr("property") == "belongs-to-collection" &&
			e.attr("refines") == "" &&
			(len(m.says(i, "collection-type")) == 0 ||
				m.refined(i, "collection-type", "series"))
	})
	if i >= 0 {
		name, index = m.take(i), m.refinement(i, "group-position")
		if value(calibre) != name {
			return name, index
		}
	}
	if calibre < 0 {
		return name, index
	}
	m.used[calibre] = true
	if place >= 0 && (index == "" || tidyIndex(value(place)) == tidyIndex(index)) {
		m.used[place] = true
		if index == "" {
			index = value(place)
		}
	}
	return value(calibre), index
}

// isbn is that of an identifier, or else of a dc:source, where Kobo puts it.
// The unique identifier doesn't count, since it can't be changed.
func (m *metadata) isbn() string {
	for _, name := range []string{"identifier", "source"} {
		for i, e := range m.elements {
			if e.Local != name || m.used[i] {
				continue
			}
			if isbn, ok := m.isbnIn(i); ok {
				m.used[i] = true
				m.refinement(i, "identifier-type")
				return isbn
			}
		}
	}
	return ""
}

var (
	isbnPrefix = regexp.MustCompile(`(?i)^(?:urn:)?isbn:\s*`)
	isbnShape  = regexp.MustCompile(`^(?:[0-9]{13}|[0-9]{9}[0-9Xx])$`)
)

// isbnIn returns the ISBN in an element as written, if it is said to be one or
// can't be anything else.
func (m *metadata) isbnIn(i int) (string, bool) {
	e := m.elements[i]
	text := e.words()
	if prefix := isbnPrefix.FindString(text); prefix != "" {
		return text[len(prefix):], len(text) > len(prefix)
	}
	if strings.EqualFold(e.attr("scheme"), "isbn") {
		return text, text != ""
	}
	// ONIX's codes for an ISBN-10 and an ISBN-13. Kobo leaves them on
	// identifiers that it replaced.
	types := m.says(i, "identifier-type")
	if slices.Contains(types, "02") || slices.Contains(types, "15") {
		return text, isbnShape.MatchString(isbnDigits(text))
	}
	_, ok := tidyISBN(text)
	return text, ok && len(isbnDigits(text)) == 13
}

// id is the ID that Jeeves gave the file. EPUB 2 names the scheme of an
// identifier in an attribute, and EPUB 3 in front of it.
func (m *metadata) id() string {
	const scheme = "jeeves"
	id := ""
	i := m.find("identifier", func(i int) bool {
		e := m.elements[i]
		var ok bool
		if id, ok = strings.CutPrefix(e.words(), scheme+":"); ok {
			return id != ""
		}
		return strings.EqualFold(e.attr("scheme"), scheme)
	})
	m.take(i)
	if i < 0 {
		return ""
	}
	return id
}

// extra is everything that is left, with the values of each name together.
// What refines something that is left goes with it.
func (m *metadata) extra() []core.Extra {
	left := map[string]bool{} // the ids of elements that are left
	for i, e := range m.elements {
		if id := e.attr("id"); id != "" && !m.used[i] {
			left["#"+id] = true
		}
	}
	var names []string
	values := map[string][]string{}
	for i, e := range m.elements {
		if m.used[i] || left[e.attr("refines")] {
			continue
		}
		name, value := e.Local, e.words()
		switch {
		case e.Local == "meta":
			name, value = metaName(e), metaValue(e)
		case e.Local == "link":
			name, value = "link "+e.attr("rel"), e.attr("href")
		case e.Space == "dc" || e.Space == dcSpace:
			name = "dc:" + name
		}
		if value == "" {
			continue // Nothing is lost with it.
		}
		if values[name] == nil {
			names = append(names, name)
		}
		values[name] = append(values[name], value)
	}
	var out []core.Extra
	for _, name := range names {
		extra := core.Extra{Name: name, Value: core.List(values[name])}
		if len(values[name]) == 1 {
			extra.Value = core.Text(values[name][0])
		}
		out = append(out, extra)
	}
	return out
}
