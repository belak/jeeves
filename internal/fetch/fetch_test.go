package fetch

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alecthomas/assert/v2"
)

// inBubble runs a test on a fake clock, which jumps ahead whenever everything
// waits. Real connections would stop that clock, so servers are functions.
func inBubble(t *testing.T, test func(*testing.T)) {
	t.Helper()
	t.Parallel()
	synctest.Test(t, test)
}

// server answers requests without a connection, and notes when each came.
type server struct {
	answer func(n int, r *http.Request) (*http.Response, error)
	start  time.Time
	asked  []time.Duration
}

func (s *server) RoundTrip(r *http.Request) (*http.Response, error) {
	s.asked = append(s.asked, time.Since(s.start))
	return s.answer(len(s.asked)-1, r)
}

func answer(status int, body string, headers ...string) *http.Response {
	out := &http.Response{StatusCode: status, Header: http.Header{},
		Body: io.NopCloser(strings.NewReader(body))}
	for i := 0; i < len(headers); i += 2 {
		out.Header.Set(headers[i], headers[i+1])
	}
	return out
}

// says answers each request with the next of these, and then with the last.
// Status 0 is a lost connection.
func says(statuses ...int) *server {
	return &server{start: time.Now(),
		answer: func(n int, _ *http.Request) (*http.Response, error) {
			status := statuses[min(n, len(statuses)-1)]
			if status == 0 {
				return nil, io.EOF
			}
			return answer(status, fmt.Sprintf("body %d", n)), nil
		}}
}

func (s *server) client(source Source) *Client {
	source.URL = "http://source.invalid"
	c := New(source)
	c.http.Transport = s
	return c
}

func all([]byte) bool { return true }

var second = Source{Name: "test", Every: time.Second}

func seconds(list ...int) []time.Duration {
	var out []time.Duration
	for _, n := range list {
		out = append(out, time.Duration(n)*time.Second)
	}
	return out
}

func TestRequestsAreSpaced(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says(200)
		c := s.client(second)
		for i := range 3 {
			_, err := c.Get(fmt.Sprint(i), Cache{}, all)
			assert.NoError(t, err)
		}
		time.Sleep(10 * time.Second)
		// Idle time isn't saved up.
		for i := range 2 {
			_, err := c.Get(fmt.Sprint("later", i), Cache{}, all)
			assert.NoError(t, err)
		}
		assert.Equal(t, seconds(0, 1, 2, 12, 13), s.asked)
	})
}

func TestABurstIsSavedUp(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says(200)
		c := s.client(Source{Name: "test", Every: time.Second, Burst: 3})
		get := func(n int) {
			for range n {
				_, err := c.Get(fmt.Sprint(len(s.asked)), Cache{}, all)
				assert.NoError(t, err)
			}
		}
		get(5)
		time.Sleep(2 * time.Second)
		get(3)
		time.Sleep(time.Hour)
		get(4)
		assert.Equal(t,
			seconds(0, 0, 0, 1, 2, 4, 4, 5, 3605, 3605, 3605, 3606), s.asked)
	})
}

// A redirect is a request too.
func TestRedirectsCount(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says()
		s.answer = func(_ int, r *http.Request) (*http.Response, error) {
			if r.URL.Path == "/a" {
				return answer(301, "", "Location", "/b"), nil
			}
			return answer(200, r.URL.Path), nil
		}
		body, err := s.client(second).Get("a", Cache{}, all)
		assert.NoError(t, err)
		assert.Equal(t, "/b", string(body))
		assert.Equal(t, seconds(0, 1), s.asked)
	})
}

func TestEndlessRedirects(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says()
		s.answer = func(int, *http.Request) (*http.Response, error) {
			return answer(301, "", "Location", "/a"), nil
		}
		_, err := s.client(second).Get("a", Cache{}, all)
		assert.EqualError(t, err, `Get "/a": stopped after 10 redirects`)
		assert.Equal(t, 10, len(s.asked))
	})
}

