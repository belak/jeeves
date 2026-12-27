package music

// Listing what ID3v2, ID3v1, and APE tags hold. TagLib leaves out what it
// doesn't know without saying so, and so does bogem/id3v2, which also can't
// read ID3v2.2. So anything here that can't be made sense of is an error.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf16"
)

// id3Tag is an ID3v2 tag.
type id3Tag struct {
	version byte
	frames  []id3Frame // empty ones are left out
}

type id3Frame struct {
	// id is the ID3v2.4 name of the frame, or the ID3v2.2 one of an unknown
	// frame.
	id   string
	body []byte // without unsynchronization and what flags add
	// opaque is set for a frame that is compressed or encrypted.
	opaque bool
	raw    []byte // the frame as stored
}

func damagedID3(why string, args ...any) error {
	return fmt.Errorf("its ID3v2 tag is damaged: "+why, args...)
}

// syncsafe reads a number that uses seven bits of each byte.
func syncsafe(b []byte) (int, bool) {
	n := 0
	for _, c := range b {
		if c >= 0x80 {
			return 0, false
		}
		n = n<<7 | int(c)
	}
	return n, true
}

func appendSyncsafe(out []byte, n int) []byte {
	return append(out,
		byte(n>>21&0x7f), byte(n>>14&0x7f), byte(n>>7&0x7f), byte(n&0x7f))
}

// synchronized undoes unsynchronization, which puts a 0 after every 0xff.
func synchronized(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte{0xff, 0}, []byte{0xff})
}

// parseID3v2 parses the tag at the start of data, and returns its size.
func parseID3v2(data []byte) (id3Tag, int, error) {
	var tag id3Tag
	if len(data) < 10 {
		return tag, 0, damagedID3("it is cut off")
	}
	tag.version = data[3]
	flags := data[5]
	length, ok := syncsafe(data[6:10])
	size := 10 + length
	if tag.version == 4 && flags&0x10 != 0 {
		size += 10
	}
	if !ok || size > len(data) {
		return tag, 0, errors.New("its ID3v2 tag is cut off")
	}
	if tag.version < 2 || tag.version > 4 {
		return tag, 0, errors.New("its ID3v2 tag has an unknown version")
	}
	if tag.version == 2 && flags&0x40 != 0 {
		return tag, 0, errors.New("its ID3v2 tag is compressed")
	}
	stored := data[10 : 10+length]
	body := stored
	// ID3v2.4 does this by frame. The flag is wrong if the bytes can't have
	// had it done.
	if tag.version < 4 && flags&0x80 != 0 && !hasSync(stored) {
		body = synchronized(stored)
	}
	var err error
	tag.frames, err = parseBody(body, tag.version, flags)
	if err == nil && len(body) != len(stored) {
		if _, other := parseBody(stored, tag.version, flags); other == nil {
			err = errors.New("its ID3v2 tag can be read both with and " +
				"without unsynchronization")
		}
	}
	return tag, size, err
}

// parseBody parses what follows the header of a tag.
func parseBody(body []byte, version, flags byte) ([]id3Frame, error) {
	if version > 2 && flags&0x40 != 0 {
		if len(body) < 4 {
			return nil, damagedID3("its extended header is cut off")
		}
		skip, ok := int(binary.BigEndian.Uint32(body))+4, true
		if version == 4 {
			skip, ok = syncsafe(body[:4])
		}
		if !ok || skip < 4 || skip > len(body) {
			return nil, damagedID3("its extended header has a wrong size")
		}
		body = body[skip:]
	}
	return parseFrames(body, version, flags&0x80 != 0)
}

// hasSync says whether bytes hold what unsynchronization gets rid of.
func hasSync(b []byte) bool {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == 0xff && b[i+1] >= 0xe0 {
			return true
		}
	}
	return false
}

// onlyNeededZeros says whether each 0 after a 0xff is one that
// unsynchronization adds, which it only does before a 0 or 0xe0 and up, or at
// the end.
func onlyNeededZeros(b []byte) bool {
	for i := 0; i+2 < len(b); i++ {
		if b[i] == 0xff && b[i+1] == 0 && b[i+2] != 0 && b[i+2] < 0xe0 {
			return false
		}
	}
	return true
}

