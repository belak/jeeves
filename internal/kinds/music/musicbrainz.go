package music

// The parts of the MusicBrainz web service that music needs.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/belak/jeeves/internal/core"
)

const (
	userAgent = "jeeves/0.1.0 ( https://github.com/belak/jeeves )"
	// How often a request is sent again if MusicBrainz was too busy for it,
	// or the connection was lost.
	retries     = 3
	maxResponse = 32 << 20
	timeout     = 30 * time.Second
	searchLimit = 25

	releaseInc = "artist-credits+labels+recordings+release-groups+media+" +
		"recording-level-rels+work-rels+work-level-rels+artist-rels"

	variousArtistsID = "89ad4ac3-39f7-470e-963a-56509c546377"
)

// specialPurpose artists have placeholders for names, such as "[theatre]". A
// credit has the name that the release printed.
var specialPurpose = []string{
	"66ea0139-149f-4a0c-8fbf-5ea9ec4a6e49", // [Disney]
	"f731ccc4-e22a-43af-a747-64213329e088", // [anonymous]
	"90068d37-bae7-4292-be4a-704c145bd616", // [church chimes]
	"33cf029c-63b0-41a0-9855-be2a3665fb3b", // [data]
	"314e1c25-dde7-4e4d-b2f4-0a7b9f7c56dc", // [dialogue]
	"80a8851f-444c-4539-892b-ad2a49292aa9", // [language instruction]
	"eec63d3c-3b81-4ad4-b1e4-7c147d4d2b61", // [no artist]
	"a0ef7e1d-44ff-4039-9435-7d5fefdeecc9", // [theatre]
	"9be7f096-97ec-4615-8957-8d40b5dcbc41", // [traditional]
	"459a4aa6-b6b7-4c89-a42b-03acddbe1f80", // [unknown animal]
	"125ec42a-7229-4250-afc5-e057484327fe", // [unknown]
}

const uuid = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var idPattern = regexp.MustCompile(`(?i)^(?:musicbrainz:|` +
	`(?:https?://)?(?:[a-z0-9-]+\.)*musicbrainz\.org/` +
	`(release|release-group)/)?(` + uuid + `)(?:[/?#].*)?$`)

// parseMBID reads an ID, or the URL of a release or release group.
func parseMBID(text string) (id string, group, ok bool) {
	found := idPattern.FindStringSubmatch(strings.TrimSpace(text))
	if found == nil {
		return "", false, false
	}
	group = strings.EqualFold(found[1], "release-group")
	return strings.ToLower(found[2]), group, true
}

// lucenePhrase quotes text for a search.
func lucenePhrase(text string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(text) + `"`
}

// mbClient asks one server, no more often than every interval.
type mbClient struct {
	url      string
	interval time.Duration
	http     *http.Client

	mu   sync.Mutex
	last time.Time
	// seen holds the responses, since a release that was looked at to rank it
	// is needed again when it is chosen.
	seen map[string][]byte
}

func newMBClient(url string, interval time.Duration) *mbClient {
	c := &mbClient{
		url:      url,
		interval: interval,
		seen:     map[string][]byte{},
	}
	c.http = &http.Client{Transport: transport, Timeout: timeout,
		CheckRedirect: c.redirected}
	return c
}

// sharedClient is what the whole process uses, which is what limits the
// requests.
var sharedClient = sync.OnceValues(func() (*mbClient, error) {
	url, interval, err := mbServer()
	if err != nil {
		return nil, fmt.Errorf("can't read from MusicBrainz: %w", err)
	}
	return newMBClient(url, interval), nil
})

// get reads the response for a path, which may have a query, into out. It
// returns false if there is no such thing.
func (c *mbClient) get(path string, out any) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	failed := func(err error) (bool, error) {
		return false, fmt.Errorf("can't read from MusicBrainz: %w", err)
	}
	body, ok := c.seen[path]
	if !ok {
		var err error
		if body, err = c.fetch(path); err != nil {
			return failed(err)
		}
		if body == nil {
			return false, nil
		}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return failed(err)
	}
	c.seen[path] = body
	return true, nil
}

