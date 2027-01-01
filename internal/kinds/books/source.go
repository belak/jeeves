package books

// Finding books on Hardcover, and the ones that files are.

import (
	"cmp"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

var (
	idPattern  = regexp.MustCompile(`^(?:hardcover:)?(series|book)/([1-9][0-9]{0,8})$`)
	urlPattern = regexp.MustCompile(
		`(?i)^(?:https?://)?(?:www\.)?hardcover\.app/(series|books)/` +
			`([a-z0-9_-]+)(?:[/?#].*)?$`)
)

// ParseID reads the ID of a series or book, or its URL. Only Hardcover knows
// the ID for a URL, so that stays one.
func (Kind) ParseID(text string) (string, error) {
	text = strings.TrimSpace(text)
	if idPattern.MatchString(text) {
		return "hardcover:" + strings.TrimPrefix(text, "hardcover:"), nil
	}
	if found := urlPattern.FindStringSubmatch(text); found != nil {
		return strings.ToLower(
			"https://hardcover.app/" + found[1] + "/" + found[2]), nil
	}
	return "", errors.New("not a series or book on Hardcover: " + text)
}

// Identify never knows, since an ISBN has to be looked up.
func (Kind) Identify([]core.InputFile) (string, bool) { return "", false }

// SearchHelp says what can be typed to search.
func (Kind) SearchHelp() string {
	return "a Hardcover URL, or TITLE / AUTHOR to search"
}

// PartsName is what the parts of a series are.
func (Kind) PartsName() string { return "books" }

// NextKey numbers books in the order that they are added.
func (Kind) NextKey(taken []core.FileKey) core.FileKey {
	last := 0
	for _, key := range taken {
		if digits, ok := strings.CutPrefix(string(key), "b"); ok {
			if n, err := strconv.Atoi(digits); err == nil {
				last = max(last, n)
			}
		}
	}
	return core.FileKey(fmt.Sprintf("b%02d", last+1))
}

// Fetch gets a series, or a book that is an item of its own.
func (Kind) Fetch(id string, cache fetch.Cache) (core.Entry, error) {
	client, err := sharedClient()
	if err != nil {
		return core.Entry{}, err
	}
	return client.entry(id, cache)
}

func (c hcClient) entry(id string, cache fetch.Cache) (core.Entry, error) {
	if found := idPattern.FindStringSubmatch(id); found != nil {
		n, err := strconv.Atoi(found[2])
		if err != nil {
			return core.Entry{}, err
		}
		if found[1] == "series" {
			return c.series(where{"id": is(n)}, id, cache)
		}
		book, err := c.book(where{"id": is(n)}, id, cache)
		if err != nil {
			return core.Entry{}, err
		}
		return bookEntry(book), nil
	}
	found := urlPattern.FindStringSubmatch(id)
	if found == nil {
		return core.Entry{},
			errors.New("not a series or book on Hardcover: " + id)
	}
	slug := where{"slug": is(found[2])}
	if found[1] == "series" {
		return c.series(slug, id, cache)
	}
	// The page of a book in a series means its place in that.
	book, err := c.book(slug, id, cache)
	if err != nil {
		return core.Entry{}, err
	}
	if series := book.series(); series != nil {
		return c.entry(series.id(), cache)
	}
	return bookEntry(book), nil
}

// series is the one that the book is mainly in, or nil.
func (b hcBook) series() *hcSeries {
	if b.Featured == nil {
		return nil
	}
	return b.Featured.Series
}

func (s hcSeries) id() string {
	id := s.ID
	if s.CanonicalID != 0 {
		id = s.CanonicalID
	}
	return fmt.Sprintf("hardcover:series/%d", id)
}

// Search finds entries for the text, or else for what the files say: by their
// ISBNs, or by the title and author if Hardcover knows none of those.
func (Kind) Search(
	files []core.InputFile, text string, cache fetch.Cache,
) ([]core.Candidate, error) {
	client, err := sharedClient()
	if err != nil {
		return nil, err
	}
	return client.candidates(files, text, cache)
}

func (c hcClient) candidates(
	files []core.InputFile, text string, cache fetch.Cache,
) ([]core.Candidate, error) {
	var books []hcBook
	if text == "" {
		known, err := c.known(files, cache)
		if err != nil {
			return nil, err
		}
		var ids []int
		for _, id := range known {
			if id != 0 && !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		if books, err = c.books(ids, cache); err != nil {
			return nil, err
		}
		if len(books) == 0 {
			text = searchFor(files[0])
		}
	}
	if len(books) == 0 {
		// The search looks for each word in titles, series, and authors.
		text = strings.Join(strings.Fields(
			strings.Replace(text, " / ", " ", 1)), " ")
		if text == "" {
			return nil, nil
		}
		var err error
		if books, err = c.search(text, cache); err != nil {
			return nil, err
		}
	}

	type group struct {
		id     string
		series *hcSeries
		books  []hcBook
	}
	var groups []*group
	for _, book := range books {
		found := &group{id: bookEntry(book).ID, series: book.series()}
		if found.series != nil {
			found.id = found.series.id()
		}
		i := slices.IndexFunc(groups,
			func(g *group) bool { return g.id == found.id })
		if i < 0 {
			i, groups = len(groups), append(groups, found)
		}
		groups[i].books = append(groups[i].books, book)
	}
	if text == "" {
		// The series that has most of the files.
		slices.SortStableFunc(groups, func(a, b *group) int {
			return cmp.Compare(len(b.books), len(a.books))
		})
	}
	var out []core.Candidate
	for _, g := range groups {
		description := g.books[0].describe()
		if g.series != nil {
			var titles []string
			for _, book := range g.books {
				titles = append(titles, book.Title)
			}
			description = joinSet(" | ", g.series.Name,
				strings.Join(g.books[0].authors(), ", "),
				"series with "+strings.Join(titles, ", "))
		}
		out = append(out, core.Candidate{ID: g.id, Description: description})
	}
	return out, nil
}

// searchFor is what a file says it is, for a search.
func searchFor(file core.InputFile) string {
	author := ""
	if authors := list(file.Fields["author"]); len(authors) > 0 {
		author = authors[0]
	}
	title := withoutSeries(
		text(file.Fields["title"]), text(file.Fields["series"]))
	if title == "" {
		return ""
	}
	return joinSet(" ", title, author)
}

func list(value core.Value) []string {
	out, _ := value.(core.List)
	return out
}

// known returns the book that each file is by its ISBN, or 0.
func (c hcClient) known(
	files []core.InputFile, cache fetch.Cache,
) ([]int, error) {
	isbns := make([]string, len(files))
	var ask []string
	for i, file := range files {
		isbn, ok := tidyISBN(text(file.Fields["isbn"]))
		if !ok && file.Path != "" {
			var err error
			if isbn, err = uniqueISBN(file.Path); err != nil {
				return nil, err
			}
		}
		if isbns[i] = isbn; isbn != "" {
			ask = append(ask, isbn)
		}
	}
	found, err := c.isbns(ask, cache)
	if err != nil {
		return nil, err
	}
	out := make([]int, len(files))
	for i, isbn := range isbns {
		out[i] = found[isbn]
	}
	return out, nil
}

// Assign finds the book that each file is: by its ISBN, then its title, then
// its place in the series.
func (Kind) Assign(
	files []core.InputFile, parts []core.Part, cache fetch.Cache,
) ([]int, []string, error) {
	client, err := sharedClient()
	if err != nil {
		return nil, nil, err
	}
	return client.assign(files, parts, cache)
}

func (c hcClient) assign(
	files []core.InputFile, parts []core.Part, cache fetch.Cache,
) ([]int, []string, error) {
	known, err := c.known(files, cache)
	if err != nil {
		return nil, nil, err
	}
	var doubts []string
	out := make([]int, len(files))
	for i, file := range files {
		out[i] = slices.IndexFunc(parts, func(p core.Part) bool {
			return known[i] != 0 && p.ID == strconv.Itoa(known[i])
		})
		if out[i] < 0 {
			out[i] = byTitle(file, parts)
		}
		if out[i] >= 0 {
			continue
		}
		how := "its place in the series"
		// Unless it is known to be another book.
		if known[i] == 0 {
			out[i] = byIndex(file, parts)
		}
		if out[i] < 0 && len(files) == 1 && len(parts) == 1 {
			how, out[i] = "being the only book", 0
		}
		if out[i] >= 0 {
			doubts = append(doubts, fmt.Sprintf(
				"%s: matched by %s, but its title is %q, not %q", file.Name,
				how, text(file.Fields["title"]),
				text(parts[out[i]].Fields["title"])))
		}
	}
	return out, doubts, nil
}

// only returns the one part that fits, or -1. If several do, one that counts
// is meant, and not an omnibus or a duplicate.
func only(parts []core.Part, fits func(core.Part) bool) int {
	for _, counted := range []bool{true, false} {
		found := -1
		for i, part := range parts {
			if part.Uncounted == counted || !fits(part) {
				continue
			}
			if found >= 0 {
				return -1
			}
			found = i
		}
		if found >= 0 {
			return found
		}
	}
	return -1
}

// byTitle compares titles without their case and punctuation. A subtitle can
// be in the title, or missing, on one of the two sides.
func byTitle(file core.InputFile, parts []core.Part) int {
	title := func(fields core.Fields, series string) (whole, short string) {
		whole = withoutSeries(text(fields["title"]), series)
		short, _, _ = strings.Cut(whole, ": ")
		return letters(whole), letters(short)
	}
	whole, short := title(file.Fields, text(file.Fields["series"]))
	if whole == "" {
		return -1
	}
	for _, fits := range []func(core.Part) bool{
		func(p core.Part) bool {
			other, _ := title(p.Fields, "")
			return other == whole
		},
		func(p core.Part) bool {
			other, otherShort := title(p.Fields, "")
			return other == short || otherShort == whole
		},
	} {
		if i := only(parts, fits); i >= 0 {
			return i
		}
	}
	return -1
}

func byIndex(file core.InputFile, parts []core.Part) int {
	index := tidyIndex(text(file.Fields["series_index"]))
	if index == "" {
		return -1
	}
	return only(parts, func(p core.Part) bool {
		return text(p.Fields["series_index"]) == index
	})
}

// letters leaves only the letters and digits of a title, without accents.
func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, norm.NFKD.String(s))
}
