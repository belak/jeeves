package books

// The parts of Hardcover's GraphQL API that books need.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

const (
	tokenName = "HARDCOVER_TOKEN"
	tokenPage = "https://hardcover.app/account/api"
	burst     = 10
	// maxMoves is how often an entry can have been merged into another.
	maxMoves = 5
)

// Each question has one field at the top, since each of those counts as a
// request. They go no deeper than the examples in Hardcover's documentation,
// which plans to limit that.
const (
	bookFields = `id title subtitle description release_date canonical_id ` +
		`compilation is_partial_book ` +
		`contributions { contribution author { name } }`
	seriesFields = `series { id name canonical_id author { name } }`

	booksInSeries = `query BooksInSeries($where: book_series_bool_exp!) {
  book_series(where: $where,
    order_by: [{position: asc_nulls_last}, {book: {users_count: desc}}]) {
    position compilation ` + seriesFields + ` book { ` + bookFields + ` }
  }
}`
	findSeries = `query FindSeries($where: series_bool_exp!) {
  series(where: $where, limit: 1) { id canonical_id }
}`
	findBooks = `query FindBooks($where: books_bool_exp!) {
  books(where: $where, limit: 50) {
    ` + bookFields + `
    featured_book_series { position ` + seriesFields + ` }
  }
}`
	booksOfISBNs = `query BooksOfISBNs($where: editions_bool_exp!) {
  editions(where: $where) { isbn_10 isbn_13 book { id canonical_id } }
}`
	searchBooks = `query SearchBooks($query: String!) {
  search(query: $query, query_type: "Book", per_page: 10) { ids error }
}`
)

// where is a condition, as in {"id": {"_eq": 1}}.
type where map[string]any

type hcContribution struct {
	// Contribution is the role. It is empty for most authors.
	Contribution string `json:"contribution"`
	Author       *struct {
		Name string `json:"name"`
	} `json:"author"`
}

type hcBook struct {
	ID            int              `json:"id"`
	Title         string           `json:"title"`
	Subtitle      string           `json:"subtitle"`
	Description   string           `json:"description"`
	ReleaseDate   string           `json:"release_date"`
	CanonicalID   int              `json:"canonical_id"`
	Compilation   bool             `json:"compilation"`
	Partial       bool             `json:"is_partial_book"`
	Contributions []hcContribution `json:"contributions"`
	// Featured is the series that the book is mainly in.
	Featured *hcPlace `json:"featured_book_series"`
	// former are the IDs of books that were merged into it.
	former []string
}

type hcSeries struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	CanonicalID int    `json:"canonical_id"`
	Author      *struct {
		Name string `json:"name"`
	} `json:"author"`
}

// hcPlace is a book's place in a series.
type hcPlace struct {
	Position    *float64  `json:"position"`
	Compilation bool      `json:"compilation"`
	Series      *hcSeries `json:"series"`
	Book        *hcBook   `json:"book"`
}

type hcEdition struct {
	ISBN10 string  `json:"isbn_10"`
	ISBN13 string  `json:"isbn_13"`
	Book   *hcBook `json:"book"`
}

// hcFound is what a search gives.
type hcFound struct {
	IDs   []int  `json:"ids"`
	Error string `json:"error"`
}

// hcClient asks Hardcover.
type hcClient struct{ *fetch.Client }

// sharedClient is what the whole process uses, which is what limits the
// requests.
var sharedClient = sync.OnceValues(func() (hcClient, error) {
	url, every, err := hcServer()
	if err != nil {
		return hcClient{}, hcError(err)
	}
	token := strings.TrimSpace(os.Getenv(tokenName))
	// As it is in the header, which is easily copied whole.
	if len(token) > 7 && strings.EqualFold(token[:7], "bearer ") {
		token = strings.TrimSpace(token[7:])
	}
	if token == "" {
		return hcClient{}, hcError(errors.New(tokenName +
			" isn't set. You can make a token at " + tokenPage))
	}
	return newHCClient(url, token, every), nil
})

func newHCClient(url, token string, every time.Duration) hcClient {
	return hcClient{fetch.New(fetch.Source{Name: "hardcover", URL: url,
		Token: token, Every: every, Burst: burst, Daily: true})}
}

func hcError(err error) error {
	return fmt.Errorf("can't read from Hardcover: %w", err)
}

