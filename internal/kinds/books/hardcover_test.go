package books

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

// hardcover is a fake one, which answers the questions in hardcover.go.
type hardcover struct {
	t        *testing.T
	client   hcClient
	url      string
	books    []fakeBook
	merged   map[int]int // series into others
	editions map[string]int
	hits     []int  // what every search finds
	renamed  string // the name of every series, if set
	// asked are the names of the questions.
	asked []string
	// instead answers everything, if set.
	instead http.HandlerFunc
}

type fakeBook struct {
	id, series  int
	title       string
	position    any // nil if it has none
	merged      int
	compilation bool
	authors     string // as JSON, if not Terry Pratchett
}

var seriesNames = map[int]string{1: "Discworld", 2: "Rincewind"}

func newHardcover(t *testing.T) *hardcover {
	t.Helper()
	h := &hardcover{t: t, merged: map[int]int{}, editions: map[string]int{
		"9780804429573": 50, "9780393339819": 5},
		books: []fakeBook{
			{id: 4, series: 1, title: "Mort", position: 4},
			{id: 5, series: 1, title: "Sourcery", position: 5},
			{id: 55, series: 1, title: "SOURCERY!", position: 5},
			{id: 6, series: 1, title: "Mort & Sourcery", position: 4,
				compilation: true},
			{id: 7, series: 1, title: "Troll Bridge", position: 5.5},
			{id: 8, series: 1, title: "The Discworld Companion"},
			{id: 50, title: "Nation"},
		}}
	server := httptest.NewServer(http.HandlerFunc(h.answer))
	t.Cleanup(server.Close)
	h.url = server.URL
	h.restart()
	return h
}

// restart forgets what was asked, as another run does.
func (h *hardcover) restart() { h.client = newHCClient(h.url, "secret", 0) }

func (h *hardcover) seriesJSON(id int) map[string]any {
	name := seriesNames[id]
	if h.renamed != "" {
		name = h.renamed
	}
	return map[string]any{"id": id, "name": name,
		"canonical_id": orNull(h.merged[id]),
		"author":       map[string]any{"name": "Terry Pratchett"}}
}

func orNull(id int) any {
	if id == 0 {
		return nil
	}
	return id
}

func (h *hardcover) json(b fakeBook) map[string]any {
	authors := b.authors
	if authors == "" {
		authors = `[{"contribution": null, "author": {"name": "Terry Pratchett"}},
			{"contribution": "Illustrator", "author": {"name": "Paul Kidby"}}]`
	}
	out := map[string]any{"id": b.id, "title": b.title, "subtitle": nil,
		"description": "<p>About " + b.title + "</p>", "release_date": "1988-05-26",
		"canonical_id": orNull(b.merged), "compilation": b.compilation,
		"is_partial_book": false, "contributions": json.RawMessage(authors),
		"featured_book_series": nil}
	if b.series != 0 {
		out["featured_book_series"] = map[string]any{
			"position": b.position, "series": h.seriesJSON(b.series)}
	}
	return out
}

func slug(title string) string {
	return strings.ToLower(strings.ReplaceAll(title, " ", "-"))
}

// condition is what the questions ask for.
type condition struct {
	ID struct {
		Eq int   `json:"_eq"`
		In []int `json:"_in"`
	} `json:"id"`
	Slug struct {
		Eq string `json:"_eq"`
	} `json:"slug"`
	Or []map[string]struct {
		In []string `json:"_in"`
	} `json:"_or"`
	Series *condition `json:"series"`
}

func (c condition) allows(id int, name string) bool {
	return id == c.ID.Eq || slices.Contains(c.ID.In, id) ||
		c.Slug.Eq != "" && c.Slug.Eq == slug(name)
}

