//go:build testhooks

package e2e

// What the sync tests share. Every run in a synced library checks that the one
// it is from stays as it was, byte for byte and time for time.

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// synced is an archive and the library that is synced from it.
type synced struct {
	t         *testing.T
	src, dst  library
	env       []string
	encodings string // where the encoder shim logs
}

// stamped is every file below a folder with its content and time.
func stamped(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrPermission) {
			return nil
		}
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[path] = info.ModTime().String()
		if info.Mode().IsRegular() {
			content, err := os.ReadFile(path)
			if err != nil && !errors.Is(err, fs.ErrPermission) {
				return err
			}
			out[path] += string(content)
		}
		return nil
	})
	assert.NoError(t, err)
	return out
}

// lameShim logs what is encoded and then runs lame.
func lameShim(t *testing.T) (dir, log string) {
	t.Helper()
	real, err := exec.LookPath("lame")
	assert.NoError(t, err)
	dir = t.TempDir()
	log = filepath.Join(dir, "log")
	script := "#!/bin/sh\ncase \"$*\" in *--decode*) ;; *) echo \"$*\" >> '" +
		log + "';; esac\nexec '" + real + "' \"$@\"\n"
	assert.NoError(t, os.WriteFile(
		filepath.Join(dir, "lame"), []byte(script), 0o755))
	return dir, log
}

// newSynced makes a synced library beside src, with extra settings.
func newSynced(t *testing.T, src library, extra string) synced {
	t.Helper()
	return newSyncedAs(t, src, "ipod", extra)
}

// newSyncedAs is newSynced with a folder of this name.
func newSyncedAs(t *testing.T, src library, name, extra string) synced {
	t.Helper()
	dst := library{t: t, root: filepath.Join(filepath.Dir(src.root), name)}
	assert.NoError(t, os.Mkdir(dst.root, 0o755))
	out := dst.jeeves("init", "--from", src.root)
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	dst.edit(".jeeves/library.toml", "[names]", extra+"\n[names]", 1)
	shim, log := lameShim(t)
	env := append(os.Environ(),
		"PATH="+shim+string(os.PathListSeparator)+os.Getenv("PATH"))
	return synced{t: t, src: src, dst: dst, env: env, encodings: log}
}

func (s synced) run(env []string, stdin string, args ...string) output {
	s.t.Helper()
	before := stamped(s.t, s.src.root)
	cmd := jeevesCommand(args...)
	cmd.Dir = s.dst.root
	cmd.Env = append(slices.Clone(s.env), env...)
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	assert.Equal(s.t, before, stamped(s.t, s.src.root), "the source changed")
	return output{cmd.ProcessState.ExitCode(), stdout.String(), stderr.String()}
}

func (s synced) jeeves(args ...string) output {
	s.t.Helper()
	return s.run(nil, "", args...)
}

// sync runs sync --yes, which has to work.
func (s synced) sync(args ...string) string {
	s.t.Helper()
	out := s.jeeves(append([]string{"sync", "--yes"}, args...)...)
	assert.Equal(s.t, 0, out.code, "%s%s", out.stdout, out.stderr)
	return out.stdout
}

// fails runs sync --yes, which has to fail, and returns its errors.
func (s synced) fails(args ...string) string {
	s.t.Helper()
	out := s.jeeves(append([]string{"sync", "--yes"}, args...)...)
	assert.Equal(s.t, 1, out.code, "%s%s", out.stdout, out.stderr)
	return out.stderr
}

// encoded is how often lame encoded since the last call.
func (s synced) encoded() int {
	s.t.Helper()
	text, err := os.ReadFile(s.encodings)
	if errors.Is(err, fs.ErrNotExist) {
		return 0
	}
	assert.NoError(s.t, err)
	assert.NoError(s.t, os.Remove(s.encodings))
	return bytes.Count(text, []byte("\n"))
}

// files are those of the synced library, apart from .jeeves.
func (s synced) files() []string {
	s.t.Helper()
	var out []string
	err := filepath.WalkDir(s.dst.root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Name() == ".jeeves" {
			return fs.SkipDir
		}
		if !d.IsDir() {
			rel, err := filepath.Rel(s.dst.root, path)
			out = append(out, rel)
			return err
		}
		return nil
	})
	assert.NoError(s.t, err)
	return out
}

