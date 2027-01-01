package books

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func TestDefaultConfigNamesTheKind(t *testing.T) {
	t.Parallel()
	assert.Contains(t, Kind{}.DefaultConfig(), `kind = "books"`)
}

func tidied(t *testing.T, series string, fields core.Fields) (
	core.Fields, []core.Warning,
) {
	t.Helper()
	item, warnings, err := Kind{}.Normalize(core.Item{
		Fields: core.Fields{"series": core.Text(series)},
		Files:  []core.File{{Key: "b01", Fields: fields}}}, nil)
	assert.NoError(t, err)
	return item.Files[0].Fields, warnings
}

func TestTidyUpRules(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ field, from, want string }{
		{"isbn", "9780393339819", "9780393339819"},
		{"isbn", "978-0-393-33981-9", "9780393339819"},
		{"isbn", "1401323820", "9781401323820"},
		{"isbn", "0 8044 2957 x", "9780804429573"},
		{"series_index", "2.0", "2"},
		{"series_index", "02.50", "2.5"},
		{"series_index", "0", "0"},
		{"series_index", "10", "10"},
		{"series_index", "1-3", "1-3"},
		{"title", "Sourcery (Discworld, #5)", "Sourcery"},
		{"title", "Sourcery (Discworld #5)", "Sourcery"},
		{"title", "Sourcery [discworld Book 5.5]", "Sourcery"},
		{"title", "Sourcery (The Discworld Series)", "Sourcery"},
		{"title", "Sourcery (Discworld)", "Sourcery"},
		{"title", "Sourcery (Rincewind, #3)", "Sourcery (Rincewind, #3)"},
		{"title", "Sourcery (Discworld Companion)", "Sourcery (Discworld Companion)"},
		{"title", "(Discworld)", "(Discworld)"},
		{"description", "<p>One &amp; <i>two</i>.</p>\n<p>Three<br/>four</p>",
			"One & two.\n\nThree\nfour"},
		{"description", " AT&T, 1 < 2\n\n\nand  more ", "AT&T, 1 < 2\n\nand more"},
	} {
		got, warnings := tidied(t, "Discworld",
			core.Fields{c.field: core.Text(c.from)})
		assert.Equal(t, core.Fields{c.field: core.Text(c.want)}, got, "%s", c.from)
		assert.Zero(t, warnings, "%s", c.from)
	}
	got, _ := tidied(t, "The Expanse",
		core.Fields{"title": core.Text("Leviathan Wakes (Expanse, 1)")})
	assert.Equal(t, core.Fields{"title": core.Text("Leviathan Wakes")}, got)
	got, _ = tidied(t, "", core.Fields{"title": core.Text("Nation (1)")})
	assert.Equal(t, core.Fields{"title": core.Text("Nation (1)")}, got)
}

func TestAWrongISBNIsDropped(t *testing.T) {
	t.Parallel()
	for _, isbn := range []string{"9780393339818", "1401323821", "12345",
		"1230000000000"} {
		got, warnings := tidied(t, "", core.Fields{"isbn": core.Text(isbn)})
		assert.Equal(t, core.Fields{}, got)
		assert.Equal(t, []core.Warning{{File: "b01", Field: "isbn",
			Text: isbn + " isn't a valid ISBN, so it is left out"}}, warnings)
	}
}

func TestPositionsSort(t *testing.T) {
	t.Parallel()
	for index, want := range map[string]core.Value{
		"2": core.Text("02"), "2.5": core.Text("02.5"), "2.0": core.Text("02"),
		"12": core.Text("12"), "100": core.Text("100"), "0.5": core.Text("00.5"),
		"1-3": core.Text("1-3"), "": nil,
	} {
		item := Kind{}.Derive(core.Item{
			Fields: core.Fields{"series": core.Text("S")},
			Files: []core.File{{Fields: core.Fields{
				"series_index": core.Text(index)}}}})
		assert.Equal(t, want, item.Files[0].Fields["position"], "%s", index)
	}
}

// EPUBs don't keep extra white space, so a field with some would never settle.
func TestWhiteSpaceIsTidied(t *testing.T) {
	t.Parallel()
	item, _, err := Kind{}.Normalize(core.Item{
		Fields: core.Fields{"series": core.Text(" The\u00a0 Series")},
		Files: []core.File{{Fields: core.Fields{
			"title":  core.Text("A\n B "),
			"author": core.List{"C  D", "E"}}}}}, nil)
	assert.NoError(t, err)
	assert.Equal(t, core.Fields{"series": core.Text("The Series")}, item.Fields)
	assert.Equal(t, core.Fields{"title": core.Text("A B"),
		"author": core.List{"C D", "E"}}, item.Files[0].Fields)
}

func TestSortNamesOfOtherAuthorsAreDropped(t *testing.T) {
	t.Parallel()
	for name, authors := range map[string]core.List{
		"more": {"A", "B"}, "none": {}} {
		item := Kind{}.Derive(core.Item{
			Fields: core.Fields{"author_sort": core.List{"Z"}},
			Files:  []core.File{{Fields: core.Fields{"author": authors}}}})
		assert.Zero(t, item.Value(&item.Files[0], "author_sort"), "%s", name)
	}
	item := Kind{}.Derive(core.Item{Fields: core.Fields{},
		Files: []core.File{{Fields: core.Fields{
			"author": core.List{"A"}, "author_sort": core.List{"Z"}}}}})
	assert.Equal[core.Value](t, core.List{"Z"},
		item.Files[0].Fields["author_sort"])
}

