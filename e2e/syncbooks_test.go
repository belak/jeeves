//go:build testhooks

package e2e

// Syncing books with the command line, and killing it.

import (
	"archive/zip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// addBooks makes a series from books with these titles, and fixes it.
func (l library) addBooks(series string, titles ...string) {
	l.t.Helper()
	folder := "T/" + series
	lock := "version = 1\nmetadata = 'none'\n\n[item]\nseries = '" + series +
		"'\nseries_author = 'T'\n"
	for i, title := range titles {
		name := fmt.Sprintf("b%02d", i+1)
		l.epub(folder+"/"+name+".epub", title, "")
		lock += fmt.Sprintf("\n[file.%s]\nname = '%s.epub'\nhash = "+
			"'epub-text-sha256:%x'\ntitle = '%s'\nauthor = ['T']\n"+
			"series_index = '%d'\n", name, name,
			sha256.Sum256([]byte(title)), title, i+1)
	}
	l.write(folder+"/.jeeves/lock.toml", lock)
	l.fixes(folder)
}

func (l library) fixes(folder string) {
	l.t.Helper()
	out := l.jeeves("fix", "--yes", folder)
	assert.Equal(l.t, 0, out.code, "%s%s", out.stdout, out.stderr)
}

// fakeKepubify stands in for kepubify, and adds its markup to the chapters.
func fakeKepubify(args []string) error {
	if len(args) != 3 || args[0] != "-o" {
		return fmt.Errorf("unexpected: %q", args)
	}
	in, err := zip.OpenReader(args[2])
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	file, err := os.Create(args[1])
	if err != nil {
		return err
	}
	out := zip.NewWriter(file)
	for _, entry := range in.File {
		text, err := fs.ReadFile(in, entry.Name)
		if err != nil {
			return err
		}
		if strings.HasSuffix(entry.Name, ".xhtml") {
			text = []byte(strings.NewReplacer("<p>", `<p><span class="koboSpan" `+
				`id="kobo.1.1">`, "</p>", "</span></p>").Replace(string(text)))
		}
		w, err := out.Create(entry.Name)
		if err == nil {
			_, err = w.Write(text)
		}
		if err != nil {
			return err
		}
	}
	return errors.Join(out.Close(), file.Close())
}

// withKepubify finds the stand-in first.
func (s synced) withKepubify() synced {
	s.env = append(slices.Clone(s.env), "PATH="+scripts+
		string(os.PathListSeparator)+os.Getenv("PATH"))
	return s
}

// A sync that is killed at any point is finished by the next one, which leaves
// what KOReader wrote alone.
func TestASyncOfBooksThatIsKilled(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ convert, extension string }{
		"copies": {"", ".epub"},
		"KEPUBs": {"convert = \"kepub\"", ".kepub.epub"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			killBooksEverywhere(t, c.convert, c.extension)
		})
	}
}