func parseFrames(
	body []byte, version byte, unsynchronized bool,
) ([]id3Frame, error) {
	idLength, header := 4, 10
	if version == 2 {
		idLength, header = 3, 6
	}
	var out []id3Frame
	after := func() string {
		if len(out) == 0 {
			return "at the start"
		}
		return "after frame " + out[len(out)-1].id
	}
	// Padding, which has to be all zeros, ends the frames.
	for len(body) > 0 && body[0] != 0 {
		if len(body) < header {
			return nil, damagedID3("%d bytes %s are too few for a frame",
				len(body), after())
		}
		id := string(body[:idLength])
		if strings.Trim(id, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") != "" {
			return nil, damagedID3("%q %s isn't a frame name", id, after())
		}
		size, ok := 0, true
		switch version {
		case 2:
			size = int(body[3])<<16 | int(body[4])<<8 | int(body[5])
		case 3:
			size = int(binary.BigEndian.Uint32(body[4:]))
		case 4:
			size, ok = syncsafe(body[4:8])
		}
		if !ok {
			return nil, damagedID3("frame %s: its size isn't syncsafe", id)
		}
		if size < 0 || size > len(body)-header {
			return nil, damagedID3(
				"frame %s: its size is %d, but only %d bytes are left",
				id, size, len(body)-header)
		}
		frame := id3Frame{
			id: id, body: body[header : header+size], raw: body[:header+size],
		}
		if err := frame.unwrap(version, body[8:], unsynchronized); err != nil {
			return nil, err
		}
		frame.id = modernID(frame.id, version)
		if size > 0 {
			out = append(out, frame)
		}
		body = body[header+size:]
	}
	if len(bytes.Trim(body, "\x00")) > 0 {
		return nil, damagedID3("there is more than zeros in the padding %s",
			after())
	}
	return out, nil
}

// unwrap takes off what a frame's flags add to its body.
func (f *id3Frame) unwrap(
	version byte, flags []byte, unsynchronized bool,
) error {
	if version == 2 {
		return nil
	}
	flag := flags[1]
	group, length := false, false
	if version == 3 {
		f.opaque = flag&0xc0 != 0 // compressed or encrypted
		group = flag&0x20 != 0
	} else {
		f.opaque = flag&0x0c != 0
		group, length = flag&0x40 != 0, flag&0x01 != 0
		unsynchronized = unsynchronized || flag&0x02 != 0
	}
	if f.opaque || len(f.body) == 0 {
		return nil
	}
	short := damagedID3("frame %s: it is shorter than its flags say", f.id)
	if group {
		if len(f.body) < 1 {
			return short
		}
		f.body = f.body[1:]
	}
	stated := -1
	if length {
		if len(f.body) < 4 {
			return short
		}
		var ok bool
		if stated, ok = syncsafe(f.body[:4]); !ok {
			return damagedID3("frame %s: its length isn't syncsafe", f.id)
		}
		f.body = f.body[4:]
	}
	if version == 4 && unsynchronized {
		return f.synchronize(stated)
	}
	return nil
}

// synchronize undoes a frame's unsynchronization, unless its bytes or its
// stated length show that it wasn't done. stated is -1 without a length.
func (f *id3Frame) synchronize(stated int) error {
	undone := synchronized(f.body)
	switch {
	case len(undone) == len(f.body) && (stated < 0 || stated == len(undone)):
	case stated < 0 && hasSync(f.body):
	case stated < 0:
		if !onlyNeededZeros(f.body) {
			return damagedID3("frame %s: it isn't clear whether it is "+
				"unsynchronized", f.id)
		}
		f.body = undone
	case stated == len(f.body):
	case stated == len(undone) && !hasSync(f.body):
		f.body = undone
	default:
		return fmt.Errorf("its ID3v2 tag is damaged: frame %s: its length "+
			"and bytes disagree about unsynchronization", f.id)
	}
	return nil
}

