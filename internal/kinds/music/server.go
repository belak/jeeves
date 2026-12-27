//go:build !testhooks

package music

import (
	"errors"
	"net/url"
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

// caaServer returns where the Cover Art Archive is. A unit test doesn't get it.
func caaServer() (string, error) {
	if testing.Testing() {
		return "", errors.New("tests can't use the real Cover Art Archive")
	}
	return "https://coverartarchive.org", nil
}

// caaAllows says whether the archive can send a request there.
func caaAllows(*url.URL) bool { return true }

// caaTimeout is how long a download can take.
func caaTimeout(within time.Duration) time.Duration { return within }
