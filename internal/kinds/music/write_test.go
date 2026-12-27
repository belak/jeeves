package music

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestAWrittenFileWhoseAudioWasCutIsNoticed(t *testing.T) {
	original := flacFile{
		blocks: []block{{streamInfoBlock, make([]byte, 34)}, {2, []byte("app")}},
		audio:  []byte("all of the audio"),
	}
	path := filepath.Join(t.TempDir(), "a.flac")
	assert.NoError(t, original.write(path))
	assert.NoError(t, checkKept(path, original))

	content, err := os.ReadFile(path)
	assert.NoError(t, err)
	assert.NoError(t, os.WriteFile(path, content[:len(content)-1], 0o600))
	assert.Error(t, checkKept(path, original))

	// A block that isn't the tags' changed, too.
	changed := original
	changed.blocks = []block{original.blocks[0], {2, []byte("APP")}}
	assert.NoError(t, changed.write(path))
	assert.Error(t, checkKept(path, original))
}
