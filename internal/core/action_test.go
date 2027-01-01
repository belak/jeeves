package core

import (
	"testing"

	"github.com/alecthomas/assert/v2"
)

func TestDecide(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		situation
		want action
	}{
		"new":            {situation{wanted: true}, makeFile},
		"deleted":        {situation{wanted: true, known: true}, makeFile},
		"as it was":      {situation{wanted: true, known: true, disk: diskRecorded}, keepFile},
		"source changed": {situation{wanted: true, known: true, disk: diskRecorded, remade: true}, makeFile},
		"new tags":       {situation{wanted: true, known: true, disk: diskRecorded, differs: true}, retagFile},
		"touched":        {situation{wanted: true, known: true, disk: diskTouched}, keepFile},
		"edited":         {situation{wanted: true, known: true, disk: diskTouched, differs: true}, retagFile},
		"edited, and new source": {
			situation{wanted: true, known: true, disk: diskTouched, remade: true}, makeFile},
		"other audio": {situation{wanted: true, known: true, disk: diskOther, remade: true}, changedFile},
		"gone from the source": {
			situation{known: true, disk: diskRecorded}, removeFile},
		"edited, and gone from the source": {
			situation{known: true, disk: diskTouched, differs: true}, removeFile},
		"other audio, and gone from the source": {
			situation{known: true, disk: diskOther}, changedFile},
		"edited copy": {
			situation{wanted: true, known: true, disk: diskEdited}, makeFile},
		"edited copy, and gone from the source": {
			situation{known: true, disk: diskEdited}, removeFile},
		"gone everywhere": {situation{known: true}, keepFile},
	} {
		assert.Equal(t, c.want, decide(c.situation), name)
	}
}
