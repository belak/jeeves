//go:build testhooks

package e2e

import (
	"os"
	"strings"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestInitFrom(t *testing.T) {
	t.Parallel()
	src := archive(t)
	names := "# How I like it.\n[names]\n# Artist, then album.\n" +
		"path = [\"{{ albumartist }}\", \"{{ album }}\"]\n" +
		"file = \"{{ title }}\" # no numbers\nascii = true\n\n" +
		"[normalize]\ngain = \"track\"\n"
	src.write(".jeeves/library.toml", "version = 1\nkind = \"music\"\n"+names)
	dst := library{t: t, root: src.path("../ipod")}
	assert.NoError(t, os.Mkdir(dst.root, 0o755))
	before := stamped(t, src.root)
	out := dst.jeeves("init", "--from", "../library")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "created ")
	assert.Contains(t, out.stdout, "files are copied as they are unless `convert`")
	assert.Equal(t, before, stamped(t, src.root))

	text := dst.read(".jeeves/library.toml")
	for _, want := range []string{
		"version = 1", "kind = 'music'", "sync_from = '" + src.root + "'",
		"# convert = 'mp3-v0'", "# [sync]", "# cover_size = 500",
		"# cover_file = true", "# How I like it.", "# Artist, then album.",
		"# no numbers", "ascii = true",
	} {
		assert.Contains(t, text, want)
	}
	assert.NotContains(t, text, "gain")

	// The offered settings work.
	text = strings.NewReplacer("# convert", "convert", "# [sync]", "[sync]",
		"# cover_size", "cover_size", "# cover_file", "cover_file").Replace(text)
	dst.write(".jeeves/library.toml", text)
	out = dst.jeeves("sync", "--dry-run")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "to mp3-v0")

	// Another one can be synced from it, and offers the settings once.
	other := library{t: t, root: src.path("../dap")}
	assert.NoError(t, os.Mkdir(other.root, 0o755))
	out = other.jeeves("init", "--from", "../ipod")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	again := other.read(".jeeves/library.toml")
	assert.Equal(t, 1, strings.Count(again, "# convert = "), "%s", again)
	assert.Equal(t, 1, strings.Count(again, "cover_size = 500"), "%s", again)
	assert.Contains(t, again, "# How I like it.")
}

func TestInitFromRefuses(t *testing.T) {
	t.Parallel()
	src := archive(t)
	assert.NoError(t, os.Mkdir(src.path("../ipod"), 0o755))
	assert.NoError(t, os.Symlink(src.root, src.path("../link")))
	for _, c := range []struct{ dir, from, want string }{
		{"../ipod", "../ipod", "not the root of a library"},
		{"../ipod", "../library/A", "not the root of a library"},
		{"../ipod", "../gone", "no such file"},
		{"..", "library", "overlaps the library"},
		{"A", "..", "already in the library"},
		{".", ".", "already in the library"},
		{"../link", ".", "already in the library"},
	} {
		before := stamped(t, src.path(".."))
		out := src.jeeves("-C", c.dir, "init", "--from", c.from)
		assert.Equal(t, 1, out.code, "%v: %s", c, out.stdout)
		assert.Contains(t, out.stderr, c.want, "%v", c)
		assert.Equal(t, before, stamped(t, src.path("..")), "%v wrote", c)
	}
	for _, args := range [][]string{{"init"}, {"init", "music", "--from", "."}} {
		assert.Equal(t, 2, src.jeeves(args...).code, "%v", args)
	}
}

func TestSettingsAreChecked(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "")
	good := s.dst.read(".jeeves/library.toml")
	from := "sync_from = '" + src.root + "'"
	for _, c := range []struct{ old, new, want string }{
		{"[names]", "convert = \"mp3\"\n[names]", "convert must be one of"},
		{"[names]", "convert = 0\n[names]", "convert must be a string"},
		{"[names]", "[normalize]\nart = \"track\"\n[names]",
			"[normalize] can't be used with sync_from"},
		{from, "sync_from = \"../library\"", "must be an absolute path"},
		{from, "convert = \"mp3-v0\"", "convert needs sync_from"},
		{from, "[sync]\n", "[sync] needs sync_from"},
		{from, "sync_from = \"" + s.dst.root + "\"", "overlaps"},
		{from, "sync_from = \"" + src.path("..") + "\"", "overlaps"},
		{"[names]", "[sync]\ncover_size = 0\n[names]", "cover_size"},
		{"[names]", "[sync]\ncover_file = 1\n[names]", "cover_file"},
		{"[names]", "[sync]\nbogus = 1\n[names]", "unknown key: bogus"},
		{"[names]", "[sync]\ninclude = \"A\"\n[names]", "include"},
		{"[names]", "[sync]\nexclude = [\"../A\"]\n[names]", "exclude"},
	} {
		s.dst.write(".jeeves/library.toml", strings.Replace(good, c.old, c.new, 1))
		for _, command := range []string{"sync", "status"} {
			out := s.jeeves(command)
			assert.Equal(t, 1, out.code, "%v", c)
			assert.Contains(t, out.stderr, c.want, "%v", c)
		}
		assert.Equal(t, []string(nil), s.files())
	}
}

