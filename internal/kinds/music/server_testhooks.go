//go:build testhooks

package music

import (
	"errors"
	"net"
	"net/url"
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

// caaServer returns the fake server of a test, as mbServer does.
func caaServer() (string, error) {
	url := os.Getenv("JEEVES_COVERART_URL")
	if url == "" {
		return "", errors.New("JEEVES_COVERART_URL isn't set")
	}
	return url, nil
}

// caaAllows keeps a test build to its fake server, and this machine.
func caaAllows(address *url.URL) bool {
	fake, err := url.Parse(os.Getenv("JEEVES_COVERART_URL"))
	ip := net.ParseIP(address.Hostname())
	return err == nil && address.Hostname() == fake.Hostname() ||
		ip != nil && ip.IsLoopback()
}

// caaTimeout lets a test shorten how long a download can take.
func caaTimeout(within time.Duration) time.Duration {
	d, err := time.ParseDuration(os.Getenv("JEEVES_COVERART_TIMEOUT"))
	if err == nil {
		return d
	}
	return within
}
