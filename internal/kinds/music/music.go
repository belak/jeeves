// Package music is the kind for albums of FLAC and MP3 files.
package music

import (
	_ "embed"
	"errors"
	"path/filepath"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

//go:embed library.toml
var defaultConfig string

// Kind is the music kind.
type Kind struct{}

var (
	_ core.Kind             = Kind{}
	_ core.Normalizer       = Kind{}
	_ core.Writer           = Kind{}
	_ core.Importer         = Kind{}
	_ core.Source           = Kind{}
	_ core.Completer        = Kind{}
	_ core.ArchiveConverter = Kind{}
)

const (
	featuredArtists = "featured_artists"
	gain            = "gain"
	trackGain       = "track"
)

var schema = &core.Schema{
	Fields: []core.FieldDef{
		{Name: "album", Required: true},
		{Name: "albumartist", Required: true},
		{Name: "albumartist_sort", Detail: true},
		{Name: "genre"},
		{Name: "date", Type: core.TypeDate},
		{Name: "year", Type: core.TypeInt, Role: core.RoleNameOnly},
		{Name: "original_date", Type: core.TypeDate},
		{Name: "original_year", Type: core.TypeInt, Role: core.RoleNameOnly},
		{Name: "compilation", Type: core.TypeBool},
		// The release's disc count, or the highest disc number if that is
		// more and this isn't overridden.
		{Name: "discs", Type: core.TypeInt, Detail: true},
		{Name: "mb_albumid", Detail: true},
		{Name: "mb_albumartistid", Type: core.TypeList, Detail: true},
		{Name: "mb_releasegroupid", Detail: true},
		{Name: "title", Scope: core.ScopeFile, Required: true},
		{Name: "artist", Scope: core.ScopeShared},
		// Names and the phrases joining them, alternating, as in
		// ["A", " feat. ", "B"]. Replaces artist.
		{Name: "artist_credit", Type: core.TypeList, Scope: core.ScopeShared,
			Role: core.RoleSource},
		{Name: "composer", Scope: core.ScopeShared},
		{Name: "composer_sort", Scope: core.ScopeShared, Detail: true},
		{Name: "disc", Type: core.TypeInt, Scope: core.ScopeShared},
		{Name: "number", Type: core.TypeInt, Scope: core.ScopeFile},
		{Name: "disc_tracks", Type: core.TypeInt, Scope: core.ScopeShared,
			Role: core.RoleDerived, Detail: true},
		{Name: "lyrics", Scope: core.ScopeFile},
		{Name: "comment", Scope: core.ScopeShared},
		{Name: "mb_trackid", Scope: core.ScopeFile, Detail: true},
		{Name: "mb_releasetrackid", Scope: core.ScopeFile, Detail: true},
		{Name: "mb_artistid", Type: core.TypeList, Scope: core.ScopeShared,
			Detail: true},
		// The front cover, which is chosen from the folder and the files.
		{Name: coverField, Type: core.TypeData, Scope: core.ScopeShared,
			Role: core.RoleMeasured},
		{Name: "album_gain", Role: core.RoleMeasured, Detail: true},
		{Name: "album_peak", Role: core.RoleMeasured, Detail: true},
		{Name: "track_gain", Scope: core.ScopeFile, Role: core.RoleMeasured,
			Detail: true},
		{Name: "track_peak", Scope: core.ScopeFile, Role: core.RoleMeasured,
			Detail: true},
		{Name: "id", Scope: core.ScopeFile, Role: core.RoleID},
	},
	Settings: []core.Setting{
		{Name: featuredArtists, Choices: []string{"artist", "title", "none"}},
		{Name: art, Choices: []string{"album", trackArt}},
		{Name: gain, Choices: []string{"album", trackGain}},
	},
}

// Schema lists the fields and settings of music.
func (Kind) Schema() *core.Schema { return schema }

// DefaultConfig is the library.toml of a new music library.
func (Kind) DefaultConfig() string { return defaultConfig }

func extension(path string) string {
	return strings.ToLower(filepath.Ext(path))
}

// IsMedia says whether a file is a FLAC or MP3, or a WAV or AIFF that import
// converts, by its name.
func (Kind) IsMedia(name string) bool {
	ext := extension(name)
	return ext == ".flac" || ext == ".mp3" || pcmType(name) != ""
}

// Read reads a file's tags, and the audio MD5 if a FLAC's header has it.
func (Kind) Read(path string) (core.FileData, error) {
	switch extension(path) {
	case ".flac":
		return readFLAC(path)
	case ".mp3":
		return readMP3(path)
	}
	if pcmType(path) != "" {
		return readPCM(path)
	}
	return core.FileData{}, errors.New("not a FLAC or MP3 file")
}

// Hash returns the MD5 of a FLAC's samples or an MP3's audio frames, and the
// SHA-256 of all of a WAV or AIFF.
func (Kind) Hash(path string) (core.ContentHash, error) {
	switch extension(path) {
	case ".flac":
		return hashFLAC(path)
	case ".mp3":
		return hashMP3(path)
	}
	if pcmType(path) != "" {
		return hashPCM(path)
	}
	return "", errors.New("not a FLAC or MP3 file")
}