// media is the content of each file of the synced library.
func (s synced) media() map[string]string {
	s.t.Helper()
	out := map[string]string{}
	for _, name := range s.files() {
		out[name] = s.dst.read(name)
	}
	return out
}

// settled checks that another sync changes and encodes nothing.
func (s synced) settled() {
	s.t.Helper()
	s.encoded()
	before := stamped(s.t, s.dst.root)
	assert.Equal(s.t, "no changes\n", s.sync())
	assert.Equal(s.t, 0, s.encoded())
	assert.Equal(s.t, before, stamped(s.t, s.dst.root), "a second sync wrote")
}

// addAlbum puts an album that isn't fixed yet in an archive, with a track for
// each tone.
func (l library) addAlbum(folder, artist, name string, tones ...int) {
	l.t.Helper()
	lock := "version = 1\nmetadata = \"none\"\n\n[item]\nalbum = \"" + name +
		"\"\nalbumartist = \"" + artist + "\"\n"
	for i, tone := range tones {
		n := strconv.Itoa(i + 1)
		file := "t" + n + ".flac"
		md5 := l.distinct(folder+"/"+file, tone)
		lock += "\n[file.\"1-0" + n + "\"]\nname = \"" + file +
			"\"\nhash = \"flac-md5:" + md5 + "\"\ntitle = \"T" +
			strconv.Itoa(tone) + "\"\ndisc = 1\nnumber = " + n + "\n"
	}
	l.write(folder+"/.jeeves/lock.toml", lock)
}

// archive has two albums.
func archive(t *testing.T) library {
	t.Helper()
	l := newLibrary(t, music)
	l.addAlbum("A/X", "A", "X", 1, 2)
	l.addAlbum("B/Y", "B", "Y", 3)
	return l
}

// distinct writes a FLAC whose audio differs from that of another tone enough
// that their MP3s do too, and returns its MD5.
func (l library) distinct(path string, tone int) string {
	l.t.Helper()
	return l.generate(path, fmt.Sprintf("distinct %d", tone),
		func() string { return l.encodeDistinct(path, tone) })
}

func (l library) encodeDistinct(path string, tone int) string {
	l.t.Helper()
	l.write(path, "")
	full := l.path(path)
	var pcm []byte
	for i := range 19_000 {
		sample := int16(i % (40 + 3*tone) * 300)
		pcm = binary.LittleEndian.AppendUint16(pcm, uint16(sample))
	}
	assert.NoError(l.t, os.WriteFile(full+".pcm", pcm, 0o644))
	run(l.t, "flac", "--silent", "--force", "--force-raw-format",
		"--sign=signed", "--endian=little", "--channels=1", "--bps=16",
		"--sample-rate=44100", "-o", full, full+".pcm")
	assert.NoError(l.t, os.Remove(full+".pcm"))
	return strings.TrimSpace(run(l.t, "metaflac", "--show-md5sum", full))
}

// sameAsNew checks that the library is what a new one with its settings would
// be, apart from the times in the manifests.
func (s synced) sameAsNew() {
	s.t.Helper()
	name := filepath.Base(s.dst.root) + "-new"
	other := s.at(s.t, filepath.Join(filepath.Dir(s.dst.root), name))
	assert.NoError(s.t, os.RemoveAll(other.dst.root))
	other.dst.write(".jeeves/library.toml", s.dst.read(".jeeves/library.toml"))
	other.sync()
	got, want := s.media(), other.media()
	for name := range got {
		if strings.HasSuffix(name, ".txt") {
			delete(got, name)
		}
	}
	assert.Equal(s.t, slices.Sorted(maps.Keys(want)), slices.Sorted(maps.Keys(got)))
	for name, content := range want {
		assert.True(s.t, got[name] == content, "%s differs from a new sync", name)
	}
	assert.Equal(s.t, other.records(), s.records())
}

// records are the manifests without what differs between two copies.
func (s synced) records() []string {
	s.t.Helper()
	found, err := filepath.Glob(s.dst.path(".jeeves/manifest/*.toml"))
	assert.NoError(s.t, err)
	var out []string
	for _, path := range found {
		content, err := os.ReadFile(path)
		assert.NoError(s.t, err)
		lines := slices.DeleteFunc(strings.Split(string(content), "\n"),
			func(line string) bool { return strings.HasPrefix(line, "modified = ") })
		out = append(out, strings.Join(lines, "\n"))
	}
	slices.Sort(out)
	return out
}
