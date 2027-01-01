package books

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func titled(title string) contents {
	return contents{chapters: []string{title}, metadata: uid +
		`<dc:title>` + title + `</dc:title><dc:creator>T. Pratchett` +
		`</dc:creator><dc:language>de</dc:language>`}
}

// discworld is a library with Mort, as an item of the series.
func discworld(t *testing.T) (*hardcover, *core.Library, string) {
	t.Helper()
	h := newHardcover(t)
	library, input := shop(t, map[string]contents{"a.epub": titled("Mort")})
	library = h.open(library.Root)
	plan, err := h.plan(library, input, "hardcover:series/1")
	assert.NoError(t, err)
	assert.False(t, plan.Adds)
	item, err := plan.Run()
	assert.NoError(t, err)
	return h, library, item
}

func folderOf(t *testing.T, books map[string]contents) string {
	t.Helper()
	folder := t.TempDir()
	for name, c := range books {
		write(t, filepath.Join(folder, name), c)
	}
	return folder
}

func itemFile(t *testing.T, library *core.Library, item, name string) string {
	t.Helper()
	text, err := os.ReadFile(
		filepath.Join(library.Root, item, ".jeeves", name))
	assert.NoError(t, err)
	return string(text)
}

// keep adds a book that Hardcover doesn't have.
func keep(t *testing.T, library *core.Library, item, title string) {
	t.Helper()
	read, err := library.ReadInput(
		folderOf(t, map[string]contents{"x.epub": titled(title)}))
	assert.NoError(t, err)
	assert.NoError(t, library.AddTo(read, item))
	draft, err := library.Unmatched(read)
	assert.NoError(t, err)
	plan, err := draft.Plan()
	assert.NoError(t, err)
	_, err = plan.Run()
	assert.NoError(t, err)
}

func TestAddingABookToItsSeries(t *testing.T) {
	h, library, item := discworld(t)
	plan, err := h.plan(library,
		folderOf(t, map[string]contents{"x.epub": sourcery("Sourcery")}),
		"hardcover:series/1")
	assert.NoError(t, err)
	assert.True(t, plan.Adds)
	assert.Equal(t, item, plan.Target)
	assert.Equal(t, "2 of 4 books", plan.Having)
	assert.Zero(t, plan.Warnings)
	_, err = plan.Run()
	assert.NoError(t, err)
	assertSettled(t, library, item)
	assert.Equal(t, []string{"04 - Mort.epub", "05 - Sourcery.epub"},
		epubs(t, library, item))
	assert.Equal(t, `[file.'b01']
language = 'de'

[file.'b02']
isbn = '9780393339819'
publisher = 'Kobo'
language = 'de'
`, itemFile(t, library, item, "overrides.toml"))
	assert.Contains(t, itemFile(t, library, item, "lock.toml"),
		"metadata_id = '5'")

	// Another edition of it has other text.
	again := sourcery("Der Zauberhut")
	_, err = h.plan(library, folderOf(t, map[string]contents{"y.epub": again}),
		"hardcover:series/1")
	assert.Error(t, err)
	assert.Contains(t, err.Error(),
		"already in the library: Terry Pratchett/Discworld/05 - Sourcery.epub")
}

func TestABookThatHardcoverDoesNotHave(t *testing.T) {
	h, library, item := discworld(t)
	keep(t, library, item, "Fan Fiction")
	assertSettled(t, library, item)
	assert.Equal(t, []string{"04 - Mort.epub", "Fan Fiction.epub"},
		epubs(t, library, item))
	assert.Contains(t, itemFile(t, library, item, "overrides.toml"),
		"[file.'b02']\ntitle = 'Fan Fiction'\nauthor = ['T. Pratchett']\n")
	lock := itemFile(t, library, item, "lock.toml")
	assert.Contains(t, lock, "metadata = 'hardcover:series/1'")

	h.restart()
	h.books[0].title = "Mort!"
	update, err := library.Update(item, "")
	assert.NoError(t, err)
	assert.Zero(t, update.Warnings)
	_, err = library.Apply(update.Plan)
	assert.NoError(t, err)
	assert.Equal(t, []string{"04 - Mort!.epub", "Fan Fiction.epub"},
		epubs(t, library, item))

	// Once Hardcover has it, choosing the entry again finds it.
	h.restart()
	h.books = append(h.books,
		fakeBook{id: 99, series: 1, title: "Fan Fiction", position: 50})
	update, err = library.Update(item, "hardcover:series/1")
	assert.NoError(t, err)
	_, err = library.Apply(update.Plan)
	assert.NoError(t, err)
	assert.Contains(t, itemFile(t, library, item, "lock.toml"),
		"metadata_id = '99'")
}

