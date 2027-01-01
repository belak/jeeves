//go:build testhooks

package core_test

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

// device is a library that is synced from the synced one.
func (s *shelves) device(name, settings string) *shelves {
	s.t.Helper()
	d := &shelves{t: s.t, kind: &notes{}, src: s.dst,
		dst: filepath.Join(filepath.Dir(s.dst), name), own: map[string]string{}}
	assert.NoError(s.t, os.Mkdir(d.dst, 0o755))
	d.start(settings)
	return d
}

// bodies are what the notes of a synced library say, whatever their fields.
func (s *shelves) bodies() []string {
	s.t.Helper()
	var out []string
	for _, content := range tree(s.t, s.dst) {
		_, body, _ := strings.Cut(content, "\n\n")
		out = append(out, body)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Whatever happened to the archive, a device gets it through the library in
// between, and never what the user put in that one.
func TestChangesPassDown(t *testing.T) {
	t.Parallel()
	for format, settings := range formats {
		for _, c := range syncChanges {
			t.Run(format+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				s := newShelves(t, "")
				device := s.device("device", settings)
				s.put("A/X/mine.txt", "mine")
				device.put("A/W/other.txt", "other")
				c.change(s)
				s.sync()
				middle := tree(t, s.dst)

				device.sync()

				assert.Equal(t, middle, tree(t, s.dst), "the source changed")
				want := device.want()
				device.assertSynced(want)
				for _, content := range want {
					assert.NotEqual(t, "mine", content)
				}
			})
		}
	}
}

func TestADeviceGetsWhatADirectSyncWould(t *testing.T) {
	t.Parallel()
	for _, c := range [][2]string{
		{"", ""},
		{"", "convert = 'memo'\n[sync]\nindex = true"},
		{"convert = 'memo'\n[sync]\nindex = true", "convert = 'memo'"},
	} {
		s := newShelves(t, c[0])
		s.override("X", "[item]\ngenre = \"Jazz\"\n[item.path]\nbook = \"Short\"\n"+
			"[file.2.path]\ntitle = \"Two\"\n")
		s.sync()
		device := s.device("device", c[1])
		direct := s.at(t, filepath.Join(filepath.Dir(s.dst), "direct"))
		assert.NoError(t, os.Mkdir(direct.dst, 0o755))
		direct.start(c[1])

		got := tree(t, device.dst)
		assert.Equal(t, tree(t, direct.dst), got, "%v", c)
		assert.True(t, slices.ContainsFunc(slices.Collect(maps.Keys(got)),
			func(path string) bool { return strings.HasPrefix(path, "A/Short/Two.") }))
		// What is converted already is only copied.
		if c[0] != "" {
			assert.Equal(t, 0, device.kind.conversions.Load())
		}
	}
}

// What a device was made from can be changed by hand. Its copy stays, and the
// other books go on.
func TestABookChangedInTheMiddleKeepsItsCopy(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(t *testing.T, note string){
		"deleted": func(t *testing.T, note string) {
			assert.NoError(t, os.Remove(note))
		},
		"another body": func(t *testing.T, note string) {
			write(t, note, "\n\nmine")
		},
		"moved": func(t *testing.T, note string) {
			folder := filepath.Dir(note)
			assert.NoError(t, os.Rename(folder, folder+"2"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			device := s.device("device", "")
			copied := tree(t, device.dst)["A/X/T1.note"]
			s.rename("Y", "Y", "Q")
			s.sync()
			change(t, filepath.Join(s.dst, "A/X/T1.note"))

			_, err := device.try()
			assert.Error(t, err)
			assert.Contains(t, err.Error(), "A/X: isn't as it was synced")
			got := tree(t, device.dst)
			assert.Equal(t, copied, got["A/X/T1.note"])
			assert.NotZero(t, got["A/Q/T1.note"])
		})
	}
}

func TestATimeAloneIsNoChange(t *testing.T) {
	t.Parallel()
	s := newShelves(t, formats["converting"])
	device := s.device("device", "")
	want := tree(t, device.dst)
	old := time.Unix(1e9, 0)
	assert.NoError(t, os.Chtimes(filepath.Join(s.dst, "A/X/T1.memo"), old, old))
	assert.NoError(t, os.Chtimes(filepath.Join(device.dst, "A/Y/T1.memo"), old, old))
	device.assertSynced(want)
	s.assertSynced(tree(t, s.dst))
}

func TestDamagedRecordsInTheMiddleRemoveNothing(t *testing.T) {
	t.Parallel()
	for name, damage := range map[string]func(t *testing.T, records string){
		"one that can't be read": func(t *testing.T, records string) {
			write(t, filepath.Join(records, "9.toml"), "nonsense")
		},
		"two of one book": func(t *testing.T, records string) {
			found, err := os.ReadDir(records)
			assert.NoError(t, err)
			clone(t, filepath.Join(records, found[0].Name()),
				filepath.Join(records, "9.toml"))
		},
		"none": func(t *testing.T, records string) {
			assert.NoError(t, os.RemoveAll(records))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newShelves(t, "")
			device := s.device("device", "")
			before := tree(t, device.dst)
			s.remove("X")
			s.sync()
			damage(t, filepath.Join(s.dst, ".jeeves/manifest"))
			_, err := device.try()
			assert.Error(t, err)
			assert.Equal(t, before, tree(t, device.dst))
		})
	}
}

// changePlaces leaves the folders of three books holding other ones.
func (s *shelves) changePlaces() {
	s.t.Helper()
	s.rename("X", "X", "Y")
	s.rename("Y", "Y", "Z")
	s.rename("Z", "Z", "X")
}

// Books that couldn't all be synced to the library in between are missing
// there, but not gone from the archive, so a device keeps them.
func TestAFailureInTheMiddleLosesNothing(t *testing.T) {
	t.Parallel()
	s := newShelves(t, formats["converting"])
	device := s.device("device", "")
	had := device.bodies()
	s.changePlaces()
	s.book("Y", "changed")
	s.rename("Y", "Y", "Z")
	s.kind.broken = true
	_, err := s.try()
	assert.Error(t, err)

	_, _ = device.try()
	for _, body := range had {
		assert.SliceContains(t, device.bodies(), body)
	}

	s.kind.broken = false
	s.sync()
	device.sync()
	device.assertSynced(device.want())
}

// Nor does a second failure, when the folder that the first one left was taken
// and is free again.
func TestRepeatedFailuresInTheMiddleLoseNothing(t *testing.T) {
	t.Parallel()
	s := newShelves(t, formats["converting"])
	s.book("X", "one", "two", "three")
	s.book("Y", "four")
	s.sync()
	device := s.device("device", "")
	before := tree(t, device.dst)

	s.book("X", "one", "changed", "three")
	s.rename("X", "X", "P")
	s.rename("Y", "Y", "X")
	s.kind.broken = true
	_, err := s.try()
	assert.Error(t, err)
	s.rename("Y", "X", "V")
	_, err = s.try()
	assert.Error(t, err)

	_, _ = device.try()
	got := tree(t, device.dst)
	for _, note := range []string{"T1", "T2", "T3"} {
		path := "A/X/" + note + ".memo"
		assert.Equal(t, before[path], got[path])
	}

	s.kind.broken = false
	s.sync()
	device.sync()
	device.assertSynced(device.want())
}

// The same goes for one whose sync was killed at any point. It can't be
// parallel.
func TestAKilledMiddleLosesNothing(t *testing.T) {
	s := newShelves(t, "")
	device := s.device("device", "")
	had := device.bodies()
	s.changePlaces()
	s.rename("W", "W", "Q")
	s.book("N", "new")
	for i, dst := range s.killedEverywhere() {
		t.Run(fmt.Sprint(i+1), func(t *testing.T) {
			t.Parallel()
			middle := s.at(t, dst)
			card := device.at(t, filepath.Join(t.TempDir(), "device"))
			clone(t, device.dst, card.dst)
			card.src = dst

			_, _ = card.try()
			for _, body := range had {
				assert.SliceContains(t, card.bodies(), body)
			}

			middle.sync()
			card.sync()
			card.assertSynced(card.want())
		})
	}
}
