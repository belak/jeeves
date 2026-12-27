package music

// Matching files to the tracks of a release.

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/belak/jeeves/internal/core"
)

// tolerance is how far a file's length may be from its track's to fit.
const tolerance = 3 * time.Second

// place is what a file's tags say it is, or else its folder and name.
type place struct {
	disc     int64
	number   int64 // 0 is a pregap track
	numbered bool
	title    string
}

var namePattern = regexp.MustCompile(`^(?:(\d{1,3})-(\d{1,4})[\s\p{Z}]+` +
	`|(\d{1,4})(?:\.[\s\p{Z}]+|[\s\p{Z}]+-[\s\p{Z}]+))([^\s\p{Z}].*)$`)

func position(file core.InputFile) place {
	var out place
	disc, _ := file.Fields["disc"].(core.Int)
	out.disc = max(int64(disc), 0)
	if out.disc == 0 {
		out.disc, _ = folderDisc(file.Name)
	}
	number, numbered := file.Fields["number"].(core.Int)
	out.number, out.numbered = int64(number), numbered
	out.title = text(file, "title")

	name := path.Base(file.Name)
	name = strings.TrimSuffix(name, path.Ext(name))
	found := namePattern.FindStringSubmatch(name)
	if (!out.numbered || out.title == "") && found != nil {
		int := func(s string) int64 {
			n, _ := strconv.ParseInt(s, 10, 64)
			return n
		}
		if out.disc == 0 {
			out.disc = int(found[1])
		}
		if !out.numbered {
			out.number, out.numbered = int(found[2]+found[3]), true
		}
		if out.title == "" {
			out.title = strings.TrimSpace(found[4])
		}
	}
	if out.disc == 0 {
		out.disc = 1
	}
	return out
}

var discFolder = regexp.MustCompile(`(?i)^(?:cd|dis[ck])[ _-]*(\d{1,3})\b`)

// folderDisc is the disc that a file's folder is for, as in "CD1/" or
// "Disc 2 - Live/".
func folderDisc(name string) (int64, bool) {
	folder := path.Dir(name)
	if folder == "." || strings.Contains(folder, "/") {
		return 0, false
	}
	found := discFolder.FindStringSubmatch(folder)
	if found == nil {
		return 0, false
	}
	disc, err := strconv.ParseInt(found[1], 10, 64)
	if err != nil || disc == 0 {
		return 0, false
	}
	return disc, true
}

func text(file core.InputFile, field string) string {
	value, _ := file.Fields[field].(core.Text)
	return string(value)
}

// assign finds each file's track, or -1: by release track ID, then by
// recording ID when only one free track has it, then by disc and number,
// whatever the lengths. It warns about a file whose position says one track and
// its recording another.
func assign(files []core.InputFile, parts []core.Part) ([]int, []string) {
	out := make([]int, len(files))
	taken := make([]bool, len(parts))
	take := func(file, part int) {
		taken[part] = true
		out[file] = part
	}
	// Files that claim the same track are copies of each other, or tagged
	// wrong, so only the first gets one.
	claimed := make([]bool, len(files))
	for i, file := range files {
		out[i] = -1
		id := text(file, "mb_releasetrackid")
		if id == "" {
			continue
		}
		for p, part := range parts {
			if part.ID == id {
				claimed[i] = true
				if !taken[p] {
					take(i, p)
				}
				break
			}
		}
	}
	for i, file := range files {
		id := text(file, "mb_trackid")
		if id == "" || claimed[i] {
			continue
		}
		var found []int
		for p, part := range parts {
			recording := part.Fields["mb_trackid"]
			if !taken[p] && recording == core.Value(core.Text(id)) {
				found = append(found, p)
			}
		}
		if len(found) == 1 {
			take(i, found[0])
		}
	}

	places := map[[2]int64]int{}
	for p, part := range parts {
		disc, ok := part.Fields["disc"].(core.Int)
		number, also := part.Fields["number"].(core.Int)
		if ok && also {
			places[[2]int64{int64(disc), int64(number)}] = p
		}
	}
	var warnings []string
	for i, file := range files {
		at := position(file)
		if out[i] >= 0 || claimed[i] || !at.numbered {
			continue
		}
		if p, ok := places[[2]int64{at.disc, at.number}]; ok && !taken[p] {
			take(i, p)
			if other := recordedOn(file, parts, p); other != "" {
				warnings = append(warnings, fmt.Sprintf("%s is matched to %s "+
					"by its position, but has the recording of %s",
					file.Name, parts[p].Key, other))
			}
		}
	}
	return out, warnings
}

