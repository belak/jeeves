package music

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"

	"github.com/belak/jeeves/internal/core"
)

func input(name string, fields ...core.Fields) core.InputFile {
	all := core.Fields{}
	for _, f := range fields {
		maps.Copy(all, f)
	}
	return core.InputFile{Name: name, Fields: all}
}

func at(disc, number core.Int) core.Fields {
	return core.Fields{"disc": disc, "number": number}
}

func field(name, value string) core.Fields {
	return core.Fields{name: core.Text(value)}
}

// parts are three tracks on disc 1 and one on disc 2, with IDs such as
// "t-1-1".
func testParts() []core.Part {
	var out []core.Part
	for _, place := range [][2]core.Int{{1, 1}, {1, 2}, {1, 3}, {2, 1}} {
		disc, number := place[0], place[1]
		fields := at(disc, number)
		fields["mb_trackid"] = core.Text(fmt.Sprintf("r-%d-%d", disc, number))
		out = append(out, core.Part{
			Key:    core.FileKey(fmt.Sprintf("%d-%02d", disc, number)),
			ID:     fmt.Sprintf("t-%d-%d", disc, number),
			Fields: fields,
			Length: 100 * time.Second,
		})
	}
	return out
}

func TestAssignsByIDThenPosition(t *testing.T) {
	t.Parallel()
	files := []core.InputFile{
		input("a.flac", at(1, 2)),
		// The ID wins over the position.
		input("b.flac", at(9, 9), field("mb_releasetrackid", "t-2-1")),
		input("c.flac", field("mb_trackid", "r-1-1")),
		input("d.flac", at(1, 2)), // its track is taken
		input("e.flac", at(1, 4)), // no such track
		input("03. Three.flac", field("mb_releasetrackid", "gone")),
	}
	assigned, _ := assign(files, testParts())
	assert.Equal(t, []int{1, 3, 0, -1, -1, 2}, assigned)
}

func TestCopiesOfOneTrackGetNoOther(t *testing.T) {
	t.Parallel()
	id := field("mb_releasetrackid", "t-1-1")
	files := []core.InputFile{
		input("a.flac", id), input("b.flac", at(1, 2), id),
	}
	assigned, _ := assign(files, testParts())
	assert.Equal(t, []int{0, -1}, assigned)
}

func TestARecordingOnTwoTracksSaysNothing(t *testing.T) {
	t.Parallel()
	parts := testParts()
	parts[1].Fields["mb_trackid"] = parts[0].Fields["mb_trackid"]
	files := []core.InputFile{input("a.flac", field("mb_trackid", "r-1-1"))}
	assigned, _ := assign(files, parts)
	assert.Equal(t, []int{-1}, assigned)
}

func TestAPositionThatDisagreesWithTheRecordingWarns(t *testing.T) {
	t.Parallel()
	files := []core.InputFile{
		input("a.flac", field("mb_releasetrackid", "t-2-1")),
		input("b.flac", at(1, 1), field("mb_trackid", "r-2-1")),
		// Its own recording, and one that the release doesn't have.
		input("c.flac", at(1, 2), field("mb_trackid", "r-1-2")),
		input("d.flac", at(1, 3), field("mb_trackid", "other")),
	}
	_, warnings := assign(files, testParts())
	assert.Equal(t, []string{"b.flac is matched to 1-01 by its position, " +
		"but has the recording of 2-01"}, warnings)
}

func TestPositionsFromNames(t *testing.T) {
	t.Parallel()
	tagged := core.Fields{"title": core.Text("Tagged")}
	three := core.Fields{"number": core.Int(3)}
	for _, c := range []struct {
		name   string
		fields []core.Fields
		disc   int64
		number int64 // -1 for none
		title  string
	}{
		{"01. Intro.flac", nil, 1, 1, "Intro"},
		{"07 - A Song.flac", nil, 1, 7, "A Song"},
		{"2-03 Deep.flac", nil, 2, 3, "Deep"},
		{"00. Hidden.flac", nil, 1, 0, "Hidden"},
		{"Intro.flac", nil, 1, -1, ""},
		{"99 Problems.flac", nil, 1, -1, ""},
		{"03. X.flac", []core.Fields{tagged}, 1, 3, "Tagged"},
		{"CD2/03. X.flac", nil, 2, 3, "X"},
		{"Disc 2 - Live/1-03 X.flac", nil, 2, 3, "X"},
		// Tags that are complete say it all.
		{"2-04 X.flac", []core.Fields{tagged, three}, 1, 3, "Tagged"},
		{"CD2/03. X.flac", []core.Fields{at(1, 4)}, 1, 4, "X"},
	} {
		got := position(input(c.name, c.fields...))
		number := int64(-1)
		if got.numbered {
			number = got.number
		}
		assert.Equal(t, c.disc, got.disc, "%s", c.name)
		assert.Equal(t, c.number, number, "%s", c.name)
		assert.Equal(t, c.title, got.title, "%s", c.name)
	}
}

func TestDiscFolders(t *testing.T) {
	t.Parallel()
	for _, folder := range []string{"CD1", "cd 01", "Disc_1", "Disk 1 (Live)"} {
		disc, ok := folderDisc(folder + "/x")
		assert.True(t, ok, "%s", folder)
		assert.Equal(t, int64(1), disc, "%s", folder)
	}
	for _, name := range []string{
		"x", "Bonus/x", "CD/x", "Discovery/x", "CD0/x", "CD1/more/x",
	} {
		_, ok := folderDisc(name)
		assert.False(t, ok, "%s", name)
	}
}

func TestRanksByCountThenLengths(t *testing.T) {
	t.Parallel()
	release := func(count, length int) mbRelease {
		tracks := make([]string, count)
		for i := range tracks {
			tracks[i] = fmt.Sprintf(`{"id": "%d", "position": %d, "length": %d}`,
				i+1, i+1, length)
		}
		var out mbRelease
		assert.NoError(t, json.Unmarshal([]byte(`{"id": "r", "media": [
			{"position": 1, "tracks": [`+strings.Join(tracks, ",")+`]}]}`), &out))
		return out
	}
	files := []core.InputFile{input("1", at(1, 1)), input("2", at(1, 2))}
	for i := range files {
		files[i].Length = 100 * time.Second
	}
	of := func(count, length int) fit {
		return fitOf(release(count, length), true, files)
	}
	ranked := []fit{
		of(2, 100_000), of(2, 102_000), of(2, 0), of(2, 105_000),
		of(3, 100_000), of(5, 100_000),
	}
	assert.True(t, slices.IsSortedFunc(ranked, compareFits))
	var described []string
	for _, f := range ranked {
		described = append(described, f.describe(2))
	}
	assert.Equal(t, []string{
		"lengths fit", "lengths fit", "lengths unknown",
		"lengths off by 0:10 in total", "not the 2 files here",
		"not the 2 files here",
	}, described)
}
