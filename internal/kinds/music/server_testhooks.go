//go:build testhooks

package music

import (
	"errors"
	"os"
	"time"
)

// mbServer returns the fake server of a test. This build has no other, so that
// it never reaches the real MusicBrainz.
func mbServer() (string, time.Duration, error) {
	url := os.Getenv("JEEVES_MUSICBRAINZ_URL")
	if url == "" {
		return "", 0, errors.New("JEEVES_MUSICBRAINZ_URL isn't set")
	}
	return url, 0, nil
}
