package music

// Front covers from the Cover Art Archive, which has them by MusicBrainz
// release.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/belak/jeeves/internal/core"
	"github.com/belak/jeeves/internal/fetch"
	"github.com/belak/jeeves/internal/picture"
)

const (
	archiveName = "the Cover Art Archive"
	// listed is what the URL of an image starts with in a listing.
	listed     = "http://coverartarchive.org/"
	maxListing = 4 << 20
	timeout    = 30 * time.Second
	// Images are sent as they were uploaded, and some are large scans.
	maxImage     = 64 << 20
	imageTimeout = 2 * time.Minute
)

var (
	_ core.Supplier = Kind{}

	errRedirects = errors.New("too many redirects")
	errNotWeb    = errors.New("it points to something that isn't on the web")
)

// Wants says whether the folder could use a cover from the archive: an import
// can, and so can an item without a cover file.
func (Kind) Wants(folder core.Folder, settings core.Settings) bool {
	if settings[art] == trackArt {
		return false
	}
	if folder.Importing {
		return true
	}
	for name := range folder.Others {
		if isCoverFile(name) {
			return false
		}
	}
	return true
}

// Supplying is shown before Supply.
func (Kind) Supplying() string {
	return "checking " + archiveName + " for a cover"
}

// Supply downloads a release's front cover in its original size, if there is
// one.
func (Kind) Supply(id string) (*core.Supply, error) {
	release, ok := strings.CutPrefix(id, "musicbrainz:")
	if !ok || !releaseIDPattern.MatchString(release) {
		return nil, nil
	}
	content, err := frontFromArchive(release)
	// One that can't be a cover, such as an error page, is as good as none.
	if err == nil && content != nil {
		_, err = picture.Baseline(content, coverSide, maxPicture)
		if err != nil {
			err = fmt.Errorf("its image can't be used: %w", err)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("can't read from the Cover Art Archive: "+
			"release %s: %w", release, err)
	}
	if content == nil {
		return nil, nil
	}
	return &core.Supply{From: archiveName, Content: content}, nil
}

type archiveImage struct {
	Front    bool   `json:"front"`
	Approved bool   `json:"approved"`
	Image    string `json:"image"`
}

// frontFromArchive returns nil if the release has no front cover. Its errors
// don't repeat anything that the server sent.
func frontFromArchive(release string) ([]byte, error) {
	base, err := caaServer()
	if err != nil {
		return nil, err
	}
	body, err := download(base+"/release/"+release, timeout, maxListing)
	if err != nil || body == nil {
		return nil, err
	}
	var listing struct {
		Images []archiveImage `json:"images"`
	}
	if err := json.Unmarshal(body, &listing); err != nil {
		return nil, errors.New("its list of images can't be read")
	}
	// The first approved front cover, or else the first one.
	fronts := slices.DeleteFunc(listing.Images,
		func(i archiveImage) bool { return !i.Front })
	if len(fronts) == 0 {
		return nil, nil
	}
	at := max(0, slices.IndexFunc(fronts,
		func(i archiveImage) bool { return i.Approved }))
	address := fronts[at].Image
	if path, ok := strings.CutPrefix(address, listed); ok {
		address = base + "/" + path
	}
	parsed, err := url.Parse(address)
	if err != nil || !isWeb(parsed) {
		return nil, errNotWeb
	}
	if !caaAllows(parsed) {
		return nil, fetch.ErrElsewhere
	}
	content, err := download(address, imageTimeout, maxImage)
	if err == nil && content == nil {
		err = errors.New("the image that it lists isn't there")
	}
	return content, err
}

func isWeb(address *url.URL) bool {
	return address.Scheme == "http" || address.Scheme == "https"
}

// download returns nil for what isn't there.
func download(
	address string, within time.Duration, limit int64,
) ([]byte, error) {
	client := &http.Client{
		Transport: fetch.Transport(),
		Timeout:   caaTimeout(within),
		CheckRedirect: func(to *http.Request, via []*http.Request) error {
			switch {
			case len(via) >= 10:
				return errRedirects
			case !isWeb(to.URL):
				return errNotWeb
			case !caaAllows(to.URL):
				return fetch.ErrElsewhere
			}
			return nil
		},
	}
	request, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return nil, errNotWeb
	}
	request.Header.Set("User-Agent", fetch.UserAgent)
	response, err := client.Do(request)
	if err != nil {
		return nil, plain(err)
	}
	defer func() { _ = response.Body.Close() }()
	switch status := response.StatusCode; status {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, nil
	default:
		return nil, fmt.Errorf("the server answered %d %s",
			status, http.StatusText(status))
	}
	// Not by Content-Length, which the server can get wrong.
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, plain(err)
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("it is larger than %d MiB", limit>>20)
	}
	return body, nil
}

// plain replaces an error of a request, which can quote what the server sent.
func plain(err error) error {
	var timedOut interface{ Timeout() bool }
	switch {
	case errors.Is(err, errRedirects):
		return errRedirects
	case errors.Is(err, errNotWeb):
		return errNotWeb
	case errors.Is(err, fetch.ErrElsewhere):
		return fetch.ErrElsewhere
	case errors.Is(err, context.DeadlineExceeded),
		errors.As(err, &timedOut) && timedOut.Timeout():
		return errors.New("it took too long")
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return errors.New("the connection was lost")
	}
	return errors.New("the request failed")
}
