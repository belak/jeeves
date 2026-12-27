package core

// Drawing new images below a review with the Kitty graphics protocol:
// https://sw.kovidgoyal.net/kitty/graphics-protocol/

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"github.com/belak/jeeves/internal/picture"
)

const (
	// mostDrawn is how many images one command draws.
	mostDrawn = 6
	// The most rows and columns that one takes, and the columns before it.
	previewRows    = 12
	previewColumns = 40
	previewIndent  = 4
	// previewSide is the most pixels of what is sent.
	previewSide = 480
	// chunk is the most that one escape sequence can hold.
	chunk = 4096
)

// Previews draws the images that changes add, for a terminal that can show
// them. A nil one draws nothing.
type Previews struct {
	Rows, Columns int // of the terminal
	drawn, others int
}

// Plan draws the new images of a plan.
func (p *Previews) Plan(plan *Plan) string {
	return p.of(plan.Changes, plan.content)
}

// Import draws the new images of an import. It starts the count again, since a
// new review replaces the last one.
func (p *Previews) Import(plan *Import) string {
	if p != nil {
		p.drawn, p.others = 0, 0
	}
	// A file of the input that stays as it is isn't among the changes.
	var changes []Change
	for _, file := range plan.added.Files {
		changes = append(changes, Add(file))
	}
	return p.of(append(changes, plan.Changes...), plan.added.Content)
}

// Rest says how many images there were too many to draw, and forgets them.
func (p *Previews) Rest() string {
	if p == nil || p.others == 0 {
		return ""
	}
	n := p.others
	p.others = 0
	return Count(n, "more image") + " not drawn\n"
}

// newImage is one image that changes add.
type newImage struct {
	files []string // empty when it is for the whole item
	name  string
	data  Data
}

// newImages lists each image once, however many files get it. A copy is the
// same as what it was made from, and added files come first.
func newImages(changes []Change) []newImage {
	var out []newImage
	seen := map[ContentHash]int{}
	add := func(file FileKey, name string, data Data) {
		id := data.Of
		if id == "" {
			id = data.Hash
		}
		at, ok := seen[id]
		if !ok {
			at = len(out)
			seen[id] = at
			out = append(out, newImage{name: name, data: data})
		}
		if file != "" && out[at].name == name &&
			!slices.Contains(out[at].files, string(file)) {
			out[at].files = append(out[at].files, string(file))
		}
	}
	for _, change := range changes {
		if c, ok := change.(Add); ok {
			add("", c.Name, c.Data)
		}
	}
	for _, change := range changes {
		if c, ok := change.(Set); ok {
			if data, ok := c.After.(Data); ok {
				add(c.File, c.Field, data)
			}
		}
	}
	return out
}

// of draws each new image. One that can't be drawn is left out.
func (p *Previews) of(changes []Change, content Content) string {
	if p == nil || content == nil {
		return ""
	}
	var out strings.Builder
	for _, img := range newImages(changes) {
		if p.drawn >= mostDrawn {
			p.others++
			continue
		}
		data, err := content(img.data)
		if err != nil {
			continue
		}
		small, width, height, err := picture.Thumbnail(data, previewSide)
		if err != nil {
			continue
		}
		rows := p.fit(width, height)
		if rows == 0 {
			continue
		}
		p.drawn++
		out.WriteString("  ")
		if len(img.files) > 0 {
			out.WriteString(Printable(strings.Join(img.files, ", ")) + " ")
		}
		draw(&out, Printable(img.name), small, rows)
	}
	return out.String()
}

// fit is how many rows to draw an image in, or 0 if it can't be drawn
// sensibly. The terminal works out the columns, which are about half as wide
// as a row is tall.
func (p *Previews) fit(width, height int) int {
	columns := max(0, min(p.Columns-previewIndent, previewColumns))
	// Leaves room for the question and some of the text.
	return min(columns*height/(2*width), previewRows, p.Rows/2)
}

func draw(out *strings.Builder, name string, png []byte, rows int) {
	// Terminals differ in where an image leaves the cursor. This makes room
	// for it first, so that the cursor doesn't have to move.
	fmt.Fprintf(out, "%s:%s\x1b[%dA%s", name,
		strings.Repeat("\n", rows+1), rows, strings.Repeat(" ", previewIndent))
	data := base64.StdEncoding.EncodeToString(png)
	// The terminal doesn't answer, not even with an error, since that would
	// look like typing.
	keys := fmt.Sprintf("a=T,f=100,C=1,r=%d,", rows)
	for len(data) > 0 {
		part := data[:min(len(data), chunk)]
		data = data[len(part):]
		more := 0
		if len(data) > 0 {
			more = 1
		}
		fmt.Fprintf(out, "\x1b_G%sq=2,m=%d;%s\x1b\\", keys, more, part)
		keys = ""
	}
	fmt.Fprintf(out, "\r\x1b[%dB\n", rows)
}