func (h *hardcover) answer(w http.ResponseWriter, r *http.Request) {
	var question struct {
		Query     string
		Variables struct{ Where condition }
	}
	err := json.NewDecoder(r.Body).Decode(&question)
	if err != nil || r.Header.Get("Authorization") != "Bearer secret" ||
		r.Method != http.MethodPost || r.URL.Path != "/graphql" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	name, _, _ := strings.Cut(strings.Fields(question.Query)[1], "(")
	h.asked = append(h.asked, name)
	if h.instead != nil {
		h.instead(w, r)
		return
	}
	where := question.Variables.Where
	list := []any{}
	field := ""
	switch name {
	case "BooksInSeries":
		field = "book_series"
		for _, b := range h.books {
			if b.series != 0 &&
				where.Series.allows(b.series, seriesNames[b.series]) {
				list = append(list, map[string]any{"position": b.position,
					"compilation": b.compilation, "book": h.json(b),
					"series": h.seriesJSON(b.series)})
			}
		}
	case "FindSeries":
		field = "series"
		for id, name := range seriesNames {
			if where.allows(id, name) {
				list = append(list, h.seriesJSON(id))
			}
		}
	case "FindBooks":
		field = "books"
		for _, b := range h.books {
			if where.allows(b.id, b.title) {
				list = append(list, h.json(b))
			}
		}
	case "BooksOfISBNs":
		field = "editions"
		for isbn, id := range h.editions {
			for _, or := range where.Or {
				if slices.Contains(or["isbn_13"].In, isbn) ||
					slices.Contains(or["isbn_10"].In, isbn) {
					list = append(list, map[string]any{
						"isbn_10": nil, "isbn_13": isbn,
						"book": map[string]any{"id": id, "canonical_id": nil}})
				}
			}
		}
	}
	var value any = list
	if name == "SearchBooks" {
		field = "search"
		value = map[string]any{"ids": h.hits, "error": nil}
	}
	assert.NoError(h.t, json.NewEncoder(w).Encode(
		map[string]any{"data": map[string]any{field: value}}))
}

// online is the kind with this server.
type online struct {
	Kind
	h *hardcover
}

func (o online) Fetch(id string, cache fetch.Cache) (core.Entry, error) {
	return o.h.client.entry(id, cache)
}

func (o online) Search(
	files []core.InputFile, text string, cache fetch.Cache,
) ([]core.Candidate, error) {
	return o.h.client.candidates(files, text, cache)
}

func (o online) Assign(
	files []core.InputFile, parts []core.Part, cache fetch.Cache,
) ([]int, []string, error) {
	return o.h.client.assign(files, parts, cache)
}

func (h *hardcover) open(root string) *core.Library {
	h.t.Helper()
	library, err := core.Open(root, map[string]core.Kind{"books": online{h: h}})
	assert.NoError(h.t, err)
	library.Scratch = h.t.TempDir()
	return library
}

func (h *hardcover) plan(
	library *core.Library, input, id string,
) (*core.Import, error) {
	read, err := library.ReadInput(input)
	if err != nil {
		return nil, err
	}
	entry, err := h.client.entry(id, library.Responses(false))
	if err != nil {
		return nil, err
	}
	draft, err := library.Match(read, entry)
	if err != nil {
		return nil, err
	}
	return draft.Plan()
}

func TestHardcoverIDs(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"hardcover:series/12":                            "hardcover:series/12",
		" book/12\n":                                     "hardcover:book/12",
		"https://hardcover.app/books/1984":               "https://hardcover.app/books/1984",
		"hardcover.app/series/Discworld?x#y":             "https://hardcover.app/series/discworld",
		"https://www.hardcover.app/books/mort/editions/": "https://hardcover.app/books/mort",
	} {
		id, err := Kind{}.ParseID(text)
		assert.NoError(t, err, "%q", text)
		assert.Equal(t, want, id)
	}
	for _, text := range []string{"", "12", "Mort", "book/0", "book/12x",
		"hardcover:author/12", "https://hardcover.app/authors/terry-pratchett",
		"https://nothardcover.app/books/mort",
		"https://example.com/hardcover.app/books/mort"} {
		_, err := Kind{}.ParseID(text)
		assert.Error(t, err, "%q", text)
	}
}