// oldIDs are the ID3v2.2 names of frames.
var oldIDs = map[string]string{
	"BUF": "RBUF", "CNT": "PCNT", "COM": "COMM", "CRA": "AENC",
	"ETC": "ETCO", "GEO": "GEOB", "IPL": "TIPL", "LNK": "LINK",
	"MCI": "MCDI", "MLL": "MLLT", "PIC": "APIC", "POP": "POPM",
	"REV": "RVRB", "SLT": "SYLT", "STC": "SYTC", "TAL": "TALB",
	"TBP": "TBPM", "TCM": "TCOM", "TCO": "TCON", "TCP": "TCMP",
	"TCR": "TCOP", "TDA": "TDAT", "TDY": "TDLY", "TEN": "TENC",
	"TFT": "TFLT", "TIM": "TIME", "TKE": "TKEY", "TLA": "TLAN",
	"TLE": "TLEN", "TMT": "TMED", "TOA": "TOPE", "TOF": "TOFN",
	"TOL": "TOLY", "TOR": "TDOR", "TOT": "TOAL", "TP1": "TPE1",
	"TP2": "TPE2", "TP3": "TPE3", "TP4": "TPE4", "TPA": "TPOS",
	"TPB": "TPUB", "TRC": "TSRC", "TRD": "TRDA", "TRK": "TRCK",
	"TS2": "TSO2", "TSA": "TSOA", "TSC": "TSOC", "TSP": "TSOP",
	"TSS": "TSSE", "TST": "TSOT", "TT1": "TIT1", "TT2": "TIT2",
	"TT3": "TIT3", "TXT": "TEXT", "TXX": "TXXX", "TYE": "TDRC",
	"UFI": "UFID", "ULT": "USLT", "WAF": "WOAF", "WAR": "WOAR",
	"WAS": "WOAS", "WCM": "WCOM", "WCP": "WCOP", "WPB": "WPUB",
	"WXX": "WXXX",
}

func modernID(id string, version byte) string {
	switch {
	case version == 2:
		if modern, ok := oldIDs[id]; ok {
			return modern
		}
	case version == 3 && id == "TORY":
		return "TDOR"
	case version == 3 && id == "IPLS":
		return "TIPL"
	}
	return id
}

// frameNames are TagLib's names for text and URL frames.
var frameNames = map[string]string{
	"TALB": "ALBUM", "TBPM": "BPM", "TCAT": "PODCASTCATEGORY",
	"TCMP": "COMPILATION", "TCOM": "COMPOSER", "TCON": "GENRE",
	"TCOP": "COPYRIGHT", "TDEN": "ENCODINGTIME", "TDES": "PODCASTDESC",
	"TDLY": "PLAYLISTDELAY", "TDOR": "ORIGINALDATE", "TDRC": "DATE",
	"TDRL": "RELEASEDATE", "TDTG": "TAGGINGDATE", "TENC": "ENCODEDBY",
	"TEXT": "LYRICIST", "TFLT": "FILETYPE", "TGID": "PODCASTID",
	"TIT1": "WORK", "TIT2": "TITLE", "TIT3": "SUBTITLE",
	"TKEY": "INITIALKEY", "TLAN": "LANGUAGE", "TLEN": "LENGTH",
	"TMED": "MEDIA", "TMOO": "MOOD", "TOAL": "ORIGINALALBUM",
	"TOFN": "ORIGINALFILENAME", "TOLY": "ORIGINALLYRICIST",
	"TOPE": "ORIGINALARTIST", "TOWN": "OWNER", "TPE1": "ARTIST",
	"TPE2": "ALBUMARTIST", "TPE3": "CONDUCTOR", "TPE4": "REMIXER",
	"TPOS": "DISCNUMBER", "TPRO": "PRODUCEDNOTICE", "TPUB": "LABEL",
	"TRCK": "TRACKNUMBER", "TRSN": "RADIOSTATION",
	"TRSO": "RADIOSTATIONOWNER", "TSO2": "ALBUMARTISTSORT",
	"TSOA": "ALBUMSORT", "TSOC": "COMPOSERSORT", "TSOP": "ARTISTSORT",
	"TSOT": "TITLESORT", "TSRC": "ISRC", "TSSE": "ENCODING",
	"TSST": "DISCSUBTITLE", "TYER": "DATE", "MVIN": "MOVEMENTNUMBER",
	"MVNM": "MOVEMENTNAME", "GRP1": "GROUPING",
	"WCOP": "COPYRIGHTURL", "WOAF": "FILEWEBPAGE", "WOAR": "ARTISTWEBPAGE",
	"WOAS": "AUDIOSOURCEWEBPAGE", "WORS": "RADIOSTATIONWEBPAGE",
	"WPAY": "PAYMENTWEBPAGE", "WPUB": "PUBLISHERWEBPAGE",
}

