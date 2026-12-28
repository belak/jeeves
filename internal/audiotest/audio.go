// Package audiotest generates audio and tags for tests.
package audiotest

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
)

// Sound is how a piece of audio is generated and stored.
type Sound struct {
	Rate, Bits, Channels int
	Seconds, Level       float64
	// Mask makes a WAV say which speakers its channels are for.
	Mask uint32
	// Plain leaves a WAV's format as it was before there were speakers.
	Plain bool
}

// CD is half a second in mono.
var CD = Sound{Rate: 44_100, Bits: 16, Channels: 1, Seconds: 0.5, Level: 0.3}

// With returns a changed copy.
func (s Sound) With(change func(*Sound)) Sound {
	change(&s)
	return s
}

func (s Sound) width() int { return (s.Bits + 7) / 8 }

// Data is the samples as FLAC hashes them: signed, little endian, and in as
// few bytes as the bits need. The first ones of a loud sound are at both
// limits.
func (s Sound) Data(seed int) []byte {
	random := rand.New(rand.NewPCG(uint64(seed), 1))
	full := int64(1) << (s.Bits - 1)
	var out []byte
	for i := range int(float64(s.Rate) * s.Seconds) {
		for c := range s.Channels {
			pitch := float64(300 + 100*c + seed)
			wave := math.Sin(2*math.Pi*pitch*float64(i)/float64(s.Rate))*0.8 +
				random.Float64()*0.4 - 0.2
			v := int64(s.Level * wave * float64(full))
			if i < 2 && s.Level >= 0.5 {
				v = []int64{-full, full - 1}[i]
			}
			v = max(-full, min(full-1, v))
			var b [8]byte
			binary.LittleEndian.PutUint64(b[:], uint64(v))
			out = append(out, b[:s.width()]...)
		}
	}
	return out
}

// MD5 is that of the samples, as a FLAC's header has it.
func (s Sound) MD5(seed int) string {
	return fmt.Sprintf("%x", md5.Sum(s.Data(seed)))
}

// Chunk is one part of a WAV.
func Chunk(id string, content []byte) []byte {
	out := binary.LittleEndian.AppendUint32([]byte(id), uint32(len(content)))
	out = append(out, content...)
	if len(content)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

// RIFF is a WAV of these chunks.
func RIFF(chunks ...[]byte) []byte {
	body := []byte("WAVE")
	for _, c := range chunks {
		body = append(body, c...)
	}
	out := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body)))
	return append(out, body...)
}

// Format is a WAV's description of its audio, of this kind.
func (s Sound) Format(kind int) []byte {
	le := binary.LittleEndian
	frame := s.width() * s.Channels
	bits := s.width() * 8
	extensible := kind == 1 && !s.Plain &&
		(s.Channels > 2 || s.Bits != 8 && s.Bits != 16 || s.Mask != 0)
	if extensible {
		kind = 0xfffe
	}
	out := le.AppendUint16(nil, uint16(kind))
	out = le.AppendUint16(out, uint16(s.Channels))
	out = le.AppendUint32(out, uint32(s.Rate))
	out = le.AppendUint32(out, uint32(s.Rate*frame))
	out = le.AppendUint16(out, uint16(frame))
	out = le.AppendUint16(out, uint16(bits))
	if extensible {
		mask := s.Mask
		if mask == 0 {
			mask = []uint32{4, 3, 7, 0x33, 0x37, 0x3f, 0x13f, 0x63f}[s.Channels-1]
		}
		out = le.AppendUint16(out, 22)
		out = le.AppendUint16(out, uint16(s.Bits))
		out = le.AppendUint32(out, mask)
		out = append(out, "\x01\x00\x00\x00\x00\x00\x10\x00"+
			"\x80\x00\x00\xaa\x00\x38\x9b\x71"...)
	}
	return out
}

// WAVData is the data chunk of a WAV, where the highest bits of each sample
// count, and 8 bits are unsigned.
func (s Sound) WAVData(seed int) []byte {
	data := s.Data(seed)
	width := s.width()
	shift := width*8 - s.Bits
	for i := 0; i < len(data); i += width {
		var b [8]byte
		copy(b[:], data[i:i+width])
		v := binary.LittleEndian.Uint64(b[:]) << shift
		if width == 1 {
			v += 128
		}
		binary.LittleEndian.PutUint64(b[:], v)
		copy(data[i:i+width], b[:])
	}
	return data
}

// WAV is a whole file.
func (s Sound) WAV(seed int) []byte {
	return RIFF(Chunk("fmt ", s.Format(1)), Chunk("data", s.WAVData(seed)))
}

// Syncsafe is a number as ID3v2 has it, with seven bits in each byte.
func Syncsafe(n int) string {
	return string([]byte{byte(n >> 21 & 127), byte(n >> 14 & 127),
		byte(n >> 7 & 127), byte(n & 127)})
}

// RawTag is an ID3v2 tag with these flags and content.
func RawTag(version, flags int, content string) string {
	return "ID3" + string([]byte{byte(version), 0, byte(flags)}) +
		Syncsafe(len(content)) + content
}

// Frame is an ID3v2.3 or 2.4 frame with a stated size and these flags.
func Frame(id string, version, size int, flags, body string) string {
	encoded := Syncsafe(size)
	if version == 3 {
		encoded = string(binary.BigEndian.AppendUint32(nil, uint32(size)))
	}
	return id + encoded + flags + body
}

// ID3 is an ID3v2 tag of a version, with these frames' IDs and bodies.
func ID3(version int, frames ...[2]string) string {
	var body strings.Builder
	for _, frame := range frames {
		size := len(frame[1])
		if version == 2 {
			body.WriteString(frame[0])
			body.Write(binary.BigEndian.AppendUint32(nil, uint32(size))[1:])
			body.WriteString(frame[1])
			continue
		}
		body.WriteString(Frame(frame[0], version, size, "\x00\x00", frame[1]))
	}
	return RawTag(version, 0, body.String())
}

// ID3v1 is a tag for the end of a file.
func ID3v1(title string) string {
	return "TAG" + title + strings.Repeat("\x00", 124-len(title)) + "\xff"
}

// APE is a tag without a header.
func APE(key, value string) string {
	le := binary.LittleEndian
	item := le.AppendUint32(nil, uint32(len(value)))
	item = le.AppendUint32(item, 0)
	item = append(append(item, key+"\x00"...), value...)
	footer := []byte("APETAGEX")
	footer = le.AppendUint32(footer, 2000)
	footer = le.AppendUint32(footer, uint32(len(item)+32))
	footer = le.AppendUint32(footer, 1)
	footer = append(footer, make([]byte, 12)...)
	return string(item) + string(footer)
}

// Lyrics3 is a tag with these fields.
func Lyrics3(fields string) string {
	begin := "LYRICSBEGIN" + fields
	return begin + fmt.Sprintf("%06d", len(begin)) + "LYRICS200"
}
