package music

import (
	"slices"
	"testing"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func TestEveryFieldInFilesHasATag(t *testing.T) {
	var want, got []string
	for _, def := range (Kind{}).Schema().Fields {
		// Data is a picture, which isn't a tag.
		if def.InFiles() && def.Type != core.TypeData {
			want = append(want, def.Name)
		}
	}
	for _, field := range tagFields {
		got = append(got, field.name)
	}
	slices.Sort(want)
	slices.Sort(got)
	assert.Equal(t, want, got)
}

func TestSplitsTagsIntoFieldsAndExtra(t *testing.T) {
	fields, extra := split(map[string][]string{
		"TRACKNUMBER":           {"1/5"},
		"DISCNUMBER":            {"A"},
		"GENRE":                 {"Jazz", "Modal"},
		"COMPILATION":           {"0"},
		"DATE":                  {"1959"},
		"YEAR":                  {"1997"},
		"ENCODER":               {"X"},
		"REPLAYGAIN_TRACK_GAIN": {"-1 dB"},
	}, Kind{}.Schema())

	assert.Equal(t, core.Fields{
		"number":      core.Int(1),
		"disc_tracks": core.Int(5),
		"disc":        core.Text("A"),
		"genre":       core.List{"Jazz", "Modal"},
		"compilation": core.Bool(false),
		"date":        core.Text("1959"),
		"track_gain":  core.Text("-1 dB"),
	}, fields)
	assert.Equal(t, []core.Extra{
		{Name: "ENCODER", Value: core.Text("X")},
		{Name: "YEAR", Value: core.Text("1997")},
	}, slices.Clone(extra))
}

func TestEmptyTags(t *testing.T) {
	fields, extra := split(map[string][]string{
		"ALBUM":        {""},
		"ALBUM ARTIST": {""},
		"ALBUMARTIST":  {"A"},
		"DATE":         {""},
		"YEAR":         {"1959"},
		"MOOD":         {""},
	}, Kind{}.Schema())

	assert.Equal(t, core.Fields{
		"albumartist": core.Text("A"),
		"date":        core.Text("1959"),
	}, fields)
	assert.Equal(t, []core.Extra{{Name: "MOOD", Value: core.Text("")}}, extra)
}

func TestDefaultConfigNamesTheKind(t *testing.T) {
	assert.Contains(t, Kind{}.DefaultConfig(), `kind = "music"`)
}
