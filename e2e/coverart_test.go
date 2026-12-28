//go:build testhooks

package e2e

// Choosing covers on import and update, with a fake Cover Art Archive.

import (
	"testing"
)

const (
	caaItem   = "The Band/Test Release (1999)"
	caaFirst  = "../rip/01. a.flac"
	caaSecond = "../rip/02. b.flac"
	outage    = "can't read from the Cover Art Archive: "
	listing   = "release/" + otherID
)

// bare is a library beside a rip of two untagged FLACs, with these images.
func bare(t *testing.T, images map[string]string) library {
	t.Helper()
	l := newLibrary(t, music)
	l.flac(caaFirst, 1, nil)
	l.flac(caaSecond, 2, nil)
	for name, image := range images {
		l.write("../rip/"+name, image)
	}
	return l
}
