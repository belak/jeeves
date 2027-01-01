//go:build testhooks

package e2e

// A fake MusicBrainz on 127.0.0.1.

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/assert/v2"
)

// Two discs, with two tracks and one. Adapted from the made-up release that
// turnip tests with.
//
//go:embed testdata/release.json
var release string

const (
	releaseID = "11111111-2222-3333-4444-555555555555"
	// The same album without the second disc.
	otherID = "22222222-2222-3333-4444-555555555555"
	groupID = "bbbbbbbb-0000-0000-0000-000000000001"
)

// mediumPosition is a disc's position, which comes before its format.
var mediumPosition = regexp.MustCompile(`"position": \d,\s+"format"`)

func otherRelease() string {
	track := `{"id": "%s", "position": %d, "title": "%s", "length": 100,
		"recording": {"id": "%s"}}`
	return `{"id": "` + otherID + `",
		"title": "Test Release", "date": "1999", "country": "US",
		"artist-credit": [{"name": "The Band", "joinphrase": "",
			"artist": {"id": "aaaaaaaa-0000-0000-0000-000000000001",
				"name": "The Band", "sort-name": "Band, The"}}],
		"media": [{"position": 1, "format": "CD", "track-count": 2,
			"tracks": [` +
		fmt.Sprintf(track, "ot-1", 1, "First", "rec-1") + "," +
		fmt.Sprintf(track, "ot-2", 2, "Other", "rec-9") + `]}]}`
}

// servers counts them.
var servers atomic.Int32

type server struct {
	url      string
	mu       sync.Mutex
	releases map[string]string
	asked    []string
	// lookups answer for a release in place of what a search lists.
	lookups map[string]answer
	// merged releases redirect to others.
	merged map[string]string
	// covers is what the Cover Art Archive answers, by path below /caa/.
	covers      map[string]http.HandlerFunc
	coversAsked []string
}

type answer struct {
	status int
	body   string
}

// newServer has both releases.
func newServer(t *testing.T) *server {
	t.Helper()
	s := &server{
		releases: map[string]string{
			releaseID: release, otherID: otherRelease(),
		},
		lookups: map[string]answer{},
		merged:  map[string]string{},
		covers:  map[string]http.HandlerFunc{},
	}
	// The tests share a cache of responses, and a port can be used again.
	path := fmt.Sprintf("/server-%d", servers.Add(1))
	fake := httptest.NewServer(
		http.StripPrefix(path, http.HandlerFunc(s.answer)))
	t.Cleanup(fake.Close)
	s.url = fake.URL + path
	return s
}

func (s *server) answer(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	locked := true
	defer func() {
		if locked {
			s.mu.Unlock()
		}
	}()
	agent := "jeeves/0.1.0 ( https://github.com/belak/jeeves )"
	if path, ok := strings.CutPrefix(r.URL.Path, "/caa/"); ok {
		s.coversAsked = append(s.coversAsked, path)
		if h, ok := s.covers[path]; ok && r.UserAgent() == agent {
			// One can hang, which mustn't stop the others.
			s.mu.Unlock()
			locked = false
			h(w, r)
		} else {
			http.NotFound(w, r)
		}
		return
	}
	if r.UserAgent() != agent || r.URL.Query().Get("fmt") != "json" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	s.asked = append(s.asked, r.URL.Path+"?"+r.URL.RawQuery)
	id, lookup := strings.CutPrefix(r.URL.Path, "/ws/2/release/")
	if !lookup {
		// A real search has no tracks or disc positions, but a count of the
		// tracks on each disc.
		var found []string
		for _, id := range []string{releaseID, otherID} {
			if body, ok := s.releases[id]; ok {
				body = strings.ReplaceAll(body, `"tracks"`, `"x"`)
				found = append(found,
					mediumPosition.ReplaceAllString(body, `"format"`))
			}
		}
		fmt.Fprintf(w, `{"releases": [%s]}`, strings.Join(found, ","))
		return
	}
	if other, ok := s.merged[id]; ok {
		to := s.url + "/ws/2/release/" + other + "?" + r.URL.RawQuery
		http.Redirect(w, r, to, http.StatusMovedPermanently)
		return
	}
	if a, ok := s.lookups[id]; ok {
		w.WriteHeader(a.status)
		_, _ = w.Write([]byte(a.body))
		return
	}
	body, ok := s.releases[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	_, _ = w.Write([]byte(body))
}

func (s *server) set(id, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releases[id] = body
}

// requests returns what was asked for since the last time.
func (s *server) requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.asked
	s.asked = nil
	return out
}

// envs point jeeves at this server.
func (s *server) envs() []string {
	return []string{
		"JEEVES_MUSICBRAINZ_URL=" + s.url + "/ws/2",
		"JEEVES_COVERART_URL=" + s.url + "/caa",
	}
}

// command runs jeeves in a library, using this server.
func (s *server) command(l library, args ...string) *exec.Cmd {
	cmd := l.env(s.envs()[0], args...)
	cmd.Env = append(cmd.Env, s.envs()[1:]...)
	return cmd
}

// run returns what a command printed, and fails the test if it failed.
func (s *server) run(l library, args ...string) string {
	l.t.Helper()
	out, err := s.command(l, args...).CombinedOutput()
	assert.NoError(l.t, err, "%s", out)
	return string(out)
}

// fails returns what a command printed, which has to end with exit code 1.
func (s *server) fails(l library, args ...string) string {
	l.t.Helper()
	cmd := s.command(l, args...)
	out, err := cmd.CombinedOutput()
	assert.Error(l.t, err, "%s", out)
	assert.Equal(l.t, 1, cmd.ProcessState.ExitCode(), "%s", out)
	return string(out)
}

// typed runs a command in a terminal, and types the answers. meanwhile is a
// shell command to run once a review is shown, before the answers.
func (s *server) typed(
	l library, meanwhile, answers string, args ...string,
) string {
	l.t.Helper()
	return s.typedEnv(l, []string{"MEANWHILE=" + meanwhile}, answers, args...)
}

// typedEnv is typed with more in the environment.
func (s *server) typedEnv(
	l library, env []string, answers string, args ...string,
) string {
	l.t.Helper()
	out, _ := s.typedCode(l, env, answers, args...)
	return out
}

// typedCode also returns the exit code.
func (s *server) typedCode(
	l library, env []string, answers string, args ...string,
) (string, int) {
	l.t.Helper()
	script := []string{"-I", filepath.Join(scripts, "pty.py"), answers,
		jeeves, cliMode, "-C", l.root}
	// A prompt that isn't answered must not hang the tests.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", append(script, args...)...)
	cmd.Env = append(append(os.Environ(), s.envs()...), "TERM=dumb")
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && (ctx.Err() != nil || !errors.As(err, &exit)) {
		l.t.Fatal(err, string(out))
	}
	return strings.ReplaceAll(string(out), "\r\n", "\n"),
		cmd.ProcessState.ExitCode()
}
