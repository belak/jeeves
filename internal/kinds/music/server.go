//go:build !testhooks

package music

import (
	"errors"
	"testing"
	"time"
)

// mbServer returns where MusicBrainz is, and how far apart requests to it have
// to be. A unit test gets neither.
func mbServer() (string, time.Duration, error) {
	if testing.Testing() {
		return "", 0, errors.New("tests can't use the real MusicBrainz")
	}
	return "https://musicbrainz.org/ws/2", time.Second, nil
}
