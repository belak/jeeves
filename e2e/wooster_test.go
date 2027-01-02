//go:build testhooks

package e2e

import (
	"fmt"
	"io"
	"os"
	"syscall"
	"testing"

	"github.com/alecthomas/assert/v2"
)

// fakeWooster stands in for wooster. Books are clean unless WOOSTER_FINDS says
// what it finds in them, and cleaning only copies them.
func fakeWooster(args []string) {
	fail := func(err error) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if args[0] == "--check" {
		if found := os.Getenv("WOOSTER_FINDS"); found != "" {
			fmt.Println(found)
			os.Exit(1)
		}
		return
	}
	in, err := os.Open(args[0])
	if err != nil {
		fail(err)
	}
	out, err := os.Create(args[2])
	if err == nil {
		_, err = io.Copy(out, in)
	}
	if err != nil {
		fail(err)
	}
}

// The clean copies are gone afterwards, also if a signal ends the review.
func TestCleaningABook(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		answer, want string
		code         int
	}{
		"imported": {"y\n", "imported Terry Pratchett/Discworld\n", 0},
		"refused":  {"n\n", "nothing was changed\n", 0},
		"stopped":  {"\x03", "Import this?", 128 + int(syscall.SIGINT)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := library{t: t, root: t.TempDir()}
			assert.Equal(t, 0, l.jeeves("init", "books").code)
			l.epub("../input/x.epub", "Sourcery", "978-0-393-33981-9")
			env, _, _ := hardcover(t)
			temp := t.TempDir()
			// The answer is typed once the review is shown.
			env = append(env, "TMPDIR="+temp, "WOOSTER_FINDS=epub2",
				"MEANWHILE=true")
			out, code := newServer(t).typedCode(l, env, c.answer,
				"import", "--metadata", "hardcover:series/1", "../input")
			assert.Equal(t, c.code, code, "%s", out)
			assert.Contains(t, out, "1 file will be cleaned up (epub2)\n")
			assert.Contains(t, out, c.want)
			left, err := os.ReadDir(temp)
			assert.NoError(t, err)
			assert.Equal(t, 0, len(left))
		})
	}
}
