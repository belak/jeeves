package music

import (
	"encoding/binary"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// comments is a Vorbis comment block.
func comments(entries ...string) []byte {
	le := binary.LittleEndian
	out := le.AppendUint32(nil, 1)
	out = append(out, 'v')
	out = le.AppendUint32(out, uint32(len(entries)))
	for _, entry := range entries {
		out = le.AppendUint32(out, uint32(len(entry)))
		out = append(out, entry...)
	}
	return out
}

func TestCommentBlocks(t *testing.T) {
	got, err := parseComments(comments("title=A", "TITLE=B", "Empty=",
		"waveformatextensible_channel_mask=0x4", "METADATA_BLOCK_PICTURE=x",
		"A=b=c"))
	assert.NoError(t, err)
	assert.Equal(t, map[string][]string{
		"TITLE": {"A", "B"}, "EMPTY": {""}, "A": {"b=c"},
	}, got)

	full := comments("TITLE=A")
	for _, bad := range [][]byte{
		comments("TITLE=\xff"),
		comments("no equals"),
		comments("=x"),
		comments("BAD\tKEY=x"),
		full[:len(full)-1],
		append(full, 0, 0, 0, 0, 0),
		{1},
	} {
		_, err := parseComments(bad)
		assert.Error(t, err, "%q", bad)
	}
}