func TestOldISBNs(t *testing.T) {
	t.Parallel()
	for isbn, want := range map[string]string{
		"9780804429573": "080442957X", "9780393339819": "0393339815",
		"9791234567896": "", "": "",
	} {
		assert.Equal(t, want, isbn10(isbn))
		if want != "" {
			again, ok := tidyISBN(want)
			assert.True(t, ok, "%s", want)
			assert.Equal(t, isbn, again)
		}
	}
}

func TestEntriesForBooks(t *testing.T) {
	t.Parallel()
	h := newHardcover(t)
	get := func(id string) core.Entry {
		t.Helper()
		entry, err := h.client.entry(id, fetch.Cache{})
		assert.NoError(t, err, "%s", id)
		return entry
	}
	series := get("hardcover:series/1")
	assert.Equal(t, "hardcover:series/1", series.ID)
	assert.Equal(t, "Discworld | Terry Pratchett | series of 4 books",
		series.Description)
	assert.Equal(t, core.Fields{"series": core.Text("Discworld"),
		"series_author": core.Text("Terry Pratchett")}, series.Fields)
	var uncounted []string
	for _, part := range series.Parts {
		if part.Uncounted {
			uncounted = append(uncounted, part.ID)
		}
	}
	assert.Equal(t, []string{"55", "6"}, uncounted)
	assert.Equal(t, core.Part{ID: "7", Fields: core.Fields{
		"title":        core.Text("Troll Bridge"),
		"author":       core.List{"Terry Pratchett"},
		"series_index": core.Text("5.5"),
		"date":         core.Text("1988-05-26"),
		"description":  core.Text("<p>About Troll Bridge</p>"),
	}}, series.Parts[4])
	assert.Equal(t, series, get("https://hardcover.app/series/discworld"))
	// The page of a book in a series means the series, but its ID the book.
	assert.Equal(t, series, get("https://hardcover.app/books/mort"))
	assert.Equal(t, "hardcover:book/4", get("hardcover:book/4").ID)

	nation := get("https://hardcover.app/books/nation")
	assert.Equal(t, "hardcover:book/50", nation.ID)
	assert.Equal(t, "Nation | Terry Pratchett | 1988", nation.Description)
	assert.Equal(t, 1, len(nation.Parts))
	for _, id := range []string{"hardcover:series/9", "hardcover:book/9",
		"https://hardcover.app/books/nothing"} {
		_, err := h.client.entry(id, fetch.Cache{})
		assert.EqualError(t, err, id+" doesn't exist")
	}
}

// Librarians merge duplicates all the time.
func TestMergedEntries(t *testing.T) {
	t.Parallel()
	h := newHardcover(t)
	h.merged[2] = 1
	h.books = append(h.books, fakeBook{id: 51, title: "Nation", merged: 50},
		fakeBook{id: 52, title: "A", merged: 53},
		fakeBook{id: 53, title: "B", merged: 52})
	entry, err := h.client.entry("hardcover:series/2", fetch.Cache{})
	assert.NoError(t, err)
	assert.Equal(t, "hardcover:series/1", entry.ID)
	entry, err = h.client.entry("hardcover:book/51", fetch.Cache{})
	assert.NoError(t, err)
	assert.Equal(t, "hardcover:book/50", entry.ID)
	_, err = h.client.entry("hardcover:book/52", fetch.Cache{})
	assert.EqualError(t, err, "can't read from Hardcover: "+
		"hardcover:book/52 was merged too often")
}