// ask sends a question, and returns the list that is the answer, or a single
// value as a list. One without anything useful isn't cached, since the user may
// add what is missing.
func ask[T any](
	c hcClient, cache fetch.Cache, question, field string, variables where,
	useful func(T) bool,
) ([]T, error) {
	body, err := json.Marshal(map[string]any{
		"query": question, "variables": variables})
	if err != nil {
		return nil, hcError(err)
	}
	answer, err := c.Post("graphql", body, cache, func(answer []byte) bool {
		out, err := readAnswer[T](answer, field)
		return err == nil && slices.ContainsFunc(out, useful)
	})
	var status *fetch.StatusError
	if errors.As(err, &status) {
		switch status.Code {
		case http.StatusUnauthorized:
			err = errors.New("it doesn't accept the token in " + tokenName +
				", which may have expired. You can make one at " + tokenPage)
		case http.StatusForbidden:
			err = errors.New("the token in " + tokenName +
				" may not do this. It needs the scope read:catalog")
		}
	}
	if err == nil && answer == nil {
		err = &fetch.StatusError{Code: http.StatusNotFound}
	}
	if err != nil {
		return nil, hcError(err)
	}
	return readAnswer[T](answer, field)
}

func anything[T any](T) bool { return true }

// readAnswer reads a field. GraphQL reports errors in an answer that is
// otherwise fine.
func readAnswer[T any](answer []byte, field string) ([]T, error) {
	var out struct {
		Data   map[string]json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(answer, &out); err != nil {
		return nil, hcError(err)
	}
	if len(out.Errors) > 0 {
		return nil, hcError(errors.New(out.Errors[0].Message))
	}
	value, ok := out.Data[field]
	if !ok {
		return nil, hcError(errors.New("the response has no " + field))
	}
	if !bytes.HasPrefix(value, []byte("[")) {
		value = slices.Concat([]byte("["), value, []byte("]"))
	}
	var list []T
	if err := json.Unmarshal(value, &list); err != nil {
		return nil, hcError(err)
	}
	return list, nil
}

func is(value any) where { return where{"_eq": value} }

// series gets the entry for a series. name is what to call it if there is none.
func (c hcClient) series(
	condition where, name string, cache fetch.Cache,
) (core.Entry, error) {
	for range maxMoves {
		places, err := ask[hcPlace](c, cache, booksInSeries, "book_series",
			where{"where": where{"series": condition}}, anything)
		if err != nil {
			return core.Entry{}, err
		}
		moved := 0
		if len(places) > 0 && places[0].Series != nil {
			if moved = places[0].Series.CanonicalID; moved == 0 {
				return seriesEntry(places), nil
			}
		} else {
			// One that was merged into another can have no books left.
			found, err := ask[hcSeries](c, cache, findSeries, "series",
				where{"where": condition}, anything)
			if err != nil {
				return core.Entry{}, err
			}
			if len(found) > 0 {
				moved = found[0].CanonicalID
			}
		}
		if moved == 0 {
			return core.Entry{}, &core.NoEntryError{ID: name}
		}
		condition = where{"id": is(moved)}
	}
	return core.Entry{}, hcError(errors.New(name + " was merged too often"))
}

// book gets a book, or the one that it was merged into.
func (c hcClient) book(
	condition where, name string, cache fetch.Cache,
) (hcBook, error) {
	var former []string
	for range maxMoves {
		found, err := ask[hcBook](c, cache, findBooks, "books",
			where{"where": condition}, anything)
		if err != nil {
			return hcBook{}, err
		}
		if len(found) == 0 {
			return hcBook{}, &core.NoEntryError{ID: name}
		}
		if found[0].CanonicalID == 0 {
			found[0].former = former
			return found[0], nil
		}
		former = append(former, strconv.Itoa(found[0].ID))
		condition = where{"id": is(found[0].CanonicalID)}
	}
	return hcBook{}, hcError(errors.New(name + " was merged too often"))
}

// books gets several books, in the order of their IDs.
func (c hcClient) books(ids []int, cache fetch.Cache) ([]hcBook, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	found, err := ask[hcBook](c, cache, findBooks, "books",
		where{"where": where{"id": where{"_in": ids}}}, anything)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(found, func(a, b hcBook) int {
		return slices.Index(ids, a.ID) - slices.Index(ids, b.ID)
	})
	return found, nil
}

// isbns finds the books that have these ISBNs, by ISBN-13.
func (c hcClient) isbns(
	isbns []string, cache fetch.Cache,
) (map[string]int, error) {
	out := map[string]int{}
	if len(isbns) == 0 {
		return out, nil
	}
	isbns = slices.Compact(slices.Sorted(slices.Values(isbns)))
	short := []string{}
	for _, isbn := range isbns {
		if old := isbn10(isbn); old != "" {
			short = append(short, old)
		}
	}
	found, err := ask(c, cache, booksOfISBNs, "editions", where{"where": where{"_or": []where{
		{"isbn_13": where{"_in": isbns}}, {"isbn_10": where{"_in": short}},
	}}}, anything[hcEdition])
	if err != nil {
		return nil, err
	}
	for _, edition := range found {
		if edition.Book == nil {
			continue
		}
		id := edition.Book.ID
		if edition.Book.CanonicalID != 0 {
			id = edition.Book.CanonicalID
		}
		for _, isbn := range []string{edition.ISBN13, edition.ISBN10} {
			if tidied, ok := tidyISBN(isbn); ok {
				out[tidied] = id
			}
		}
	}
	return out, nil
}

// isbn10 is the old form of an ISBN-13, if it has one.
func isbn10(isbn string) string {
	digits, ok := strings.CutPrefix(isbn, "978")
	if !ok || len(digits) != 10 {
		return ""
	}
	sum := 0
	for i, c := range digits[:9] {
		sum += (10 - i) * int(c-'0')
	}
	check := (11 - sum%11) % 11
	if check == 10 {
		return digits[:9] + "X"
	}
	return digits[:9] + strconv.Itoa(check)
}

// search finds books by what the user or a file calls them, the best first.
func (c hcClient) search(text string, cache fetch.Cache) ([]hcBook, error) {
	found, err := ask(c, cache, searchBooks, "search", where{"query": text},
		func(f hcFound) bool { return f.Error == "" && len(f.IDs) > 0 })
	if err != nil || len(found) == 0 {
		return nil, err
	}
	if found[0].Error != "" {
		return nil, hcError(errors.New(found[0].Error))
	}
	return c.books(found[0].IDs, cache)
}

// people are the names of those with a role, or of the authors.
func (b hcBook) people(role string) []string {
	var out []string
	for _, c := range b.Contributions {
		is := strings.EqualFold(c.Contribution, role) ||
			role == "author" && c.Contribution == ""
		if is && c.Author != nil && c.Author.Name != "" &&
			!slices.Contains(out, c.Author.Name) {
			out = append(out, c.Author.Name)
		}
	}
	return out
}

func (b hcBook) authors() []string {
	if authors := b.people("author"); len(authors) > 0 {
		return authors
	}
	return b.people("editor")
}

// part is the book as a part of an entry.
func (b hcBook) part() core.Part {
	fields := core.Fields{}
	put := func(name, value string) {
		if value != "" {
			fields[name] = core.Text(value)
		}
	}
	put("title", b.Title)
	put("subtitle", b.Subtitle)
	put("description", b.Description)
	if core.IsDate(b.ReleaseDate) {
		put("date", b.ReleaseDate)
	}
	if authors := b.authors(); len(authors) > 0 {
		fields["author"] = core.List(authors)
	}
	return core.Part{ID: strconv.Itoa(b.ID), Fields: fields, Former: b.former,
		Uncounted: b.Compilation || b.Partial}
}

// seriesEntry makes an entry of a series. Of several books in one place, only
// the most popular one counts, since the others are mostly duplicates.
func seriesEntry(places []hcPlace) core.Entry {
	series := places[0].Series
	out := core.Entry{ID: fmt.Sprintf("hardcover:series/%d", series.ID),
		Fields: core.Fields{"series": core.Text(series.Name)}}
	author := ""
	if series.Author != nil {
		author = series.Author.Name
	}
	former := map[int][]string{}
	for _, place := range places {
		if book := place.Book; book != nil && book.CanonicalID != 0 {
			former[book.CanonicalID] = append(
				former[book.CanonicalID], strconv.Itoa(book.ID))
		}
	}
	seen, taken := map[int]bool{}, map[float64]bool{}
	count := 0
	for _, place := range places {
		book := place.Book
		if book == nil || book.CanonicalID != 0 || seen[book.ID] {
			continue
		}
		seen[book.ID] = true
		part := book.part()
		part.Former = former[book.ID]
		part.Uncounted = part.Uncounted || place.Compilation
		if place.Position != nil {
			part.Fields["series_index"] = core.Text(
				strconv.FormatFloat(*place.Position, 'f', -1, 64))
			part.Uncounted = part.Uncounted || taken[*place.Position]
			if !part.Uncounted {
				taken[*place.Position] = true
			}
		}
		if !part.Uncounted {
			count++
		}
		if authors := book.authors(); author == "" && len(authors) > 0 {
			author = authors[0]
		}
		out.Parts = append(out.Parts, part)
	}
	if author != "" {
		out.Fields["series_author"] = core.Text(author)
	}
	out.Description = joinSet(" | ", series.Name, author,
		"series of "+core.Count(count, "book"))
	return out
}

func bookEntry(book hcBook) core.Entry {
	return core.Entry{ID: fmt.Sprintf("hardcover:book/%d", book.ID),
		Description: book.describe(), Fields: core.Fields{},
		Parts: []core.Part{book.part()}}
}

// describe gives the title, authors, and year.
func (b hcBook) describe() string {
	return joinSet(" | ", b.Title, strings.Join(b.authors(), ", "),
		b.ReleaseDate[:min(4, len(b.ReleaseDate))])
}

// joinSet joins the parts that aren't empty.
func joinSet(separator string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool {
		return part == ""
	}), separator)
}
