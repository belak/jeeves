package music

import (
	"fmt"
	"slices"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

const variousArtists = "Various Artists"

// featuredJoins introduce featured artists. Plain "with" isn't one, since it
// also joins equal billings.
var featuredJoins = []string{
	"feat.", "feat", "ft.", "ft", "featuring", "duet with",
}

// album is an item with the fields that normalizing uses pulled out of the
// rest.
type album struct {
	path        string
	albumArtist string
	compilation core.Value
	tracks      []track
	rest        core.Fields
}

type track struct {
	title  string
	artist string
	credit []string  // names and join phrases, alternating
	file   core.File // holds the other fields
}

// newAlbum takes over the item's maps.
func newAlbum(item core.Item) album {
	out := album{
		path:        item.Path,
		albumArtist: takeText(item.Fields, "albumartist"),
		compilation: item.Fields["compilation"],
		rest:        item.Fields,
	}
	delete(item.Fields, "compilation")
	for _, file := range item.Files {
		t := track{
			title:  takeText(file.Fields, "title"),
			artist: takeText(file.Fields, "artist"),
			file:   file,
		}
		if credit, ok := file.Fields["artist_credit"].(core.List); ok {
			t.credit = credit
			delete(file.Fields, "artist_credit")
		}
		out.tracks = append(out.tracks, t)
	}
	return out
}

// takeText takes a text field out of fields. Anything else is left there.
func takeText(fields core.Fields, name string) string {
	text, ok := fields[name].(core.Text)
	if ok {
		delete(fields, name)
	}
	return string(text)
}

func putText(fields core.Fields, name, value string) {
	if value != "" {
		fields[name] = core.Text(value)
	}
}

func (a album) item() core.Item {
	putText(a.rest, "albumartist", a.albumArtist)
	if a.compilation != nil {
		a.rest["compilation"] = a.compilation
	}
	out := core.Item{Path: a.path, Fields: a.rest}
	for _, t := range a.tracks {
		putText(t.file.Fields, "title", t.title)
		putText(t.file.Fields, "artist", t.artist)
		if t.credit != nil {
			t.file.Fields["artist_credit"] = core.List(t.credit)
		}
		out.Files = append(out.Files, t.file)
	}
	return out
}

// normalize tidies the album. featured says where featured artists go:
// "artist", "title", or "none".
func (a *album) normalize(featured string) error {
	if a.albumArtist == variousArtists {
		a.compilation = core.Bool(true)
	}
	for i := range a.tracks {
		if err := a.tracks[i].placeFeatured(featured); err != nil {
			return err
		}
	}
	return nil
}

// placeFeatured turns the credit into an artist, and moves or drops the
// featured ones.
func (t *track) placeFeatured(featured string) error {
	credit := t.credit
	if credit == nil {
		return nil
	}
	t.credit = nil
	if len(credit)%2 == 0 {
		return fmt.Errorf(
			"%s: artist_credit must alternate names and join phrases",
			t.file.Key)
	}
	end := len(credit)
	for i := 1; i < len(credit); i += 2 {
		phrase := strings.ToLower(strings.TrimSpace(credit[i]))
		if slices.Contains(featuredJoins, phrase) {
			if featured != "artist" {
				end = i
			}
			break
		}
	}
	t.artist = strings.Join(credit[:end], "")
	if featured == "title" && end < len(credit) && t.title != "" {
		t.title += " (feat. " + strings.Join(credit[end+1:], "") + ")"
	}
	return nil
}

// Normalize applies the tidy-up rules to the metadata source's values.
func (Kind) Normalize(
	item core.Item, settings core.Settings,
) (core.Item, []core.Warning, error) {
	a := newAlbum(item)
	if err := a.normalize(settings[featuredArtists]); err != nil {
		return core.Item{}, nil, err
	}
	return a.item(), nil, nil
}

// Derive fills in the totals and the years.
func (Kind) Derive(item core.Item) core.Item {
	// The zero value is no disc.
	type disc struct {
		number core.Int
		set    bool
	}
	discs := make([]disc, len(item.Files))
	numbered := make([]bool, len(item.Files))
	// Track totals are counts. A pregap track, number 0, isn't counted, as
	// in MusicBrainz.
	counts := map[disc]int{}
	last := disc{}
	for i := range item.Files {
		n, ok := item.Value(&item.Files[i], "disc").(core.Int)
		discs[i] = disc{n, ok}
		if ok && (!last.set || n > last.number) {
			last = discs[i]
		}
		number, ok := item.Value(&item.Files[i], "number").(core.Int)
		numbered[i] = ok
		if number > 0 {
			counts[discs[i]]++
		}
	}
	for i, file := range item.Files {
		if count, ok := counts[discs[i]]; ok && numbered[i] {
			file.Fields["disc_tracks"] = core.Int(count)
		}
	}
	if last.set {
		// An override can move a file to a disc the release doesn't have.
		switch stated := item.Fields["discs"].(type) {
		case nil:
			item.Fields["discs"] = last.number
		case core.Int:
			item.Fields["discs"] = max(stated, last.number)
		}
	}
	for _, names := range [][2]string{
		{"date", "year"}, {"original_date", "original_year"},
	} {
		date, ok := item.Fields[names[0]].(core.Text)
		if !ok || len(date) < 4 {
			continue
		}
		if year, ok := number(string(date[:4])); ok {
			item.Fields[names[1]] = core.Int(year)
		}
	}
	return item
}
