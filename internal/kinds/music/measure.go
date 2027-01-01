package music

// Loudness, which rsgain measures.

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

// noLoudness is what rsgain prints for a track that is too short or quiet.
const noLoudness = "-∞"

var errUnexpected = errors.New("rsgain printed something unexpected")

// measure measures the loudness of the files of an album. FLACs are decoded
// first, since rsgain doesn't notice damage.
func measure(paths []string) ([]measurement, error) {
	for _, path := range paths {
		if extension(path) != ".flac" {
			continue
		}
		head, err := readHeader(path)
		if err == nil {
			err = testFLAC(path, head)
		}
		if err != nil {
			return nil, &core.InvalidError{Path: path, Err: err}
		}
	}

	// Links have names that its output can be told apart by, and extensions
	// that it knows.
	folder, err := os.MkdirTemp("", "jeeves-rsgain-*")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(folder) }()
	names := make([]string, len(paths))
	for i, path := range paths {
		ext := extension(path)
		if usual := pcmType(path); usual != "" {
			ext = usual
		}
		names[i] = strconv.Itoa(i) + ext
		target, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		if err := os.Symlink(target, filepath.Join(folder, names[i])); err != nil {
			return nil, err
		}
	}

	args := []string{"custom", "--album", "--tagmode=s", "--loudness=-18",
		"--output", "--quiet", "--"}
	cmd := exec.Command("rsgain", append(args, names...)...)
	cmd.Dir = folder
	var rows map[string][]string
	err = run(cmd, func(out io.Reader) error {
		rows, err = parseRows(out)
		return err
	})
	if err != nil {
		return nil, err
	}
	return measurements(paths, names, rows)
}

// parseRows reads rsgain's table, by the names in its first column.
func parseRows(out io.Reader) (map[string][]string, error) {
	lines := bufio.NewScanner(out)
	if !lines.Scan() || !strings.HasPrefix(
		lines.Text(), "Filename\tLoudness (LUFS)\tGain (dB)\tPeak\t") {
		return nil, errUnexpected
	}
	rows := map[string][]string{}
	for lines.Scan() {
		columns := strings.Split(lines.Text(), "\t")
		if len(columns) < 4 {
			return nil, errUnexpected
		}
		rows[columns[0]] = columns[1:4]
	}
	return rows, lines.Err()
}

// measurements takes each file's values, as printed, from the rows.
func measurements(
	paths, names []string, rows map[string][]string,
) ([]measurement, error) {
	// The loudness is left out of what is kept.
	values := func(row []string, gainName, peakName string,
		out measurement) error {
		for _, value := range row[1:] {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
				return errUnexpected
			}
		}
		out[gainName], out[peakName] = row[1]+" dB", row[2]
		return nil
	}
	out := make([]measurement, len(paths))
	heard := false
	for i, name := range names {
		row, ok := rows[name]
		// It leaves out what it can't read, and still succeeds.
		if !ok {
			return nil, &core.InvalidError{Path: paths[i],
				Err: errors.New("rsgain couldn't measure it")}
		}
		heard = heard || row[0] != noLoudness
		out[i] = measurement{}
		if err := values(row, "track_gain", "track_peak", out[i]); err != nil {
			return nil, err
		}
	}
	album, ok := rows["Album"]
	if !ok || len(rows) != len(names)+1 {
		return nil, errUnexpected
	}
	if !heard {
		return nil, errors.New(
			"every track is silent, nearly silent, or shorter than 400 ms, " +
				"so the loudness can't be measured")
	}
	for _, m := range out {
		if err := values(album, "album_gain", "album_peak", m); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// Complete gives each file its loudness, without that of the album with gain =
// "track", and its cover.
func (Kind) Complete(
	item *core.Item, folder core.Folder,
	settings core.Settings,
) (core.Completion, error) {
	order, key := measurementKey(folder.Identities)
	found := recallMeasurements(folder.Cache, order, key)
	if found == nil {
		// rsgain doesn't say which file it is at.
		folder.Progress(fmt.Sprintf("measuring loudness of %s in %s",
			core.Count(len(folder.Paths), "file"), core.Escape(item.Path)))
		var err error
		if found, err = measure(folder.Paths); err != nil {
			return core.Completion{}, err
		}
		cacheMeasurements(folder.Cache, order, key, found)
	}
	set := func(fields core.Fields, m measurement, names ...string) {
		for _, name := range names {
			delete(fields, name)
			if value := m[name]; value != "" {
				fields[name] = core.Text(value)
			}
		}
	}
	for i, file := range item.Files {
		set(file.Fields, found[i], "track_gain", "track_peak")
		album := found[i]
		if settings[gain] == trackGain {
			album = nil
		}
		set(file.Fields, album, "album_gain", "album_peak")
	}
	delete(item.Fields, "album_gain")
	delete(item.Fields, "album_peak")
	completion, err := completeCovers(item, folder, settings)
	if err == nil && folder.Importing {
		completion.RememberCopies = func(copies []core.FileIdentity) {
			for i, copy := range copies {
				if copy == folder.Identities[i] {
					continue
				}
				// PCM archive conversion preserves the sound while replacing
				// the input's whole-file hash with a FLAC sample hash.
				if pcmType(folder.Paths[i]) == "" ||
					!strings.HasPrefix(string(copy.Hash), "flac-md5:") {
					return
				}
			}
			order, key := measurementKey(copies)
			cacheMeasurements(folder.Cache, order, key, found)
		}
	}
	return completion, err
}

type measurement map[string]string

// measurementKey ignores names and item order. The version identifies the
// measurement algorithm and settings, and each file includes its playback
// properties as well as its content hash.
func measurementKey(files []core.FileIdentity) ([]int, string) {
	order := make([]int, len(files))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		if n := cmp.Compare(files[a].Hash, files[b].Hash); n != 0 {
			return n
		}
		return cmp.Compare(files[a].Fingerprint, files[b].Fingerprint)
	})
	sorted := make([]core.FileIdentity, len(files))
	for i, at := range order {
		sorted[i] = files[at]
	}
	key, _ := json.Marshal(sorted)
	return order, "music:replaygain:v1:" + string(key)
}

func recallMeasurements(cache core.Notes, order []int, key string) []measurement {
	text, ok := cache.Recall(key)
	if !ok {
		return nil
	}
	var stored []measurement
	if json.Unmarshal([]byte(text), &stored) != nil || len(stored) != len(order) {
		return nil
	}
	found := make([]measurement, len(order))
	for i, at := range order {
		if len(stored[i]) == 0 {
			return nil
		}
		found[at] = stored[i]
	}
	return found
}

func cacheMeasurements(cache core.Notes, order []int, key string, found []measurement) {
	sorted := make([]measurement, len(order))
	for i, at := range order {
		sorted[i] = found[at]
	}
	text, _ := json.Marshal(sorted)
	cache.Note(key, string(text))
}