func TestRetries(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		statuses []int
		want     string // the error, if any
		asked    []time.Duration
	}{
		"busy once":      {[]int{503, 200}, "", seconds(0, 1)},
		"too many once":  {[]int{429, 200}, "", seconds(0, 1)},
		"lost once":      {[]int{0, 200}, "", seconds(0, 1)},
		"busy thrice":    {[]int{503, 503, 503, 200}, "", seconds(0, 1, 3, 6)},
		"always busy":    {[]int{503}, "the server answered 503 Service Unavailable", seconds(0, 1, 3, 6)},
		"always limited": {[]int{429}, "the server answered 429 Too Many Requests", seconds(0, 1, 3, 6)},
		"always lost":    {[]int{0}, `Get "http://source.invalid/a": EOF`, seconds(0, 1, 3, 6)},
		"broken":         {[]int{500}, "the server answered 500 Internal Server Error", seconds(0)},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				s := says(c.statuses...)
				_, err := s.client(second).Get("a", Cache{}, all)
				if c.want == "" {
					assert.NoError(t, err)
				} else {
					assert.EqualError(t, err, c.want)
				}
				assert.Equal(t, c.asked, s.asked)
			})
		})
	}
}

func TestAServerCanSayHowLongToWait(t *testing.T) {
	t.Parallel()
	later := func(d time.Duration) func() string {
		return func() string {
			return time.Now().Add(d).UTC().Format(http.TimeFormat)
		}
	}
	text := func(s string) func() string { return func() string { return s } }
	const busy = "the server answered 429 Too Many Requests"
	for name, c := range map[string]struct {
		after func() string
		daily bool
		want  string
		asked []time.Duration
	}{
		"seconds":          {text("40"), false, "", seconds(0, 40)},
		"a time":           {later(50 * time.Second), false, "", seconds(0, 50)},
		"a time before":    {later(-time.Hour), false, "", seconds(0, 1)},
		"less than usual":  {text("0"), false, "", seconds(0, 1)},
		"nonsense":         {text("soon"), false, "", seconds(0, 1)},
		"too long":         {text("3600"), false, busy, seconds(0)},
		"far too long":     {text("9000000000000000000"), false, busy, seconds(0)},
		"until tomorrow":   {text("3600"), true, ErrDayLimit.Error(), seconds(0)},
		"a minute's limit": {text("60"), true, "", seconds(0, 60)},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				s := says()
				s.answer = func(n int, _ *http.Request) (*http.Response, error) {
					if n == 0 {
						return answer(429, "", "Retry-After", c.after()), nil
					}
					return answer(200, ""), nil
				}
				source := second
				source.Daily = c.daily
				_, err := s.client(source).Get("a", Cache{}, all)
				if c.want == "" {
					assert.NoError(t, err)
				} else {
					assert.EqualError(t, err, c.want)
				}
				assert.Equal(t, c.asked, s.asked)
			})
		})
	}
}

// A server that is down for hours hasn't run into the limit of a day.
func TestALongOutageIsNoLimit(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says()
		s.answer = func(int, *http.Request) (*http.Response, error) {
			return answer(503, "", "Retry-After", "3600"), nil
		}
		c := s.client(Source{Name: "test", Daily: true})
		_, err := c.Get("a", Cache{}, all)
		assert.EqualError(t, err, "the server answered 503 Service Unavailable")
		assert.Equal(t, 1, len(s.asked))
	})
}

// A server that never answers is given up on, and not asked again.
func TestAServerThatSaysNothing(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says()
		s.answer = func(_ int, r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}
		_, err := s.client(second).Get("a", Cache{}, all)
		assert.Error(t, err)
		assert.Equal(t, timeout, time.Since(s.start))
		assert.Equal(t, 1, len(s.asked))
	})
}

func TestTooLargeAResponse(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says()
		size := maxResponse
		s.answer = func(int, *http.Request) (*http.Response, error) {
			return answer(200, strings.Repeat("x", size)), nil
		}
		c := s.client(second)
		body, err := c.Get("a", Cache{}, all)
		assert.NoError(t, err)
		assert.Equal(t, maxResponse, len(body))
		size++
		_, err = c.Get("b", Cache{}, all)
		assert.EqualError(t, err, "the response is too large")
	})
}