const (
	series = `version = 1
metadata = 'none'

[item]
series = 'Discworld'
series_author = 'Terry Pratchett'

[file.'b01']
name = 'one.epub'
hash = '%ONE'
title = 'Sourcery (Discworld, #5)'
author = ['Terry Pratchett']
series_index = '5.0'
isbn = '9780393339818'

[file.'b02']
name = 'two.epub'
hash = '%TWO'
id = '` + id + `'
title = 'A Story'
author = ['Terry Pratchett', 'Neil Gaiman']
series_index = '2.5'
`
	single = `version = 1
metadata = 'none'

[file.'b01']
name = 'one.epub'
hash = '%ONE'
title = 'Nation'
author = ['Terry Pratchett', 'Someone']
date = '2008-09-30'
`
)

// shelve makes a library with an item in the folder x, whose lockfile is this.
// It is the first book of both, and the second too if it names it.
func shelve(t *testing.T, lock, overrides string) *core.Library {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	root, err := filepath.EvalSymlinks(t.TempDir())
	assert.NoError(t, err)
	kinds := map[string]core.Kind{"books": Kind{}}
	_, err = core.Init(root, "books", kinds)
	assert.NoError(t, err)
	text := lock
	for name, c := range map[string]contents{
		"one": {chapters: []string{"one"},
			metadata: `<dc:title>Old</dc:title><dc:rights>Mine</dc:rights>`},
		"two": {chapters: []string{"two"},
			metadata: `<dc:title>A Story</dc:title>`},
	} {
		if !strings.Contains(lock, name+".epub") {
			continue
		}
		write(t, filepath.Join(root, "x", name+".epub"), c)
		text = strings.ReplaceAll(text, "%"+strings.ToUpper(name),
			string(textHash(name)))
	}
	save := func(name, text string) {
		path := filepath.Join(root, "x/.jeeves", name)
		assert.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		assert.NoError(t, os.WriteFile(path, []byte(text), 0o644))
	}
	save("lock.toml", text)
	if overrides != "" {
		save("overrides.toml", overrides)
	}
	library, err := core.Open(root, kinds)
	assert.NoError(t, err)
	return library
}

// names lists where a plan puts a book and its files.
func names(t *testing.T, library *core.Library) []string {
	t.Helper()
	plan, err := library.Plan("x")
	assert.NoError(t, err)
	var out []string
	for _, change := range plan.Changes {
		if rename, ok := change.(core.Rename); ok {
			out = append(out, rename.To)
		}
	}
	return out
}

func TestASeriesIsAnItem(t *testing.T) {
	library := shelve(t, series, "")
	plan, err := library.Plan("x")
	assert.NoError(t, err)
	assert.Equal(t, []string{
		"b01: 9780393339818 isn't a valid ISBN, so it is left out"}, plan.Warnings)
	review := core.Render(Kind{}.Schema(), "x", plan.Changes, nil, true)
	assert.Equal(t, `x
  series:
    + Discworld
  folder:
    - x
    + Terry Pratchett/Discworld
  b01, b02 id:
    + added
  b01 title:
    - Old
    + Sourcery
  b01 author:
    + Terry Pratchett
  b01 series_index:
    + 5
  b01 dc:rights:
    - Mine
  b01 filename:
    - one.epub
    + 05 - Sourcery.epub
  b02 author:
    + Terry Pratchett
    + Neil Gaiman
  b02 series_index:
    + 2.5
  b02 filename:
    - two.epub
    + 02.5 - A Story.epub

12 changes
`, review)
}

func TestNamesOfBooks(t *testing.T) {
	for name, c := range map[string]struct {
		lock, overrides string
		want            []string
	}{
		"a book without a series": {single, "",
			[]string{"Terry Pratchett/Nation", "Nation.epub"}},
		"another author for the folder": {single,
			"[item]\nseries_author = \"Pratchett\"\n",
			[]string{"Pratchett/Nation", "Nation.epub"}},
		"an overridden title and author": {single,
			"[item]\nauthor = [\"Pterry\"]\n[file.b01]\ntitle = \"Nation!\"\n",
			[]string{"Pterry/Nation!", "Nation!.epub"}},
		"a book taken out of its series": {series[:strings.Index(
			series, "[file.'b02']")],
			"[item]\nseries = \"\"\n",
			[]string{"Terry Pratchett/Sourcery", "Sourcery.epub"}},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, c.want, names(t, shelve(t, c.lock, c.overrides)))
		})
	}
}

func TestABookOutOfItsSeriesHasNoPlaceInIt(t *testing.T) {
	t.Parallel()
	item := Kind{}.Derive(core.Item{
		Fields: core.Fields{"series": core.List{}},
		Files: []core.File{{Fields: core.Fields{
			"title": core.Text("T"), "series_index": core.Text("5")}}}})
	assert.Equal(t, core.Fields{"title": core.Text("T")}, item.Files[0].Fields)
}

func TestAMissingSeriesAuthorIsSaidPlainly(t *testing.T) {
	_, err := shelve(t, series, "[item]\nseries_author = \"\"\n").Plan("x")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "b01: series_author is missing")
}

// The text says which book a file is, unless it has the right ID.
func TestAnotherBookIsRefused(t *testing.T) {
	library := shelve(t, series, "")
	path := filepath.Join(library.Root, "x/two.epub")
	marked := contents{chapters: []string{"two, revised"},
		metadata: uid + `<dc:identifier>jeeves:` + id + `</dc:identifier>`}
	write(t, path, marked)
	plan, err := library.Plan("x")
	assert.NoError(t, err)
	assert.Contains(t, core.Render(Kind{}.Schema(), "x", plan.Changes, nil, true),
		"b02 content:\n    + edited outside jeeves\n")

	marked.metadata = uid
	write(t, path, marked)
	_, err = library.Plan("x")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "content doesn't match the lockfile")
}
