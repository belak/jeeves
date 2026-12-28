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