func TestPeople(t *testing.T) {
	t.Parallel()
	for from, want := range map[string]core.Value{
		`[{"contribution": "Author", "author": {"name": "A"}},
		  {"contribution": "", "author": {"name": "B"}},
		  {"contribution": null, "author": {"name": "A"}}]`: core.List{"A", "B"},
		`[{"contribution": "Editor", "author": {"name": "E"}},
		  {"contribution": null, "author": {"name": "A"}}]`: core.List{"A"},
		`[{"contribution": "Editor", "author": {"name": "E"}}]`: core.List{"E"},
		`[{"contribution": "Narrator", "author": {"name": "N"}},
		  {"contribution": null, "author": null}]`: nil,
	} {
		var book hcBook
		assert.NoError(t, json.Unmarshal(
			[]byte(`{"contributions": `+from+`}`), &book))
		assert.Equal(t, want, book.part().Fields["author"], "%s", from)
	}
}

func TestFindingBooks(t *testing.T) {
	t.Parallel()
	file := func(isbn, title string) core.InputFile {
		return core.InputFile{Name: title + ".epub", Fields: core.Fields{
			"isbn": core.Text(isbn), "title": core.Text(title),
			"author": core.List{"Terry Pratchett"}}}
	}
	discworld := core.Candidate{ID: "hardcover:series/1",
		Description: "Discworld | Terry Pratchett | series with Sourcery"}
	nation := core.Candidate{ID: "hardcover:book/50",
		Description: "Nation | Terry Pratchett | 1988"}
	for name, c := range map[string]struct {
		files []core.InputFile
		text  string
		hits  []int
		want  []core.Candidate
		asked []string
	}{
		"by ISBN": {[]core.InputFile{file("978-0-393-33981-9", "x")}, "", nil,
			[]core.Candidate{discworld}, []string{"BooksOfISBNs", "FindBooks"}},
		"by title": {[]core.InputFile{file("", "Nation")}, "", []int{50, 5},
			[]core.Candidate{nation, discworld},
			[]string{"SearchBooks", "FindBooks"}},
		"by an unknown ISBN": {[]core.InputFile{file("9781401323820", "Nation")},
			"", []int{50}, []core.Candidate{nation},
			[]string{"BooksOfISBNs", "SearchBooks", "FindBooks"}},
		"by text": {[]core.InputFile{file("9780393339819", "x")},
			"Nation / Terry Pratchett", []int{50}, []core.Candidate{nation},
			[]string{"SearchBooks", "FindBooks"}},
		"nothing":     {[]core.InputFile{file("", "x")}, "", nil, nil, []string{"SearchBooks"}},
		"not a title": {[]core.InputFile{file("", "")}, "", nil, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHardcover(t)
			h.hits = c.hits
			got, err := h.client.candidates(c.files, c.text, fetch.Cache{})
			assert.NoError(t, err)
			assert.Equal(t, c.want, got)
			assert.Equal(t, c.asked, h.asked)
		})
	}
}

// The user adds what is missing, and tries again.
func TestASearchWithoutResultsIsNotCached(t *testing.T) {
	t.Parallel()
	h := newHardcover(t)
	cache := fetch.Cache{Folder: t.TempDir()}
	for range 2 {
		got, err := h.client.candidates(nil, "Nation", cache)
		assert.NoError(t, err)
		assert.Zero(t, got)
	}
	assert.Equal(t, []string{"SearchBooks", "SearchBooks"}, h.asked)
}

