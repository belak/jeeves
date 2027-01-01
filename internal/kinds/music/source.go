package music

// Finding albums on MusicBrainz, and checking the files of an input.

import (
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.senan.xyz/taglib"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
)

// maxCandidates is how many releases to offer. Each one is a request.
const maxCandidates = 9

// otherAudio can't be imported. Other files are copied beside the album, where
// these would be missing from it. W64 is Wave64, which isn't a WAV inside.
var otherAudio = []string{
	".aac", ".alac", ".ape", ".caf", ".dff", ".dsf", ".m4a", ".mka", ".mp2",
	".mpc", ".oga", ".ogg", ".opus", ".rf64", ".shn", ".tak", ".tta", ".w64",
	".wma", ".wv",
}

// CheckInput refuses audio that would be left out of the album, or that is in
// a folder which isn't a disc's.
func (Kind) CheckInput(media, others []string) error {
	for _, name := range others {
		if slices.Contains(otherAudio, extension(name)) {
			return errors.New(
				"only FLAC, MP3, WAV, and AIFF can be imported: " + name)
		}
	}
	for _, name := range media {
		if _, ok := folderDisc(name); path.Dir(name) != "." && !ok {
			return errors.New("audio must be in the folder itself, or in " +
				"disc folders such as CD1: " + name)
		}
	}
	return nil
}

// Verify checks a file's audio, and returns what reading it can't tell.
func (Kind) Verify(path string) (core.Verified, error) {
	switch extension(path) {
	case ".flac":
		return verifyFLAC(path)
	case ".mp3":
		return verifyMP3(path)
	}
	if pcmType(path) != "" {
		return verifyPCM(path)
	}
	return core.Verified{}, errors.New("not a FLAC or MP3 file")
}

// verifyFLAC decodes the audio, and checks it against what the header says of
// it. The hash in the header alone says nothing about the audio.
func verifyFLAC(path string) (core.Verified, error) {
	var out core.Verified
	head, err := readHeader(path)
	if err != nil {
		return out, err
	}
	if err := testFLAC(path, head); err != nil {
		return out, err
	}
	// Without an MD5, the test doesn't notice a header with a wrong length,
	// and encoding the file again would cut what is past it.
	if head.md5 == [16]byte{} && head.samples > 0 {
		counted, err := countSamples(path, head)
		if err != nil {
			return out, err
		}
		if counted != head.samples {
			return out, fmt.Errorf(
				"its header says that it has %d samples, but it has %d",
				head.samples, counted)
		}
	}
	samples := head.samples
	if samples == 0 {
		again, err := decodeFLAC(path, head)
		if err != nil {
			return out, err
		}
		samples = again.samples
		out.MaybeCut = head.md5 == [16]byte{}
	}
	out.Length = duration(samples, head.rate)
	return out, nil
}

// flacStream is what lies between a FLAC's tags, since flac fails on ID3 tags.
func flacStream(file io.ReaderAt, head header) io.Reader {
	return io.NewSectionReader(file, head.start, head.end-head.start)
}

// testFLAC decodes a FLAC, which checks it against its MD5.
func testFLAC(path string, head header) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	err = runProgram(flacStream(file, head), nil,
		"flac", "--test", "--silent", "-")
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.Exited() {
		return fmt.Errorf("the audio is damaged: %w", err)
	}
	return err
}