// A question in a body is asked and kept like any other.
func TestPosting(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		s := says()
		s.answer = func(n int, r *http.Request) (*http.Response, error) {
			if n == 0 {
				return nil, io.EOF
			}
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			return answer(200, r.Method+" "+r.Header.Get("Content-Type")+" "+
				string(body)), nil
		}
		for range 2 {
			c := s.client(second)
			for _, question := range []string{"one", "two"} {
				body, err := c.Post("a", []byte(question), cache, all)
				assert.NoError(t, err)
				assert.Equal(t, "POST application/json "+question, string(body))
			}
		}
		assert.Equal(t, 3, len(s.asked), "%v", s.asked)
	})
}

func TestTheTokenIsOnlySent(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		source := second
		source.Token = "secret"
		var sent []string
		s := says()
		s.answer = func(n int, r *http.Request) (*http.Response, error) {
			sent = append(sent, r.Header.Get("Authorization"))
			if r.URL.Path == "/moved" {
				return answer(301, "", "Location", "http://other.invalid/"), nil
			}
			if r.URL.Path == "/bad" {
				return answer(401, ""), nil
			}
			return answer(200, "body"), nil
		}
		c := s.client(source)
		for _, path := range []string{"a", "moved"} {
			_, err := c.Get(path, cache, all)
			assert.NoError(t, err)
		}
		assert.Equal(t, []string{"Bearer secret", "Bearer secret", ""}, sent)
		_, err := c.Get("bad", cache, all)
		var status *StatusError
		assert.True(t, errors.As(err, &status))
		assert.Equal(t, 401, status.Code)
		assert.EqualError(t, err, "the server answered 401 Unauthorized")

		// Another token is told the same.
		source.Token = "other"
		_, err = s.client(source).Get("a", cache, all)
		assert.NoError(t, err)
		assert.Equal(t, 4, len(sent))
		source.Token = "sec\nret"
		_, err = s.client(source).Get("b", Cache{}, all)
		assert.NotContains(t, fmt.Sprint(err), "ret")
		assert.NoError(t, filepath.WalkDir(cache.Folder,
			func(path string, d os.DirEntry, err error) error {
				assert.NoError(t, err)
				assert.NotContains(t, path, "secret")
				if !d.IsDir() {
					body, err := os.ReadFile(path)
					assert.NoError(t, err)
					assert.NotContains(t, string(body), "secret")
				}
				return nil
			}))
	})
}

func TestWhoAsks(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		s := says()
		s.answer = func(_ int, r *http.Request) (*http.Response, error) {
			return answer(200, r.Method+" "+r.URL.String()+" "+r.UserAgent()+
				" "+r.Header.Get("Accept")), nil
		}
		body, err := s.client(second).Get("a?b=c", Cache{}, all)
		assert.NoError(t, err)
		assert.Equal(t, "GET http://source.invalid/a?b=c "+UserAgent+
			" application/json", string(body))
	})
}

// Each step asks for the same thing, in a run of its own unless it says so.
func TestTheCache(t *testing.T) {
	type step struct {
		wait  time.Duration
		again bool // the cache's Again
		same  bool // in the same run as the step before
		want  string
	}
	for name, steps := range map[string][]step{
		"is used for a day": {
			{want: "body 0"}, {wait: 24 * time.Hour, want: "body 0"},
			{wait: time.Second, want: "body 1"}, {want: "body 1"}},
		"isn't used when asking again": {
			{want: "body 0"}, {again: true, want: "body 1"},
			{again: true, want: "body 2"}},
		"gets what asking again gave": {
			{again: true, want: "body 0"}, {want: "body 0"}},
		"is used for the rest of a run": {
			{again: true, want: "body 0"},
			{again: true, same: true, want: "body 0"},
			{wait: 48 * time.Hour, again: true, same: true, want: "body 0"}},
		"isn't this run's answer if it's older": {
			{want: "body 0"}, {want: "body 0"},
			{again: true, same: true, want: "body 1"}},
	} {
		t.Run(name, func(t *testing.T) {
			inBubble(t, func(t *testing.T) {
				s := says(200)
				folder := t.TempDir()
				var c *Client
				for i, step := range steps {
					time.Sleep(step.wait)
					if !step.same {
						c = s.client(second)
					}
					body, err := c.Get("a", Cache{folder, step.again}, all)
					assert.NoError(t, err)
					assert.Equal(t, step.want, string(body), "step %d", i)
				}
			})
		})
	}
}