func TestWhichBookAFileIs(t *testing.T) {
	t.Parallel()
	h := newHardcover(t)
	entry, err := h.client.entry("hardcover:series/1", fetch.Cache{})
	assert.NoError(t, err)
	for _, c := range []struct {
		title, isbn, index string
		want               string // the ID
		doubt              bool
	}{
		{"Zauberlehrling", "9780393339819", "", "5", false},
		{"sourcery", "", "", "5", false},
		{"Sourcery: A Novel", "", "", "5", false},
		{"Mort", "", "5", "4", false},
		{"Mort & Sourcery", "", "", "6", false},
		{"Gevatter Tod", "", "4.0", "4", true},
		{"Trollbrücke", "", "5.50", "7", true},
		{"Other", "", "", "", false},
		{"", "", "", "", false},
		// Its ISBN says that it is another book, wherever its tags put it.
		{"Other", "9780804429573", "4", "", false},
	} {
		got, doubts, err := h.client.assign([]core.InputFile{{Name: "x.epub",
			Fields: core.Fields{"title": core.Text(c.title),
				"isbn": core.Text(c.isbn), "series_index": core.Text(c.index)}}},
			entry.Parts, fetch.Cache{})
		assert.NoError(t, err)
		id := ""
		if got[0] >= 0 {
			id = entry.Parts[got[0]].ID
		}
		assert.Equal(t, c.want, id, "%v", c)
		assert.Equal(t, c.doubt, len(doubts) > 0, "%v", c)
	}
	// A book that was chosen by itself can be a translation.
	got, doubts, err := h.client.assign([]core.InputFile{{Name: "x.epub",
		Fields: core.Fields{"title": core.Text("Eine Insel")}}},
		entry.Parts[:1], fetch.Cache{})
	assert.NoError(t, err)
	assert.Equal(t, []int{0}, got)
	assert.Equal(t, []string{`x.epub: matched by being the only book, but ` +
		`its title is "Eine Insel", not "Mort"`}, doubts)
}

func TestTitlesThatFitTwoBooks(t *testing.T) {
	t.Parallel()
	part := func(title string) core.Part {
		return core.Part{Fields: core.Fields{"title": core.Text(title)}}
	}
	parts := []core.Part{part("Mistborn: The Final Empire"),
		part("Mistborn: The Well of Ascension")}
	file := func(title string) core.InputFile {
		return core.InputFile{Fields: core.Fields{"title": core.Text(title)}}
	}
	assert.Equal(t, 1, byTitle(file("Mistborn: the well of ascension"), parts))
	assert.Equal(t, -1, byTitle(file("Mistborn"), parts))
	assert.Equal(t, -1, byTitle(file("Mistborn: Secret History"), parts))
}

func TestWhatHardcoverCanGetWrong(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"a wrong token": {401, `{"error": "invalid_token"}`,
			"it doesn't accept the token in HARDCOVER_TOKEN, which may have " +
				"expired. You can make one at https://hardcover.app/account/api"},
		"a token that can't": {403, `{"error": "insufficient_scope"}`,
			"the token in HARDCOVER_TOKEN may not do this. It needs the scope " +
				"read:catalog"},
		"an error": {200, `{"errors": [{"message": "no such field"}]}`,
			"no such field"},
		"nothing":     {200, `{"data": {}}`, "the response has no books"},
		"a wrong URL": {404, ``, "the server answered 404 Not Found"},
		"garbage": {200, `<html>`,
			"invalid character '<' looking for beginning of value"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHardcover(t)
			h.instead = func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				fmt.Fprint(w, c.body)
			}
			cache := fetch.Cache{Folder: t.TempDir()}
			for range 2 {
				_, err := h.client.entry("hardcover:book/50", cache)
				assert.EqualError(t, err, "can't read from Hardcover: "+c.want)
			}
			assert.Equal(t, 2, len(h.asked), "errors aren't kept")
		})
	}
	h := newHardcover(t)
	h.instead = func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"data": {"search": {"ids": null, "error": "oh no"}}}`)
	}
	_, err := h.client.candidates(nil, "x", fetch.Cache{})
	assert.EqualError(t, err, "can't read from Hardcover: oh no")
}

func sourcery(title string) contents {
	return contents{chapters: []string{title}, metadata: uid + `<dc:title>` +
		title + `</dc:title><dc:creator>T. Pratchett</dc:creator>` +
		`<dc:language>de</dc:language><dc:publisher>Kobo</dc:publisher>` +
		`<dc:source>urn:isbn:9780393339819</dc:source>`}
}

// What the edition decides stays as the file has it, and the rest is the
// book's.
func TestImportingFromHardcover(t *testing.T) {
	h := newHardcover(t)
	library, input := shop(t, map[string]contents{
		"a.epub": sourcery("Der Zauberhut"), "b.epub": {
			chapters: []string{"b"}, metadata: uid + `<dc:title>Mort</dc:title>`},
	})
	library = h.open(library.Root)
	plan, err := h.plan(library, input, "hardcover:series/1")
	assert.NoError(t, err)
	assert.Equal(t, "2 of 4 books", plan.Having)
	assert.Zero(t, plan.Absent)
	assert.Zero(t, plan.Warnings)
	item, err := plan.Run()
	assert.NoError(t, err)
	assert.Equal(t, "Terry Pratchett/Discworld", item)
	assertSettled(t, library, item)
	assert.Equal(t, []string{"04 - Mort.epub", "05 - Sourcery.epub"},
		epubs(t, library, item))
	read := func(name string) string {
		t.Helper()
		text, err := os.ReadFile(
			filepath.Join(library.Root, item, ".jeeves", name))
		assert.NoError(t, err)
		return string(text)
	}
	assert.Equal(t, `[file.'b02']