// countSamples adds up the sizes of the frames that flac finds.
func countSamples(path string, head header) (uint64, error) {
	file, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	var total uint64
	err = runProgram(flacStream(file, head), func(analysis io.Reader) error {
		lines := bufio.NewReader(analysis)
		for {
			line, err := lines.ReadString('\n')
			if strings.HasPrefix(line, "frame=") {
				_, size, _ := strings.Cut(line, "\tblocksize=")
				size, _, _ = strings.Cut(size, "\t")
				n, err := strconv.ParseUint(size, 10, 32)
				if err != nil {
					return errors.New("flac printed something unexpected")
				}
				total += n
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != nil {
				return err
			}
		}
	}, "flac", "--analyze", "--stdout", "--silent", "-")
	return total, err
}

// cutTolerance is how much less than it says an MP3 can decode to. The
// encoder's delay and padding are far below it.
const cutTolerance = time.Second

// counter counts the bytes written to it.
type counter uint64

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

// verifyMP3 decodes the audio to see how long it is. TagLib takes the length
// that the file states, which a cut or damaged one still has.
func verifyMP3(path string) (core.Verified, error) {
	var out core.Verified
	file, err := readMP3File(path)
	if err != nil {
		return out, err
	}
	stated, err := taglib.ReadProperties(path)
	if err != nil {
		return out, fmt.Errorf("reading its length: %w", err)
	}
	if stated.Channels == 0 {
		return out, errors.New("its channels can't be read")
	}
	var size counter
	err = runProgram(bytes.NewReader(file.audio), func(samples io.Reader) error {
		_, err := io.Copy(&size, samples)
		return err
	}, "lame", "--decode", "--mp3input", "-t", "--silent", "-", "-")
	if err != nil {
		return out, err
	}
	// Samples of 16 bits, without a header.
	frame := 2 * uint64(stated.Channels)
	out.Length = duration(uint64(size)/frame, int(stated.SampleRate))
	if stated.Length-out.Length > cutTolerance {
		out.Warning = fmt.Sprintf("may be cut off: it says it is %s long, "+
			"but only %s can be decoded",
			core.Clock(stated.Length), core.Clock(out.Length))
	}
	return out, nil
}

// duration is how long a number of samples in each channel play.
func duration(samples uint64, rate int) time.Duration {
	if rate == 0 {
		return 0
	}
	seconds := float64(samples) / float64(rate)
	return time.Duration(seconds * float64(time.Second))
}

// ParseID reads the ID or URL of a release.
func (Kind) ParseID(text string) (string, error) {
	id, group, ok := parseMBID(text)
	if !ok || group {
		return "", errors.New("not a MusicBrainz release: " + text)
	}
	return "musicbrainz:" + id, nil
}

// Identify returns the release that every file's tags name.
func (k Kind) Identify(files []core.InputFile) (string, bool) {
	id, err := k.ParseID(common(firstValues(files), "mb_albumid"))
	return id, err == nil
}

// SearchHelp says what can be typed to search.
func (Kind) SearchHelp() string {
	return "a MusicBrainz URL, or ALBUM / ARTIST to search"
}

// Search finds releases for the text, or else for what the files say. The
// best come first.
func (Kind) Search(
	files []core.InputFile, text string, cache fetch.Cache,
) ([]core.Candidate, error) {
	files = firstValues(files)
	query := queryFor(files, text)
	if query == "" {
		return nil, nil
	}
	client, err := sharedClient()
	if err != nil {
		return nil, err
	}
	found, err := client.search(query, cache)
	if err != nil {
		return nil, err
	}
	type ranked struct {
		fit     fit
		release mbRelease
	}
	best := make([]ranked, len(found))
	for i, release := range found {
		best[i] = ranked{fitOf(release, false, files), release}
	}
	order := func(a, b ranked) int {
		return cmp.Or(compareFits(a.fit, b.fit),
			cmp.Compare(b.release.Score, a.release.Score))
	}
	slices.SortStableFunc(best, order)

	// The most likely ones are looked up, to compare their lengths.
	looked := 0
	gone := map[string]bool{}
	for i, r := range best {
		if looked == maxCandidates || !isClose(r.release, files) {
			continue
		}
		looked++
		release, err := client.release(r.release.ID, cache)
		// One broken hit shouldn't hide the others.
		if errors.Is(err, errUnusable) {
			gone[r.release.ID] = true
			continue
		}
		if err != nil {
			return nil, err
		}
		release.Score = r.release.Score
		best[i] = ranked{fitOf(release, true, files), release}
	}
	best = slices.DeleteFunc(best, func(r ranked) bool {
		return gone[r.release.ID]
	})
	slices.SortStableFunc(best, order)

	var out []core.Candidate
	for _, r := range best[:min(len(best), maxCandidates)] {
		out = append(out, core.Candidate{
			ID: "musicbrainz:" + r.release.ID,
			Description: r.release.describe() + " | " +
				r.fit.describe(len(files)),
		})
	}
	return out, nil
}

// queryFor is the search for the text, or else for what the files say, or
// empty if they say nothing.
func queryFor(files []core.InputFile, text string) string {
	var album, artist string
	switch id, group, ok := parseMBID(text); {
	case ok && group:
		return "rgid:" + id
	case text != "":
		album, artist = text, ""
		if i := strings.LastIndex(text, " / "); i >= 0 {
			album, artist = text[:i], text[i+3:]
		}
		album, artist = strings.TrimSpace(album), strings.TrimSpace(artist)
	default:
		album = common(files, "album")
		artist = cmp.Or(common(files, "albumartist"), common(files, "artist"))
	}
	var terms []string
	if album != "" {
		terms = append(terms, "release:"+lucenePhrase(album))
	}
	if artist != "" {
		terms = append(terms, "artist:"+lucenePhrase(artist))
	}
	return strings.Join(terms, " AND ")
}

// Fetch gets a release as an entry.
func (Kind) Fetch(id string, cache fetch.Cache) (core.Entry, error) {
	parsed, group, ok := parseMBID(id)
	if !ok || group {
		return core.Entry{}, errors.New("not a MusicBrainz release: " + id)
	}
	client, err := sharedClient()
	if err != nil {
		return core.Entry{}, err
	}
	release, err := client.release(parsed, cache)
	if err != nil {
		return core.Entry{}, err
	}
	return core.Entry{
		// A release that was merged into another has that one's ID.
		ID:          "musicbrainz:" + release.ID,
		Description: release.describe(),
		Fields:      release.fields(),
		Parts:       release.parts(),
	}, nil
}

// Assign finds each file's track, or -1.
func (Kind) Assign(
	files []core.InputFile, parts []core.Part, _ fetch.Cache,
) ([]int, []string, error) {
	out, doubts := assign(firstValues(files), parts)
	return out, doubts, nil
}

// Describe gives each file a key and its values, from its tags or else its
// folder and name, for an import without a release.
func (Kind) Describe(files []core.InputFile) ([]core.Described, error) {
	seen := map[core.FileKey]bool{}
	var out []core.Described
	unnumbered := 0
	for _, file := range firstValues(files) {
		at := position(file)
		key := core.FileKey(fmt.Sprintf("%d-%02d", at.disc, at.number))
		if !at.numbered {
			unnumbered++
			key = core.FileKey(fmt.Sprintf("x-%02d", unnumbered))
		}
		if seen[key] {
			return nil, fmt.Errorf("another file is disc %d, track %d too: %s",
				at.disc, at.number, file.Name)
		}
		seen[key] = true
		fields := file.Fields
		if at.numbered {
			fields["number"] = core.Int(at.number)
		}
		// Without a number, disc 1 would only be a guess.
		_, tagged := fields["disc"]
		_, sorted := folderDisc(file.Name)
		if at.numbered || tagged || sorted {
			fields["disc"] = core.Int(at.disc)
		}
		if at.title != "" {
			fields["title"] = core.Text(at.title)
		}
		// These are about a release, and the count is calculated.
		for name := range fields {
			if strings.HasPrefix(name, "mb_") || name == "discs" {
				delete(fields, name)
			}
		}
		out = append(out, core.Described{Key: key, Fields: fields})
	}
	return out, nil
}

// firstValues copies the files, with only the first value of each field that
// holds one.
func firstValues(files []core.InputFile) []core.InputFile {
	out := slices.Clone(files)
	for i, file := range out {
		fields := core.Fields{}
		for name, value := range file.Fields {
			def := schema.Field(name)
			list, several := value.(core.List)
			if def != nil && def.Type != core.TypeList && several {
				value = nil
				if len(list) > 0 {
					value = parse(def, list[:1])
				}
			}
			if value != nil {
				fields[name] = value
			}
		}
		out[i].Fields = fields
	}
	return out
}

// common is the text that every file has in a field.
func common(files []core.InputFile, field string) string {
	if len(files) == 0 {
		return ""
	}
	first := text(files[0], field)
	for _, file := range files {
		if text(file, field) != first {
			return ""
		}
	}
	return first
}