func TestOnlySyncAndStatusWork(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "")
	s.sync()
	for _, args := range [][]string{
		{"import", "--yes", "--keep-tags", "../rip"},
		{"edit", "A/X"}, {"fix", "--yes"}, {"fix", "--dry-run", "A/X"},
		{"update", "--yes"}, {"rm", "--yes", "A/X/01. T1.flac"},
	} {
		before := stamped(t, s.dst.root)
		out := s.jeeves(args...)
		assert.Equal(t, 1, out.code, "%v: %s", args, out.stdout)
		assert.Contains(t, out.stderr, "synced from "+src.root, "%v", args)
		assert.Equal(t, before, stamped(t, s.dst.root), "%v wrote", args)
	}
	for _, args := range [][]string{
		{"fix", "../ipod/A/X"}, {"rm", "--yes", "../ipod/A/X/01. T1.flac"},
	} {
		out := src.jeeves(args...)
		assert.Equal(t, 1, out.code, "%v", args)
		assert.Contains(t, out.stderr, "synced from", "%v", args)
	}
	out := src.jeeves("sync")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "not a synced library")
}

func TestImportRefusesASyncedLibrary(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "")
	s.sync()
	src.write("../rip/notes.txt", "")
	src.write("../ipod/A/X/cover.jpg", jpg(t, 30, 30, 1))
	assert.NoError(t, os.Symlink("ipod/A/X", src.path("../link")))
	assert.NoError(t, os.Symlink("ipod/A/X/cover.jpg", src.path("../link.jpg")))
	for _, args := range [][]string{
		{"../ipod"}, {"../ipod/A"}, {"../ipod/A/X"}, {"../link"},
		{"--cover", "../ipod/A/X/cover.jpg", "../rip"},
		{"--cover", "../link.jpg", "../rip"},
	} {
		out := src.jeeves(append([]string{"import", "--yes", "--keep-tags"}, args...)...)
		assert.Equal(t, 1, out.code, "%v", args)
		assert.Contains(t, out.stderr, "is a synced library", "%v", args)
	}
	// One that the input holds.
	assert.NoError(t, os.Mkdir(src.path("../disk"), 0o755))
	assert.NoError(t, os.Rename(s.dst.root, src.path("../disk/ipod")))
	out := src.jeeves("import", "--yes", "--keep-tags", "../disk")
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "is a synced library")
}

func TestSyncCopies(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "")
	out := s.jeeves("sync", "--dry-run")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "A/X: copy 2 files")
	assert.Contains(t, out.stdout, "B/Y: copy 1 file")
	assert.Equal(t, []string(nil), s.files())
	assert.False(t, s.dst.exists(".jeeves/syncing"))

	// Without a terminal, it doesn't ask.
	out = s.jeeves("sync")
	assert.Equal(t, 1, out.code)
	assert.Equal(t, []string(nil), s.files())

	got := s.sync()
	assert.Contains(t, got, "synced 2 items")
	assert.Equal(t, []string{
		"A/X/01. T1.flac", "A/X/02. T2.flac", "B/Y/01. T3.flac",
	}, s.files())
	tags := s.dst.tags("A/X/02. T2.flac")
	for _, want := range []string{"ALBUM=X", "TITLE=T2", "TRACKNUMBER=2", "TRACKTOTAL=2"} {
		assert.SliceContains(t, tags, want)
	}
	assert.False(t, s.dst.exists(".jeeves/syncing"))
	assert.False(t, s.dst.exists(".jeeves/staging"))
	assert.Equal(t, 0, s.encoded())
	s.settled()

	out = s.jeeves("status")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Equal(t, "2 items\n", out.stdout)
}