// One book that is gone doesn't stop the update of the others, and isn't taken
// for what is now in its place.
func TestABookThatLeftItsSeries(t *testing.T) {
	h, library, item := discworld(t)
	h.restart()
	h.books[0] = fakeBook{id: 77, series: 1, title: "Other", position: 4}
	update, err := library.Update(item, "")
	assert.NoError(t, err)
	assert.Zero(t, update.Plan)
	assert.Equal(t, []string{"hardcover:series/1 no longer has 04 - Mort.epub, " +
		"so that stays as it is"}, update.Warnings)
}

func TestABookThatWasMerged(t *testing.T) {
	h, library, item := discworld(t)
	h.restart()
	h.books[0].merged = 77
	h.books = append(h.books,
		fakeBook{id: 77, series: 1, title: "Mort, Again", position: 4})
	update, err := library.Update(item, "")
	assert.NoError(t, err)
	assert.Zero(t, update.Warnings)
	_, err = library.Apply(update.Plan)
	assert.NoError(t, err)
	assert.Equal(t, []string{"04 - Mort, Again.epub"}, epubs(t, library, item))
	assert.Contains(t, itemFile(t, library, item, "lock.toml"),
		"metadata_id = '77'")
}

func TestWhatAddingSaysAboutTheSeries(t *testing.T) {
	h, library, item := discworld(t)
	h.restart()
	h.renamed = "The Discworld"
	// What was fetched for the first book is kept for a day.
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	library = h.open(library.Root)
	plan, err := h.plan(library,
		folderOf(t, map[string]contents{"x.epub": sourcery("Sourcery")}),
		"hardcover:series/1")
	assert.NoError(t, err)
	assert.Equal(t, []string{"the metadata of " + item +
		" itself has changed, which `jeeves update` gets"}, plan.Warnings)
	assert.Equal(t, item, plan.Target)
}

// A book of the series that is an item of its own can still become the series.
func TestASeriesThatHasABookElsewhere(t *testing.T) {
	h := newHardcover(t)
	library, input := shop(t, map[string]contents{"a.epub": titled("Mort")})
	library = h.open(library.Root)
	plan, err := h.plan(library, input, "hardcover:book/4")
	assert.NoError(t, err)
	item, err := plan.Run()
	assert.NoError(t, err)
	more := folderOf(t, map[string]contents{"x.epub": sourcery("Sourcery")})
	plan, err = h.plan(library, more, "hardcover:series/1")
	assert.NoError(t, err)
	assert.Equal(t, []string{item + " is of hardcover:series/1 too. To have " +
		"them in one item, stop here and run `jeeves update --metadata " +
		"hardcover:series/1` on that first"}, plan.Warnings)

	update, err := library.Update(item, "hardcover:series/1")
	assert.NoError(t, err)
	item, err = library.Apply(update.Plan)
	assert.NoError(t, err)
	plan, err = h.plan(library, more, "hardcover:series/1")
	assert.NoError(t, err)
	assert.Zero(t, plan.Warnings)
	assert.Equal(t, item, plan.Target)
	_, err = plan.Run()
	assert.NoError(t, err)
	assertSettled(t, library, item)
	assert.Equal(t, 2, len(epubs(t, library, item)))
}

// What an import that was cut short put in place is taken, if converting the
// book again gives the same.
func TestAConvertedBookThatWasLeftBehind(t *testing.T) {
	_, library, item := discworld(t)
	fakeCalibre(t, "")
	input := folderOf(t, map[string]contents{"x.kepub.epub": kepubBook("3.0")})
	add := func() error {
		t.Helper()
		read, err := library.ReadInput(input)
		assert.NoError(t, err)
		assert.NoError(t, library.AddTo(read, item))
		draft, err := library.Unmatched(read)
		assert.NoError(t, err)
		plan, err := draft.Plan()
		if err != nil {
			return err
		}
		assert.Equal(t, 1, len(plan.Transforms))
		_, err = plan.Run()
		return err
	}
	lock := itemFile(t, library, item, "lock.toml")
	overrides := itemFile(t, library, item, "overrides.toml")
	restore := func() {
		t.Helper()
		for name, text := range map[string]string{
			"lock.toml": lock, "overrides.toml": overrides} {
			assert.NoError(t, os.WriteFile(filepath.Join(
				library.Root, item, ".jeeves", name), []byte(text), 0o600))
		}
	}
	assert.NoError(t, add())
	book := filepath.Join(library.Root, item, "Nation.epub")
	left, err := os.ReadFile(book)
	assert.NoError(t, err)
	restore()
	assert.NoError(t, add())
	assertSettled(t, library, item)
	now, err := os.ReadFile(book)
	assert.NoError(t, err)
	assert.Equal(t, left, now)

	// Another book with the same metadata isn't it.
	restore()
	other := kepubBook("3.0")
	other.pages[0] = strings.Replace(other.pages[0], "first", "changed", 1)
	write(t, filepath.Join(input, "x.kepub.epub"), other)
	err = add()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "is there already, or isn't what the "+
		"review showed: the media content differs")
	assert.Equal(t, lock, itemFile(t, library, item, "lock.toml"))
}
