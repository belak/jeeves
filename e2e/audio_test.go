//go:build testhooks

package e2e

// Generated audio, and what the gain and conversion tests share.

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// sound is how a piece of audio is generated and stored.
type sound struct {
	rate, bits, channels int
	seconds, level       float64
	// mask makes a WAV say which speakers its channels are for.
	mask uint32
	// plain leaves a WAV's format as it was before there were speakers.
	plain bool
}

var cd = sound{rate: 44_100, bits: 16, channels: 1, seconds: 0.5, level: 0.3}

func (s sound) with(change func(*sound)) sound {
	change(&s)
	return s
}

func (s sound) width() int { return (s.bits + 7) / 8 }

// data is the samples as FLAC hashes them: signed, little endian, and in as
// few bytes as the bits need. The first ones of a loud sound are at both
// limits.
func (s sound) data(seed int) []byte {
	random := rand.New(rand.NewPCG(uint64(seed), 1))
	full := int64(1) << (s.bits - 1)
	var out []byte
	for i := range int(float64(s.rate) * s.seconds) {
		for c := range s.channels {
			pitch := float64(300 + 100*c + seed)
			wave := math.Sin(2*math.Pi*pitch*float64(i)/float64(s.rate))*0.8 +
				random.Float64()*0.4 - 0.2
			v := int64(s.level * wave * float64(full))
			if i < 2 && s.level >= 0.5 {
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

func (s sound) md5(seed int) string {
	return fmt.Sprintf("%x", md5.Sum(s.data(seed)))
}

// chunk is one part of a WAV.
func chunk(id string, content []byte) []byte {
	out := binary.LittleEndian.AppendUint32([]byte(id), uint32(len(content)))
	out = append(out, content...)
	if len(content)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

func riff(chunks ...[]byte) []byte {
	body := []byte("WAVE")
	for _, c := range chunks {
		body = append(body, c...)
	}
	out := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(body)))
	return append(out, body...)
}

// format is a WAV's description of its audio, of this kind.
func (s sound) format(kind int) []byte {
	le := binary.LittleEndian
	frame := s.width() * s.channels
	bits := s.width() * 8
	extensible := kind == 1 && !s.plain &&
		(s.channels > 2 || s.bits != 8 && s.bits != 16 || s.mask != 0)
	if extensible {
		kind = 0xfffe
	}
	out := le.AppendUint16(nil, uint16(kind))
	out = le.AppendUint16(out, uint16(s.channels))
	out = le.AppendUint32(out, uint32(s.rate))
	out = le.AppendUint32(out, uint32(s.rate*frame))
	out = le.AppendUint16(out, uint16(frame))
	out = le.AppendUint16(out, uint16(bits))
	if extensible {
		mask := s.mask
		if mask == 0 {
			mask = []uint32{4, 3, 7, 0x33, 0x37, 0x3f, 0x13f, 0x63f}[s.channels-1]
		}
		out = le.AppendUint16(out, 22)
		out = le.AppendUint16(out, uint16(s.bits))
		out = le.AppendUint32(out, mask)
		out = append(out, "\x01\x00\x00\x00\x00\x00\x10\x00"+
			"\x80\x00\x00\xaa\x00\x38\x9b\x71"...)
	}
	return out
}

// samplesAsWAV are the data chunk of a WAV, where the highest bits of each
// sample count, and 8 bits are unsigned.
func (s sound) samplesAsWAV(seed int) []byte {
	data := s.data(seed)
	width := s.width()
	shift := width*8 - s.bits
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

func (s sound) wav(seed int) []byte {
	return riff(chunk("fmt ", s.format(1)),
		chunk("data", s.samplesAsWAV(seed)))
}

// audio writes the audio in the format that the name says, without tags.
func (l library) audio(path string, s sound, seed int) {
	l.t.Helper()
	ext := strings.ToLower(filepath.Ext(path))
	l.generate(path, fmt.Sprintf("audio %s %+v %d", ext, s, seed),
		func() string { l.encodeAudio(path, s, seed); return "" })
}

func (l library) encodeAudio(path string, s sound, seed int) {
	l.t.Helper()
	l.write(path, "")
	full := l.path(path)
	wav := full + ".source.wav"
	assert.NoError(l.t, os.WriteFile(wav, s.wav(seed), 0o644))
	switch strings.ToLower(filepath.Ext(path)) {
	case ".flac":
		run(l.t, "flac", "--silent", "--force", "--lax", "-0",
			"-o", full, wav)
	case ".aif", ".aiff", ".aifc":
		flac := full + ".source.flac"
		run(l.t, "flac", "--silent", "--lax", "-0", "-o", flac, wav)
		args := []string{"--silent", "--force", "-d", "--force-aiff-format"}
		if strings.EqualFold(filepath.Ext(path), ".aifc") {
			args = []string{"--silent", "--force", "-d",
				"--force-aiff-c-sowt-format"}
		}
		run(l.t, "flac", append(args, "-o", full, flac)...)
		assert.NoError(l.t, os.Remove(flac))
	case ".mp3":
		args := []string{"--silent", "-V5"}
		if s.channels == 1 {
			args = append(args, "-m", "m")
		}
		run(l.t, "lame", append(args, wav, full)...)
	default:
		assert.NoError(l.t, os.WriteFile(full, s.wav(seed), 0o644))
	}
	assert.NoError(l.t, os.Remove(wav))
}

// named are tags that put a file in "A/Album".
func named(number int) []tag {
	return []tag{
		{"ALBUM", "Album"}, {"ALBUMARTIST", "A"},
		{"TITLE", fmt.Sprintf("T%d", number)},
		{"TRACKNUMBER", fmt.Sprint(number)},
	}
}

func imported1(number int) string {
	return fmt.Sprintf("A/Album/%02d. T%d.flac", number, number)
}

var keepImport = []string{"import", "--yes", "--keep-tags", "../rip"}

// ownCache is a cache that no other test fills.
func ownCache(t *testing.T) string { return "XDG_CACHE_HOME=" + t.TempDir() }

// gains are a file's ReplayGain tags.
func (l library) gains(path string) map[string]string {
	l.t.Helper()
	out := map[string]string{}
	for _, line := range l.taglib("tags", path) {
		name, value, _ := strings.Cut(line, "=")
		if rest, ok := strings.CutPrefix(name, "REPLAYGAIN_"); ok {
			out[rest] = value
		}
	}
	return out
}

// assertGains compares the tags of files with what rsgain says about them.
func (l library) assertGains(folder string, album bool, names ...string) {
	l.t.Helper()
	args := []string{
		"custom", "--album", "--tagmode=s", "--loudness=-18", "--output",
		"--quiet", "--",
	}
	cmd := exec.Command("rsgain", append(args, names...)...)
	cmd.Dir = l.path(folder)
	out, err := cmd.Output()
	assert.NoError(l.t, err)
	rows := strings.Split(strings.TrimSpace(string(out)), "\n")[1:]
	assert.Equal(l.t, len(names)+1, len(rows), "%s", out)
	columns := func(row string) (string, string) {
		c := strings.Split(row, "\t")
		return c[2] + " dB", c[3]
	}
	for i, name := range names {
		want := map[string]string{}
		want["TRACK_GAIN"], want["TRACK_PEAK"] = columns(rows[i])
		if album {
			want["ALBUM_GAIN"], want["ALBUM_PEAK"] = columns(rows[len(names)])
		}
		assert.Equal(l.t, want, l.gains(folder+"/"+name), "%s", name)
	}
}

// counting is a PATH on which each run of the program is noted in a file.
func counting(t *testing.T, program string) (env string, runs func() []string) {
	t.Helper()
	real, err := exec.LookPath(program)
	assert.NoError(t, err)
	notes := filepath.Join(t.TempDir(), "runs")
	folder := fake(t, program,
		`echo "$*" >> `+notes+`; exec `+real+` "$@"`)
	return "PATH=" + folder + ":" + os.Getenv("PATH"), func() []string {
		out, _ := os.ReadFile(notes)
		return strings.Split(string(out), "\n")[:strings.Count(string(out), "\n")]
	}
}

// link puts a program into a folder that is used as PATH.
func link(t *testing.T, folder, program string) string {
	t.Helper()
	real, err := exec.LookPath(program)
	assert.NoError(t, err)
	err = os.Symlink(real, filepath.Join(folder, program))
	assert.True(t, err == nil || os.IsExist(err), "%v", err)
	return real
}

// hash is the content hash of a file without tags.
func (l library) hash(path string) string {
	l.t.Helper()
	if filepath.Ext(path) == ".mp3" {
		return fmt.Sprintf("mpeg-md5:%x", md5.Sum([]byte(l.read(path))))
	}
	return "flac-md5:" + l.md5(path)
}

// raw encodes 16-bit mono samples at a rate.
func (l library) raw(path string, data []byte, rate int) {
	l.t.Helper()
	pcm := l.path(path) + ".pcm"
	assert.NoError(l.t, os.WriteFile(pcm, data, 0o644))
	run(l.t, "flac", "--silent", "--force", "--force-raw-format",
		"--sign=signed", "--endian=little", "--channels=1", "--bps=16",
		fmt.Sprintf("--sample-rate=%d", rate), "-o", l.path(path), pcm)
	assert.NoError(l.t, os.Remove(pcm))
}