func TestSyncConverts(t *testing.T) {
	t.Parallel()
	src := archive(t)
	s := newSynced(t, src, "convert = \"mp3-v5\"")
	out := s.sync()
	assert.Contains(t, out, "A/X: convert 2 files to mp3-v5")
	assert.Equal(t, 3, s.encoded())
	assert.Equal(t, []string{
		"A/X/01. T1.mp3", "A/X/02. T2.mp3", "B/Y/01. T3.mp3",
	}, s.files())
	tags := s.dst.taglib("tags", "A/X/02. T2.mp3")
	for _, want := range []string{"TRACKNUMBER=2/2", "DISCNUMBER=1/1", "TITLE=T2"} {
		assert.SliceContains(t, tags, want)
	}
	assert.NotContains(t, strings.Join(tags, "\n"), "TOTAL")
	s.settled()

	// Tags and names change without encoding.
	src.write("A/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	assert.Contains(t, s.sync(), "A/X: change tags of 2 files")
	assert.SliceContains(t, s.dst.taglib("tags", "A/X/01. T1.mp3"), "GENRE=Jazz")
	s.dst.edit(".jeeves/library.toml", "{{ title }}", "{{ title }}!", 1)
	assert.Contains(t, s.sync(), "B/Y: rename 1 file")
	assert.Equal(t, 0, s.encoded())
	s.settled()
}

func TestSyncReviewAndStatus(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	before := s.dst.read(".jeeves/library.toml")
	assert.Equal(t, "A/X: copy 2 files\nB/Y: copy 1 file\n"+
		"needs about 93 kB of space, 1.0 MB free\n",
		s.run([]string{"JEEVES_FREE=1000000"}, "", "sync", "--dry-run").stdout)
	assert.Equal(t, before, s.dst.read(".jeeves/library.toml"))
	assert.Equal(t, []string(nil), s.files())
	all := s.run(nil, "", "sync", "--dry-run", "--all").stdout
	assert.Contains(t, all, "  01. T1.flac: copy\n")

	out := s.run(nil, "", "status")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, out.stdout, "2 items, 2 out of date\n")
	s.sync()
	assert.Equal(t, "2 items\n", s.run(nil, "", "status").stdout)
	s.src.remove(t, "B/Y")
	s.src.write("A/X/.jeeves/overrides.toml", "[item]\ngenre = \"Jazz\"\n")
	out = s.run(nil, "", "status", "B")
	assert.Contains(t, out.stdout, "B/Y")
	assert.NotContains(t, out.stdout, "A/X")
	assert.Equal(t, 2, len(s.files())-1)
}

func (l library) remove(t *testing.T, path string) {
	t.Helper()
	assert.NoError(t, os.RemoveAll(l.path(path)))
}

func TestOneSyncOfALibraryAtATime(t *testing.T) {
	t.Parallel()
	s := newSynced(t, archive(t), "")
	// The second runs while the first copies.
	out := s.dst.run(t, "JEEVES_RUN_AT=made:"+shellJeeves()+" sync --yes 2>>locked; true",
		"sync", "--yes")
	assert.Equal(t, 0, out.code, "%s", out.stderr)
	assert.Contains(t, s.dst.read("locked"), "another run of jeeves")
}

func TestBooksCantBeSynced(t *testing.T) {
	t.Parallel()
	src := newLibrary(t, "version = 1\nkind = \"books\"\n\n"+
		"[names]\npath = [\"{{ title }}\"]\nfile = \"{{ title }}\"\n")
	dst := library{t: t, root: src.path("../ipod")}
	assert.NoError(t, os.Mkdir(dst.root, 0o755))
	out := dst.jeeves("init", "--from", src.root)
	assert.Equal(t, 1, out.code)
	assert.Contains(t, out.stderr, "can't be synced")
	assert.False(t, dst.exists(".jeeves"))
}

func TestSyncReencodesWhenSampleRateChanges(t *testing.T) {
	t.Parallel()
	long := cd.with(func(s *sound) { s.seconds = 1.5 })
	src := untagged(t, []string{"0.flac"}, []sound{long})
	src.fix(".")
	entries, err := os.ReadDir(src.path("A/Name"))
	assert.NoError(t, err)
	var name string
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".flac") {
			name = "A/Name/" + entry.Name()
		}
	}
	assert.True(t, name != "")
	before := src.hash(name)
	s := newSynced(t, src, "convert = \"mp3-v5\"")
	s.sync()
	assert.Equal(t, 1, s.encoded())
	middle := newSyncedAs(t, src, "middle", "")
	middle.sync()
	device := newSyncedAs(t, middle.dst, "device", "convert = \"mp3-v5\"")
	device.sync()
	assert.Equal(t, 1, device.encoded())

	src.raw(name, long.data(0), 32_000)
	assert.Equal(t, before, src.hash(name))
	out := s.sync()
	assert.Equal(t, 1, s.encoded(), "%s", out)
	s.settled()
	middle.sync()
	out = device.sync()
	assert.Equal(t, 1, device.encoded(), "%s", out)
	device.settled()

	// Old manifests remain readable and rebuild once when the legacy hash
	// didn't describe the source's playback properties.
	manifest := ".jeeves/manifest/1.toml"
	var legacy []string
	for line := range strings.SplitSeq(s.dst.read(manifest), "\n") {
		if !strings.HasPrefix(line, "fingerprint = ") &&
			!strings.HasPrefix(line, "source_fingerprint = ") {
			legacy = append(legacy, line)
		}
	}
	s.dst.write(manifest, strings.Join(legacy, "\n"))
	s.sync()
	assert.Equal(t, 1, s.encoded())
	s.settled()
}
