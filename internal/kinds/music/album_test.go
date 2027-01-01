package music

import (
	"fmt"
	"maps"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func item(album core.Fields, tracks ...core.Fields) core.Item {
	item := core.Item{Path: "Artist/Album", Fields: album}
	for i, fields := range tracks {
		item.Files = append(item.Files, core.File{
			Key:    core.FileKey(fmt.Sprintf("1-%02d", i+1)),
			Name:   fmt.Sprintf("%d.flac", i),
			Fields: fields,
		})
	}
	return item
}

func normalize(t *testing.T, item core.Item, featured string) core.Item {
	t.Helper()
	got, _, err := Kind{}.Normalize(item, core.Settings{featuredArtists: featured})
	assert.NoError(t, err)
	return got
}

func TestAlbumRoundTripsThroughItem(t *testing.T) {
	want := item(
		core.Fields{
			"album":       core.Text("Album"),
			"albumartist": core.Text("A"),
			"compilation": core.Bool(false),
			"discs":       core.Int(2),
		},
		core.Fields{
			"title":         core.Text("One"),
			"artist_credit": core.List{"A", " feat. ", "B"},
			"number":        core.Int(1),
			"mb_artistid":   core.List{"a", "b"},
		},
		// A cleared field and one of the wrong type survive too.
		core.Fields{
			"genre":  core.List{},
			"title":  core.List{"Two", "Zwei"},
			"artist": core.Text("A"),
		},
	)
	// The conversions consume the maps.
	given := item(maps.Clone(want.Fields))
	for _, file := range want.Files {
		file.Fields = maps.Clone(file.Fields)
		given.Files = append(given.Files, file)
	}
	assert.Equal(t, want, newAlbum(given).item())
}

func TestFeaturedArtists(t *testing.T) {
	for _, c := range []struct{ setting, title, artist string }{
		{"artist", "Song", "A & B Ft. C & D"},
		{"title", "Song (feat. C & D)", "A & B"},
		{"none", "Song", "A & B"},
	} {
		track := core.Fields{
			"title":         core.Text("Song"),
			"artist_credit": core.List{"A", " & ", "B", " Ft. ", "C", " & ", "D"},
		}
		got := normalize(t, item(core.Fields{}, track), c.setting)
		want := core.Fields{
			"title": core.Text(c.title), "artist": core.Text(c.artist),
		}
		assert.Equal(t, want, got.Files[0].Fields, "%s", c.setting)
	}
}

// Splitting the joined text at "feat" would break this name.
func TestANameThatLooksLikeAJoinPhrase(t *testing.T) {
	track := core.Fields{
		"title":         core.Text("Dixie Chicken"),
		"artist_credit": core.List{"Little Feat", " & ", "Friends"},
	}
	got := normalize(t, item(core.Fields{}, track), "none")
	assert.Equal(t, core.Value(core.Text("Little Feat & Friends")),
		got.Files[0].Fields["artist"])
}

func TestEvenCreditIsAnError(t *testing.T) {
	track := core.Fields{"artist_credit": core.List{"A", " & "}}
	_, _, err := Kind{}.Normalize(item(core.Fields{}, track),
		core.Settings{featuredArtists: "artist"})
	assert.Error(t, err)
}

func TestVariousArtistsIsACompilation(t *testing.T) {
	album := core.Fields{"albumartist": core.Text("Various Artists")}
	got := normalize(t, item(album), "artist")
	assert.Equal(t, core.Value(core.Bool(true)), got.Fields["compilation"])
}

func TestDerivesCountsFromDiscsAndNumbers(t *testing.T) {
	track := func(disc, number int) core.Fields {
		return core.Fields{"disc": core.Int(disc), "number": core.Int(number)}
	}
	counts := func(item core.Item) []core.Value {
		var out []core.Value
		for _, file := range item.Files {
			out = append(out, file.Fields["disc_tracks"])
		}
		return out
	}
	album := core.Fields{"date": core.Text("1959-08-17")}
	got := Kind{}.Derive(item(
		album, track(1, 0), track(1, 1), track(1, 2), track(2, 1)))
	assert.Equal(t, core.Value(core.Int(1959)), got.Fields["year"])
	assert.Equal(t, core.Value(core.Int(2)), got.Fields["discs"])
	assert.Equal(t, []core.Value{
		core.Int(2), core.Int(2), core.Int(2), core.Int(1),
	}, counts(got))

	// One disc of a set of three.
	set := item(core.Fields{"discs": core.Int(3)}, track(1, 1))
	assert.Equal(t, core.Value(core.Int(3)), Kind{}.Derive(set).Fields["discs"])

	// Discs 1 and 3 of a release with two. Track totals are counts, so a gap
	// in the numbers doesn't matter.
	gap := item(core.Fields{"discs": core.Int(2)},
		track(1, 1), track(1, 4), track(3, 1))
	got = Kind{}.Derive(gap)
	assert.Equal(t, core.Value(core.Int(3)), got.Fields["discs"])
	assert.Equal(t,
		[]core.Value{core.Int(2), core.Int(2), core.Int(1)}, counts(got))
}