// fetch returns nil for what isn't there.
func (c *mbClient) fetch(path string) ([]byte, error) {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	address := c.url + "/" + path + separator + "fmt=json"
	for tries := 0; ; tries++ {
		c.wait()
		status, body, err := c.request(address)
		switch {
		case err != nil:
			if tries >= retries || !lost(err) {
				return nil, err
			}
		case status == http.StatusOK:
			return body, nil
		case status == http.StatusNotFound:
			return nil, nil
		case status != http.StatusServiceUnavailable || tries >= retries:
			return nil, fmt.Errorf("the server answered %d %s",
				status, http.StatusText(status))
		}
		time.Sleep(time.Duration(tries+1) * c.interval)
	}
}

func (c *mbClient) request(address string) (int, []byte, error) {
	request, err := http.NewRequest(http.MethodGet, address, nil)
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("User-Agent", userAgent)
	request.Header.Set("Accept", "application/json")
	response, err := c.http.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
	if err == nil && len(body) > maxResponse {
		err = errors.New("the response is too large")
	}
	return response.StatusCode, body, err
}

// redirected keeps a redirect within the rate limit, as another request.
func (c *mbClient) redirected(_ *http.Request, via []*http.Request) error {
	// Go's own limit, which setting CheckRedirect replaces.
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	c.wait()
	return nil
}

// wait waits until the next request may be sent. The caller holds mu.
func (c *mbClient) wait() {
	time.Sleep(time.Until(c.last.Add(c.interval)))
	c.last = time.Now()
}

// lost says whether the connection went away, which is worth another try.
func lost(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE)
}

// lookUpRelease gets a release with its tracks.
func lookUpRelease(id string) (mbRelease, error) {
	var out mbRelease
	client, err := sharedClient()
	if err != nil {
		return out, err
	}
	found, err := client.get("release/"+id+"?inc="+releaseInc, &out)
	if err != nil {
		return out, err
	}
	if !found {
		return out, unusable{&core.NoEntryError{ID: "musicbrainz:" + id}}
	}
	if err := out.check(); err != nil {
		return out, unusable{err}
	}
	if err := out.checkTracks(); err != nil {
		return out, unusable{err}
	}
	return out, nil
}

// errUnusable marks a release that can't be used, unlike a server that can't
// be asked.
var errUnusable = errors.New("unusable release")

type unusable struct{ error }

func (unusable) Is(target error) bool { return target == errUnusable }

func (u unusable) Unwrap() error { return u.error }

// searchReleases runs a search, which gives releases without their tracks.
func searchReleases(query string) ([]mbRelease, error) {
	client, err := sharedClient()
	if err != nil {
		return nil, err
	}
	var out struct {
		Releases []mbRelease `json:"releases"`
	}
	params := url.Values{
		"query": {query}, "limit": {strconv.Itoa(searchLimit)},
	}
	if _, err := client.get("release?"+params.Encode(), &out); err != nil {
		return nil, err
	}
	for _, release := range out.Releases {
		if err := release.check(); err != nil {
			return nil, err
		}
	}
	return out.Releases, nil
}

// mbRelease is a release. MusicBrainz sends null for what it doesn't know,
// which decodes as nothing.
type mbRelease struct {
	ID           string     `json:"id"`
	Title        string     `json:"title"`
	Date         string     `json:"date"`
	Country      string     `json:"country"`
	ArtistCredit []mbCredit `json:"artist-credit"`
	ReleaseGroup struct {
		ID               string `json:"id"`
		FirstReleaseDate string `json:"first-release-date"`
	} `json:"release-group"`
	LabelInfo []struct {
		CatalogNumber string `json:"catalog-number"`
		Label         struct {
			Name string `json:"name"`
		} `json:"label"`
	} `json:"label-info"`
	Media []mbMedium `json:"media"`
	// TrackCount and Score come with search results.
	TrackCount int `json:"track-count"`
	Score      int `json:"score"`
}

type mbMedium struct {
	Position int    `json:"position"`
	Format   string `json:"format"`
	// TrackCount doesn't count the pregap track.
	TrackCount int       `json:"track-count"`
	Tracks     []mbTrack `json:"tracks"`
	// Pregap is the hidden track before the first one, at position 0.
	Pregap *mbTrack `json:"pregap"`
}