func killBooksEverywhere(t *testing.T, convert, extension string) {
	t.Helper()
	src := newLibrary(t, "version = 1\nkind = \"books\"\n\n[names]\n"+
		"path = [\"{{ series_author }}\", \"{{ series_or_title }}\"]\n"+
		"file = \"{{ position }} - {{ title }}\"\n")
	src.addBooks("Discworld", "Mort", "Sourcery", "Eric")
	src.addBooks("Gone", "Gone")
	src.addBooks("Same", "Same")
	s := newSynced(t, src, convert).withKepubify()
	s.sync()
	s.dst.read("T/Discworld/01 - Mort" + extension)
	progress := map[string]string{}
	for _, book := range []string{"Discworld/01 - Mort", "Gone/01 - Gone",
		"Same/01 - Same"} {
		path := "T/" + book + ".sdr/metadata.epub.lua"
		progress[path] = "at " + book
		s.dst.write(path, progress[path])
	}

	// A new book in a series that is renamed, with a removed book and two that
	// swap their names, another series in its old folder, and one that is gone.
	// That other one isn't fixed, since its folder in the source would then be
	// the one of the first, which sync takes for the same item.
	assert.Equal(t, 0, src.jeeves("rm", "--yes",
		"T/Discworld/03 - Eric.epub").code)
	src.epub("../more/x.epub", "Pyramids", "")
	out := src.jeeves("import", "--yes", "--keep-tags", "--to", "T/Discworld",
		"../more")
	assert.Equal(t, 0, out.code, "%s%s", out.stdout, out.stderr)
	src.edit("T/Discworld/.jeeves/lock.toml", "series = 'Discworld'",
		"series = 'Disc'", 1)
	src.edit("T/Discworld/.jeeves/lock.toml", "'Mort'", "'swapping'", 1)
	src.edit("T/Discworld/.jeeves/lock.toml", "'Sourcery'", "'Mort'", 1)
	src.edit("T/Discworld/.jeeves/lock.toml", "'swapping'", "'Sourcery'", 1)
	src.edit("T/Discworld/.jeeves/lock.toml", "'1'", "'0'", 1)
	src.edit("T/Discworld/.jeeves/lock.toml", "'2'", "'1'", 1)
	src.edit("T/Discworld/.jeeves/lock.toml", "'0'", "'2'", 1)
	src.fixes("T/Discworld")
	src.edit("T/Same/.jeeves/lock.toml", "series = 'Same'",
		"series = 'Discworld'", 1)
	src.remove(t, "T/Gone")

	newer := newSyncedAs(t, src, "new", convert).withKepubify()
	newer.sync()
	want := newer.media()
	assert.Equal(t, 4, len(want), "%v", newer.files())
	for path, text := range progress {
		want[path] = text
	}

	// Each run gets a copy of its own, so they can run at the same time.
	const points = 60
	finished := make([]bool, points)
	t.Run("at", func(t *testing.T) {
		for i := range points {
			t.Run(fmt.Sprint(i+1), func(t *testing.T) {
				t.Parallel()
				one := s.copyTo(t, filepath.Join(t.TempDir(), "reader")).
					withKepubify()
				finished[i] = !one.killedAt(i + 1)
				for path, text := range progress {
					assert.Equal(t, text, one.dst.read(path))
				}
				one.sync()
				one.assertNew(want)
				assert.Equal(t, "no changes\n", one.sync())
			})
		}
	})
	assert.False(t, finished[0])
	assert.True(t, finished[points-1], "there are more points than %d", points)
}

func TestSyncingBooksFromTheCommandLine(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, "version = 1\nkind = \"books\"\n\n[names]\n"+
		"path = [\"{{ series_author }}\", \"{{ series_or_title }}\"]\n"+
		"file = \"{{ position }} - {{ title }}\"\n")
	src.addBooks("Discworld", "Mort", "Sourcery")
	s := newSynced(t, src, "")
	assert.Contains(t, s.sync(), "T/Discworld: copy 2 files\n")
	s.settled()
	assert.Equal(t, "1 item\n", s.jeeves("status").stdout)
	info, err := os.Stat(s.dst.path("T/Discworld/01 - Mort.epub"))
	assert.NoError(t, err)
	assert.Equal(t, 0o644, info.Mode().Perm())

	assert.Equal(t, 0, src.jeeves("rm", "--yes",
		"T/Discworld/01 - Mort.epub").code)
	assert.Contains(t, s.jeeves("status").stdout,
		"T/Discworld: remove 1 file\n1 item, 1 out of date\n")
	assert.Contains(t, s.sync(), "T/Discworld: remove 1 file\n")
	assert.Equal(t, "T/Discworld/02 - Sourcery.epub",
		strings.Join(s.files(), " "))
}

func TestSyncWithoutKepubify(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, "version = 1\nkind = \"books\"\n\n[names]\n"+
		"path = [\"{{ series_author }}\", \"{{ series_or_title }}\"]\n"+
		"file = \"{{ title }}\"\n")
	src.addBooks("Discworld", "Mort")
	s := newSynced(t, src, "convert = \"kepub\"")
	out := s.run([]string{"PATH=" + t.TempDir()}, "", "sync", "--yes")
	assert.Equal(t, 1, out.code)
	assert.Equal(t, "", out.stdout, "it is said before the review")
	assert.Contains(t, out.stderr, "error: converting needs kepubify")
	assert.Zero(t, s.files())
}
