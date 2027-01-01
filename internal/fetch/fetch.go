// Package fetch asks metadata sources, within their limits, and keeps what they
// answer for a while.
package fetch

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// UserAgent identifies Jeeves, which sources ask for.
const UserAgent = "jeeves/0.1.0 ( https://github.com/belak/jeeves )"

const (
	// How often a request is sent again if the source was too busy for it, or
	// the connection was lost.
	retries = 3
	// maxPause is the longest that a source can have a command wait.
	maxPause    = 2 * time.Minute
	maxResponse = 32 << 20
	timeout     = 30 * time.Second
	day         = 24 * time.Hour
)

// ErrDayLimit means that a source won't answer anything more for now, so there
// is no use in asking it for the next item.
var ErrDayLimit = errors.New("its limit for the day is reached")

// Source is a server and its limits.
type Source struct {
	Name string // names its folder in the cache
	URL  string
	// Every is how long it takes until one more request is allowed.
	Every time.Duration
	// Burst is how many requests can be saved up, or 0 for one.
	Burst int
	// PerDay is how many requests a day can have, or 0 for any number.
	PerDay int
}

// Client asks one source, one request at a time. It only knows of its own
// requests, so each source needs to have one client for the whole process.
type Client struct {
	source Source
	http   *http.Client

	mu sync.Mutex
	// full is when the whole burst is available again.
	full time.Time
	// sent counts the requests since began, for the limit of a day.
	sent  int
	began time.Time
	// seen holds what this run was told, by address.
	seen   map[string][]byte
	pruned bool
}

// New returns a client for a source.
func New(source Source) *Client {
	c := &Client{source: source, seen: map[string][]byte{}}
	c.http = &http.Client{Transport: transport, Timeout: timeout,
		CheckRedirect: c.redirected}
	return c
}

// Get returns the response for a path, which may have a query, or nil if there
// is no such thing. It never asks twice in a run for what keep accepted. keep
// says whether a response is worth keeping, which one isn't that the user may
// want to fix at the source.
func (c *Client) Get(
	path string, cache Cache, keep func([]byte) bool,
) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	address := c.source.URL + "/" + path
	if body, ok := c.seen[address]; ok {
		return body, nil
	}
	file := cache.path(c.source.Name, address)
	if !cache.Again {
		// One that is damaged isn't accepted.
		if body, ok := load(file); ok && keep(body) {
			return body, nil
		}
	}
	body, err := c.fetch(address)
	if err != nil {
		return nil, err
	}
	if body == nil || !keep(body) {
		drop(file)
		return body, nil
	}
	c.seen[address] = body
	if !c.pruned {
		c.pruned = true
		prune(file)
	}
	save(file, body)
	return body, nil
}

// fetch returns nil for what isn't there.
func (c *Client) fetch(address string) ([]byte, error) {
	for tries := 0; ; tries++ {
		if err := c.wait(); err != nil {
			return nil, err
		}
		got, err := c.request(address)
		pause := time.Duration(tries+1) * c.source.Every
		switch {
		case err != nil:
			if tries >= retries || !lost(err) {
				return nil, err
			}
		case got.status == http.StatusOK:
			return got.body, nil
		case got.status == http.StatusNotFound:
			return nil, nil
		default:
			limited := got.status == http.StatusTooManyRequests
			if limited && got.pause > maxPause && c.source.PerDay > 0 {
				return nil, ErrDayLimit
			}
			busy := limited || got.status == http.StatusServiceUnavailable
			if !busy || got.pause > maxPause || tries >= retries {
				return nil, fmt.Errorf("the server answered %d %s",
					got.status, http.StatusText(got.status))
			}
			pause = max(pause, got.pause)
		}
		time.Sleep(pause)
	}
}

type response struct {
	status int
	body   []byte
	pause  time.Duration // that the server asked for, or 0
}

func (c *Client) request(address string) (response, error) {
	request, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return response{}, err
	}
	request.Header.Set("User-Agent", UserAgent)
	request.Header.Set("Accept", "application/json")
	got, err := c.http.Do(request)
	if err != nil {
		return response{}, err
	}
	defer func() { _ = got.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(got.Body, maxResponse+1))
	if err == nil && len(body) > maxResponse {
		err = errors.New("the response is too large")
	}
	return response{got.StatusCode, body,
		retryAfter(got.Header.Get("Retry-After"))}, err
}

// retryAfter reads a number of seconds, or a time.
func retryAfter(header string) time.Duration {
	seconds, err := strconv.ParseInt(header, 10, 64)
	if err == nil {
		// Far more than maxPause is all the same, and could overflow.
		return time.Duration(min(seconds, 1e6)) * time.Second
	}
	at, err := http.ParseTime(header)
	if err != nil {
		return 0
	}
	return time.Until(at)
}

// redirected keeps a redirect within the limits, as another request.
func (c *Client) redirected(_ *http.Request, via []*http.Request) error {
	// Go's own limit, which setting CheckRedirect replaces.
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	return c.wait()
}

// wait waits until the next request may be sent, and counts it. The caller
// holds mu.
func (c *Client) wait() error {
	now := time.Now()
	if now.Sub(c.began) >= day {
		c.began, c.sent = now, 0
	}
	if c.source.PerDay > 0 && c.sent >= c.source.PerDay {
		return ErrDayLimit
	}
	c.sent++
	saved := time.Duration(max(c.source.Burst, 1)-1) * c.source.Every
	time.Sleep(c.full.Add(-saved).Sub(now))
	if now = time.Now(); c.full.Before(now) {
		c.full = now
	}
	c.full = c.full.Add(c.source.Every)
	return nil
}

// lost says whether the connection went away, which is worth another try.
func lost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}