type mbTrack struct {
	ID           string     `json:"id"`
	Position     int        `json:"position"`
	Title        string     `json:"title"`
	Length       int        `json:"length"`
	ArtistCredit []mbCredit `json:"artist-credit"`
	Recording    struct {
		ID        string       `json:"id"`
		Length    int          `json:"length"`
		Relations []mbRelation `json:"relations"`
	} `json:"recording"`
}

type mbCredit struct {
	Name       string   `json:"name"` // as printed on the release
	JoinPhrase string   `json:"joinphrase"`
	Artist     mbArtist `json:"artist"`
}

type mbArtist struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	SortName string `json:"sort-name"`
}

type mbRelation struct {
	Type   string    `json:"type"`
	Artist *mbArtist `json:"artist"`
	Work   *struct {
		Relations []mbRelation `json:"relations"`
	} `json:"work"`
}

var releaseIDPattern = regexp.MustCompile(`^` + uuid + `$`)

func badResponse(why string) error {
	return errors.New("can't read from MusicBrainz: " + why)
}

// check refuses what can't be a release.
func (r mbRelease) check() error {
	if !releaseIDPattern.MatchString(r.ID) {
		return badResponse("the response isn't a release")
	}
	return nil
}

// checkTracks refuses a looked up release whose tracks don't each have a place
// of their own. Those of a search have none.
func (r mbRelease) checkTracks() error {
	seen := map[core.FileKey]bool{}
	for _, part := range r.parts() {
		if seen[part.Key] {
			return badResponse("it lists two tracks as " + string(part.Key))
		}
		seen[part.Key] = true
	}
	for _, medium := range r.Media {
		if medium.Position < 1 ||
			slices.ContainsFunc(medium.Tracks, func(t mbTrack) bool {
				return t.Position < 0
			}) {
			return badResponse("it has a disc or track without a position")
		}
	}
	return nil
}

// fields are the values that describe the whole album.
func (r mbRelease) fields() core.Fields {
	name, sort, ids := flatten(r.ArtistCredit)
	compilation := name == variousArtists || len(r.ArtistCredit) > 0 &&
		r.ArtistCredit[0].Artist.ID == variousArtistsID
	out := core.Fields{}
	putText(out, "album", r.Title)
	putText(out, "albumartist", name)
	putText(out, "albumartist_sort", sort)
	putList(out, "mb_albumartistid", ids)
	putText(out, "date", knownDate(r.Date))
	putText(out, "original_date", knownDate(r.ReleaseGroup.FirstReleaseDate))
	if compilation {
		out["compilation"] = core.Bool(true)
	}
	if len(r.Media) > 0 {
		out["discs"] = core.Int(len(r.Media))
	}
	putText(out, "mb_albumid", r.ID)
	putText(out, "mb_releasegroupid", r.ReleaseGroup.ID)
	return out
}

// parts are the tracks of every disc in order, each disc's pregap track first.
func (r mbRelease) parts() []core.Part {
	var out []core.Part
	for _, medium := range r.Media {
		if medium.Pregap != nil {
			out = append(out, r.part(medium.Position, *medium.Pregap))
		}
		for _, track := range medium.Tracks {
			out = append(out, r.part(medium.Position, track))
		}
	}
	return out
}

func (r mbRelease) part(disc int, track mbTrack) core.Part {
	credit := track.ArtistCredit
	if len(credit) == 0 {
		credit = r.ArtistCredit
	}
	composer, composerSort := composers(track.Recording.Relations)
	_, _, artistIDs := flatten(credit)
	length := track.Length
	if length == 0 {
		length = track.Recording.Length
	}
	fields := core.Fields{
		"disc": core.Int(disc), "number": core.Int(track.Position),
	}
	putText(fields, "title", track.Title)
	putList(fields, "artist_credit", alternate(credit))
	putList(fields, "mb_artistid", artistIDs)
	putText(fields, "composer", composer)
	putText(fields, "composer_sort", composerSort)
	putText(fields, "mb_trackid", track.Recording.ID)
	putText(fields, "mb_releasetrackid", track.ID)
	return core.Part{
		Key:    core.FileKey(fmt.Sprintf("%d-%02d", disc, track.Position)),
		ID:     track.ID,
		Fields: fields,
		Length: time.Duration(max(length, 0)) * time.Millisecond,
	}
}