// userTextNames are the descriptions that TagLib gives names of its own.
var userTextNames = map[string]string{
	"MUSICBRAINZ ALBUM ID":         "MUSICBRAINZ_ALBUMID",
	"MUSICBRAINZ ARTIST ID":        "MUSICBRAINZ_ARTISTID",
	"MUSICBRAINZ ALBUM ARTIST ID":  "MUSICBRAINZ_ALBUMARTISTID",
	"MUSICBRAINZ RELEASE GROUP ID": "MUSICBRAINZ_RELEASEGROUPID",
	"MUSICBRAINZ RELEASE TRACK ID": "MUSICBRAINZ_RELEASETRACKID",
	"MUSICBRAINZ WORK ID":          "MUSICBRAINZ_WORKID",
	"ACOUSTID ID":                  "ACOUSTID_ID",
	"ACOUSTID FINGERPRINT":         "ACOUSTID_FINGERPRINT",
	"MUSICIP PUID":                 "MUSICIP_PUID",
}

const musicBrainzOwner = "http://musicbrainz.org"

// decode reads a frame. label is what to call it, name is what TagLib calls
// the tag in it, and ok is false if it holds data rather than text.
func (f id3Frame) decode() (label, name string, values []string, ok bool) {
	label = f.id
	if f.opaque || len(f.body) == 0 {
		return label, "", nil, false
	}
	described := func(prefix, description string) string {
		if description != "" {
			label += " " + description
		}
		if description == "" || strings.EqualFold(description, prefix) {
			return prefix
		}
		return prefix + ":" + strings.ToUpper(description)
	}
	switch {
	case f.id == "UFID":
		owner, id, found := strings.Cut(string(f.body), "\x00")
		if !found || owner != musicBrainzOwner {
			return label, "", nil, false
		}
		return label, "MUSICBRAINZ_TRACKID", nonEmpty([]string{id}), true
	case f.id == "COMM" || f.id == "USLT":
		if len(f.body) < 4 {
			return label, "", nil, false
		}
		// The language comes between the encoding and the text.
		parts, ok := texts(f.body[0], f.body[4:])
		if !ok || len(parts) == 0 {
			return label, "", nil, ok
		}
		kind := "COMMENT"
		if f.id == "USLT" {
			kind = "LYRICS"
		}
		name = described(kind, parts[0])
		if values = nonEmpty(parts[1:]); len(values) == 0 {
			// Without the NUL, what should be the text is the description.
			return f.id, "", nonEmpty(parts[:1]), true
		}
		return label, name, values, true
	case f.id == "TXXX" || f.id == "WXXX":
		parts, ok := texts(f.body[0], f.body[1:])
		if !ok || len(parts) == 0 {
			return label, "", nil, ok
		}
		if f.id == "WXXX" {
			return label, described("URL", parts[0]), nonEmpty(parts[1:]), true
		}
		label += " " + parts[0]
		name = strings.ToUpper(parts[0])
		if known, found := userTextNames[name]; found {
			name = known
		}
		return label, name, nonEmpty(parts[1:]), true
	case f.id[0] == 'T':
		values, ok := texts(f.body[0], f.body[1:])
		return label, frameNames[f.id], nonEmpty(values), ok
	case f.id[0] == 'W' && len(f.id) == 4:
		values, ok := texts(0, f.body)
		return label, frameNames[f.id], nonEmpty(values), ok
	}
	return label, "", nil, false
}

func nonEmpty(values []string) []string {
	return slices.DeleteFunc(values, func(v string) bool { return v == "" })
}

// texts decodes strings that are separated by NULs.
func texts(encoding byte, data []byte) ([]string, bool) {
	var out []string
	switch encoding {
	case 0: // Latin-1
		for part := range bytes.SplitSeq(data, []byte{0}) {
			out = append(out, latin1(part))
		}
	case 3: // UTF-8
		out = strings.Split(string(data), "\x00")
	case 1, 2: // UTF-16, with a byte order mark or big-endian
		if len(data)%2 != 0 {
			return nil, false
		}
		var order binary.ByteOrder = binary.BigEndian
		var units []uint16
		for ; len(data) > 0; data = data[2:] {
			if len(units) == 0 {
				switch string(data[:2]) {
				case "\xff\xfe":
					order = binary.LittleEndian
					continue
				case "\xfe\xff":
					order = binary.BigEndian
					continue
				}
			}
			if unit := order.Uint16(data); unit != 0 {
				units = append(units, unit)
				continue
			}
			out = append(out, string(utf16.Decode(units)))
			units = nil
		}
		out = append(out, string(utf16.Decode(units)))
	default:
		return nil, false
	}
	// The last string usually ends with a NUL.
	if len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out, true
}

func latin1(data []byte) string {
	runes := make([]rune, len(data))
	for i, b := range data {
		runes[i] = rune(b)
	}
	return string(runes)
}
