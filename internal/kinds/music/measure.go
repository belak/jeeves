package music

// Loudness, which rsgain measures.

import (
	"bufio"
	"errors"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

// noLoudness is what rsgain prints for a track that is too short or quiet.
const noLoudness = "-∞"

var errUnexpected = errors.New("rsgain printed something unexpected")

// Measure measures the loudness of the files of an album. FLACs are decoded
// first, since rsgain doesn't notice damage.
func (Kind) Measure(paths []string) ([]core.Measurement, error) {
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
) ([]core.Measurement, error) {
	// The loudness is left out of what is kept.
	values := func(row []string, gainName, peakName string,
		out core.Measurement) error {
		for _, value := range row[1:] {
			n, err := strconv.ParseFloat(value, 64)
			if err != nil || math.IsInf(n, 0) || math.IsNaN(n) {
				return errUnexpected
			}
		}
		out[gainName], out[peakName] = row[1]+" dB", row[2]
		return nil
	}
	out := make([]core.Measurement, len(paths))
	heard := false
	for i, name := range names {
		row, ok := rows[name]
		// It leaves out what it can't read, and still succeeds.
		if !ok {
			return nil, &core.InvalidError{Path: paths[i],
				Err: errors.New("rsgain couldn't measure it")}
		}
		heard = heard || row[0] != noLoudness
		out[i] = core.Measurement{}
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
	item *core.Item, found []core.Measurement, folder core.Folder,
	settings core.Settings,
) (core.Completion, error) {
	set := func(fields core.Fields, m core.Measurement, names ...string) {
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
	return completeCovers(item, folder, settings)
}