// What a user fixes at the source has to be asked for again.
func TestWhatIsNotKept(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		for _, status := range []int{404, 500, 503} {
			s := says(status)
			c := s.client(second)
			for range 2 {
				before := len(s.asked)
				body, err := c.Get("a", cache, all)
				assert.Equal(t, status != 404, err != nil, "%d", status)
				assert.Zero(t, body)
				assert.True(t, len(s.asked) > before, "%d", status)
			}
		}
		s := says(200)
		c := s.client(second)
		none := func([]byte) bool { return false }
		for i := range 2 {
			body, err := c.Get("a", cache, none)
			assert.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("body %d", i), string(body))
		}
		files, err := filepath.Glob(filepath.Join(cache.Folder, "*/*"))
		assert.NoError(t, err)
		assert.Zero(t, files)
	})
}

// Otherwise an import would still use what the source has since removed.
func TestAWorseAnswerReplacesAKeptOne(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		again := Cache{cache.Folder, true}
		_, err := says(200).client(second).Get("a", cache, all)
		assert.NoError(t, err)
		// An outage says nothing about the entry.
		_, err = says(500).client(second).Get("a", again, all)
		assert.Error(t, err)
		body, err := says(404).client(second).Get("a", cache, all)
		assert.NoError(t, err)
		assert.Equal(t, "body 0", string(body))

		body, err = says(404).client(second).Get("a", again, all)
		assert.NoError(t, err)
		assert.Zero(t, body)
		body, err = says(404).client(second).Get("a", cache, all)
		assert.NoError(t, err)
		assert.Zero(t, body)
	})
}

func TestTheCacheKeepsRequestsApart(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		s := says(200)
		other := Source{Name: "other", Every: time.Second}
		for i, ask := range []struct {
			source Source
			path   string
		}{{second, "a"}, {second, "a?b"}, {other, "a"}} {
			body, err := s.client(ask.source).Get(ask.path, cache, all)
			assert.NoError(t, err)
			assert.Equal(t, fmt.Sprintf("body %d", i), string(body))
		}
	})
}

// Losing the cache, or damage to it, only costs a request.
func TestADamagedCache(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		get := func(want string, s *server) {
			t.Helper()
			body, err := s.client(second).Get("a", cache, func(body []byte) bool {
				return strings.HasPrefix(string(body), "body")
			})
			assert.NoError(t, err)
			assert.Equal(t, want, string(body))
		}
		s := says(200)
		get("body 0", s)
		files, err := filepath.Glob(filepath.Join(cache.Folder, "test/*"))
		assert.NoError(t, err)
		assert.Equal(t, 1, len(files))
		now := time.Now()
		assert.NoError(t, os.WriteFile(files[0], make([]byte, 6), 0o600))
		assert.NoError(t, os.Chtimes(files[0], now, now))
		get("body 1", s)
		get("body 1", s)
		// A clock that was wrong.
		now = now.Add(time.Hour)
		assert.NoError(t, os.Chtimes(files[0], now, now))
		get("body 2", s)
		// A folder that can't be written to.
		cache.Folder = files[0]
		get("body 3", s)
		cache.Folder = ""
		get("body 4", s)
	})
}

// Nothing else ever removes them.
func TestOldResponsesAreRemoved(t *testing.T) {
	inBubble(t, func(t *testing.T) {
		cache := Cache{Folder: t.TempDir()}
		count := func() int {
			files, err := filepath.Glob(filepath.Join(cache.Folder, "test/*"))
			assert.NoError(t, err)
			return len(files)
		}
		s := says(200)
		for _, path := range []string{"a", "b"} {
			_, err := s.client(second).Get(path, cache, all)
			assert.NoError(t, err)
		}
		time.Sleep(20 * time.Hour)
		_, err := s.client(second).Get("c", cache, all)
		assert.NoError(t, err)
		assert.Equal(t, 3, count())
		time.Sleep(20 * time.Hour)
		_, err = s.client(second).Get("d", cache, all)
		assert.NoError(t, err)
		assert.Equal(t, 2, count())
	})
}