// recordedOn names the tracks that have the file's recording, if the track that
// it was matched to isn't one.
func recordedOn(file core.InputFile, parts []core.Part, matched int) string {
	id := core.Value(core.Text(text(file, "mb_trackid")))
	if id == core.Value(core.Text("")) ||
		parts[matched].Fields["mb_trackid"] == id {
		return ""
	}
	var keys []string
	for _, part := range parts {
		if part.Fields["mb_trackid"] == id {
			keys = append(keys, string(part.Key))
		}
	}
	return strings.Join(keys, " and ")
}

// How a release's lengths compare with the files', from best to worst.
const (
	lengthsFit     = iota // each is close enough
	lengthsUnknown        // the release has no tracks yet, or some aren't known
	lengthsOff
	lengthsUnmatched // some files are none of its tracks
)

// fit is how well a release fits the files. The smallest is the best.
type fit struct {
	missing int // how many more or fewer tracks it has
	lengths int
	total   time.Duration // the difference, or zero
	left    int           // files that are none of its tracks
}

func compareFits(a, b fit) int {
	return cmp.Or(
		cmp.Compare(a.missing, b.missing), cmp.Compare(a.lengths, b.lengths),
		cmp.Compare(a.total, b.total), cmp.Compare(a.left, b.left))
}

// fitOf compares a release with the files, only by its track count unless full
// says that it was looked up.
func fitOf(release mbRelease, full bool, files []core.InputFile) fit {
	// A rip may or may not have the pregap tracks.
	tracks := release.trackCount()
	abs := func(n int) int { return max(n, -n) }
	missing := min(abs(tracks-len(files)),
		abs(tracks+release.pregapCount()-len(files)))
	if !full || missing != 0 {
		return fit{missing: missing, lengths: lengthsUnknown}
	}
	parts := release.parts()
	assigned, _ := assign(files, parts)
	out := fit{lengths: lengthsFit}
	for _, p := range assigned {
		if p < 0 {
			out.left++
		}
	}
	if out.left > 0 {
		out.lengths = lengthsUnmatched
		return out
	}
	for i, file := range files {
		expected := parts[assigned[i]].Length
		if file.Length == 0 || expected == 0 {
			return fit{lengths: lengthsUnknown}
		}
		gap := max(file.Length-expected, expected-file.Length)
		out.total += gap
		if gap > tolerance {
			out.lengths = lengthsOff
		}
	}
	return out
}

// isClose says whether looking a release up could show a better fit. A search
// doesn't count pregap tracks.
func isClose(release mbRelease, files []core.InputFile) bool {
	tracks := release.trackCount()
	return tracks == len(files) || tracks+1 == len(files)
}

func (f fit) describe(files int) string {
	switch {
	case f.missing > 0:
		return "not the " + core.Count(files, "file") + " here"
	case f.lengths == lengthsFit:
		return "lengths fit"
	case f.lengths == lengthsUnknown:
		return "lengths unknown"
	case f.lengths == lengthsOff:
		seconds := int((f.total + time.Second/2) / time.Second)
		return fmt.Sprintf("lengths off by %d:%02d in total",
			seconds/60, seconds%60)
	}
	return "no track for " + core.Count(f.left, "file")
}