// trackCount is how many tracks there are, besides pregap tracks.
func (r mbRelease) trackCount() int {
	count := 0
	for _, medium := range r.Media {
		count += max(len(medium.Tracks), medium.TrackCount)
	}
	if count == 0 {
		return r.TrackCount
	}
	return count
}

func (r mbRelease) pregapCount() int {
	count := 0
	for _, medium := range r.Media {
		if medium.Pregap != nil {
			count++
		}
	}
	return count
}

// describe gives the title, artist, year and country, labels, format, and
// track count.
func (r mbRelease) describe() string {
	year := r.Date[:min(4, len(r.Date))]
	var labels []string
	for _, info := range r.LabelInfo {
		label := joinSet(" ", info.Label.Name, info.CatalogNumber)
		if label != "" {
			labels = append(labels, label)
		}
	}
	name, _, _ := flatten(r.ArtistCredit)
	return joinSet(" | ", r.Title, name, joinSet(" ", year, r.Country),
		strings.Join(labels, ", "), r.formats(),
		core.Count(r.trackCount(), "track"))
}

// formats is such as "2xCD" or "CD + DVD".
func (r mbRelease) formats() string {
	counts := map[string]int{}
	var names []string
	for _, medium := range r.Media {
		if counts[medium.Format] == 0 {
			names = append(names, medium.Format)
		}
		counts[medium.Format]++
	}
	var out []string
	for _, name := range names {
		switch {
		case name == "":
		case counts[name] == 1:
			out = append(out, name)
		default:
			out = append(out, fmt.Sprintf("%dx%s", counts[name], name))
		}
	}
	return strings.Join(out, " + ")
}

// composers lists the composers of the works that a recording performs, and
// their sort names, each once.
func composers(relations []mbRelation) (string, string) {
	seen := map[string]bool{}
	var names, sorts []string
	for _, performance := range relations {
		if performance.Type != "performance" || performance.Work == nil {
			continue
		}
		for _, relation := range performance.Work.Relations {
			artist := relation.Artist
			if relation.Type != "composer" || artist == nil {
				continue
			}
			key := firstOf(artist.ID, artist.Name)
			if !seen[key] {
				seen[key] = true
				names = append(names, artist.Name)
				sorts = append(sorts, firstOf(artist.SortName, artist.Name))
			}
		}
	}
	return strings.Join(names, ", "), strings.Join(sorts, ", ")
}

func (c mbCredit) isPlaceholder() bool {
	return c.Name != "" && (c.Artist.Name == "" ||
		slices.Contains(specialPurpose, c.Artist.ID))
}

// artistName is the artist's own name, rather than the one on this release.
func (c mbCredit) artistName() string {
	if c.isPlaceholder() {
		return c.Name
	}
	return c.Artist.Name
}

func (c mbCredit) sortName() string {
	if c.isPlaceholder() {
		return c.Name
	}
	return firstOf(c.Artist.SortName, c.Artist.Name)
}

// flatten makes an artist credit into one name, one sort name, and IDs.
func flatten(credits []mbCredit) (name, sort string, ids []string) {
	for _, credit := range credits {
		name += credit.artistName() + credit.JoinPhrase
		sort += credit.sortName() + credit.JoinPhrase
		if credit.Artist.ID != "" {
			ids = append(ids, credit.Artist.ID)
		}
	}
	return name, sort, ids
}

// alternate gives the names of a credit and the phrases between them.
func alternate(credits []mbCredit) []string {
	var out []string
	for _, credit := range credits {
		out = append(out, credit.artistName(), credit.JoinPhrase)
	}
	// Text after the last name has no name to be between.
	if n := len(out); n > 0 {
		out[n-2] += out[n-1]
		out = out[:n-1]
	}
	return out
}

// knownDate is as much of a date as is known. MusicBrainz has some like
// "????-05".
func knownDate(date string) string {
	for _, length := range []int{10, 7, 4} {
		if len(date) >= length && core.IsDate(date[:length]) {
			return date[:length]
		}
	}
	return ""
}

func firstOf(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// joinSet joins the parts that aren't empty.
func joinSet(separator string, parts ...string) string {
	return strings.Join(slices.DeleteFunc(parts, func(part string) bool {
		return part == ""
	}), separator)
}

func putList(fields core.Fields, name string, values []string) {
	if len(values) > 0 {
		fields[name] = core.List(values)
	}
}
