package music

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

// tagFields lists the tags that hold each field. The first is the one to
// write, and the rest are spellings other programs use.
var tagFields = []struct {
	name      string
	spellings []string
}{
	{"album", []string{"ALBUM"}},
	{"albumartist", []string{"ALBUMARTIST", "ALBUM ARTIST", "ALBUM_ARTIST"}},
	{"albumartist_sort", []string{"ALBUMARTISTSORT"}},
	{"genre", []string{"GENRE"}},
	{"date", []string{"DATE", "YEAR"}},
	{"original_date", []string{"ORIGINALDATE"}},
	{"compilation", []string{"COMPILATION"}},
	{"discs", []string{"DISCTOTAL", "TOTALDISCS", "DISCC"}},
	{"mb_albumid", []string{"MUSICBRAINZ_ALBUMID"}},
	{"mb_albumartistid", []string{"MUSICBRAINZ_ALBUMARTISTID"}},
	{"mb_releasegroupid", []string{"MUSICBRAINZ_RELEASEGROUPID"}},
	{"title", []string{"TITLE"}},
	{"artist", []string{"ARTIST"}},
	{"composer", []string{"COMPOSER"}},
	{"composer_sort", []string{"COMPOSERSORT"}},
	{"disc", []string{"DISCNUMBER", "DISC"}},
	{"number", []string{"TRACKNUMBER", "TRACK"}},
	{"disc_tracks", []string{"TRACKTOTAL", "TOTALTRACKS", "TRACKC"}},
	{"lyrics", []string{"LYRICS", "UNSYNCEDLYRICS"}},
	{"comment", []string{"COMMENT", "DESCRIPTION"}},
	{"mb_trackid", []string{"MUSICBRAINZ_TRACKID"}},
	{"mb_releasetrackid", []string{"MUSICBRAINZ_RELEASETRACKID"}},
	{"mb_artistid", []string{"MUSICBRAINZ_ARTISTID"}},
	{"album_gain", []string{"REPLAYGAIN_ALBUM_GAIN"}},
	{"album_peak", []string{"REPLAYGAIN_ALBUM_PEAK"}},
	{"track_gain", []string{"REPLAYGAIN_TRACK_GAIN"}},
	{"track_peak", []string{"REPLAYGAIN_TRACK_PEAK"}},
}

// split sorts tags into the schema's fields and those that belong to none. An
// empty tag of a field is no value. It consumes tags.
func split(
	tags map[string][]string, schema *core.Schema,
) (core.Fields, []core.Extra) {
	fields := core.Fields{}
	for _, field := range tagFields {
		for _, tag := range field.spellings {
			if slices.Equal(tags[tag], []string{""}) {
				delete(tags, tag)
			}
		}
		for _, tag := range field.spellings {
			values, ok := tags[tag]
			if !ok {
				continue
			}
			delete(tags, tag)
			fields[field.name] = parse(schema.Field(field.name), values)
			break
		}
	}
	var extra []core.Extra
	for _, name := range slices.Sorted(maps.Keys(tags)) {
		value := textOrList(tags[name])
		extra = append(extra, core.Extra{Name: name, Value: value})
	}
	return fields, extra
}

// parse reads a tag as its field's type. A value that doesn't fit is kept as
// text, and several values as a list, so that they show up as a change.
func parse(def *core.FieldDef, values []string) core.Value {
	if def.Type == core.TypeList {
		return core.List(values)
	}
	if len(values) == 1 {
		switch def.Type {
		case core.TypeInt:
			if n, ok := number(values[0]); ok {
				return core.Int(n)
			}
		case core.TypeBool:
			switch strings.ToLower(strings.TrimSpace(values[0])) {
			case "1", "true", "yes":
				return core.Bool(true)
			case "0", "false", "no", "":
				return core.Bool(false)
			}
		}
	}
	return textOrList(values)
}

func textOrList(values []string) core.Value {
	if len(values) == 1 {
		return core.Text(values[0])
	}
	return core.List(values)
}

// number reads "N" or "N/TOTAL" as N.
func number(s string) (int64, bool) {
	s, _, _ = strings.Cut(s, "/")
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	return n, err == nil && n >= 0
}