isbn = '9780393339819'
publisher = 'Kobo'
language = 'de'
`, read("overrides.toml"))
	lock := read("lock.toml")
	for _, want := range []string{"metadata = 'hardcover:series/1'",
		"[file.'b01']", "metadata_id = '4'", "metadata_id = '5'",
		"title = 'Sourcery'", "series_index = '5'"} {
		assert.Contains(t, lock, want)
	}
	overrides := read("overrides.toml")

	h.restart()
	update, err := library.Update(item, "")
	assert.NoError(t, err)
	assert.Zero(t, update.Plan)
	assert.Zero(t, update.Warnings)

	// Found by its ID, whatever else changes, and the edition stays.
	h.restart()
	h.books[1].title, h.books[1].position = "Sourcery, Again", 6
	update, err = library.Update(item, "")
	assert.NoError(t, err)
	_, err = library.Apply(update.Plan)
	assert.NoError(t, err)
	assertSettled(t, library, item)
	assert.Equal(t, []string{"04 - Mort.epub", "06 - Sourcery, Again.epub"},
		epubs(t, library, item))
	assert.Equal(t, overrides, read("overrides.toml"))
}

func epubs(t *testing.T, library *core.Library, item string) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(library.Root, item, "*.epub"))
	assert.NoError(t, err)
	for i, path := range found {
		found[i] = filepath.Base(path)
	}
	return found
}

// A book that was alone moves to its series, once it has one.
func TestABookThatJoinedASeries(t *testing.T) {
	h := newHardcover(t)
	library, input := shop(t, map[string]contents{"a.epub": plainBook("3.0")})
	library = h.open(library.Root)
	plan, err := h.plan(library, input, "https://hardcover.app/books/nation")
	assert.NoError(t, err)
	assert.Equal(t, "", plan.Having)
	item, err := plan.Run()
	assert.NoError(t, err)
	assert.Equal(t, "Terry Pratchett/Nation", item)
	assertSettled(t, library, item)

	h.restart()
	h.books[6].series, h.books[6].position = 2, 1
	update, err := library.Update(item, "hardcover:series/2")
	assert.NoError(t, err)
	assert.Contains(t, core.Render(schema, item, update.Plan.Changes, nil, true),
		"Terry Pratchett/Rincewind")
}

func TestABookOfAnotherSeries(t *testing.T) {
	h := newHardcover(t)
	library, input := shop(t, map[string]contents{"a.epub": plainBook("3.0")})
	_, err := h.plan(h.open(library.Root), input, "hardcover:series/1")
	assert.Error(t, err)
	assert.Equal(t, "files don't match hardcover:series/1\n  no match: a.epub",
		err.Error())
}
