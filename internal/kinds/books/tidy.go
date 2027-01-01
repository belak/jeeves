package books

import (
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"

	"github.com/belak/jeeves/internal/core"
)

func text(value core.Value) string {
	text, _ := value.(core.Text)
	return string(text)
}

// Normalize applies the tidy-up rules to the metadata source's values.
func (Kind) Normalize(
	item core.Item, _ core.Settings,
) (core.Item, []core.Warning, error) {
	var warnings []core.Warning
	for i := range item.Files {
		file := &item.Files[i]
		tidy := func(name string, rule func(string) string) {
			if value := text(file.Fields[name]); value != "" {
				file.Fields[name] = core.Text(rule(value))
			}
		}
		tidy("title", func(title string) string {
			return withoutSeries(title, text(item.Value(file, "series")))
		})
		tidy("series_index", tidyIndex)
		tidy("description", plain)
		if isbn := text(file.Fields["isbn"]); isbn != "" {
			if tidied, ok := tidyISBN(isbn); ok {
				file.Fields["isbn"] = core.Text(tidied)
				continue
			}
			delete(file.Fields, "isbn")
			warnings = append(warnings, core.Warning{
				File: file.Key, Field: "isbn",
				Text: isbn + " isn't a valid ISBN, so it is left out"})
		}
	}
	return item, warnings, nil
}

// Derive fills in what names are made from.
func (Kind) Derive(item core.Item) core.Item {
	series := text(item.Fields["series"])
	folder := series
	for i := range item.Files {
		file := &item.Files[i]
		if series == "" {
			// A place in nothing, if the series was overridden.
			delete(file.Fields, "series_index")
		} else if index := text(file.Fields["series_index"]); index != "" {
			file.Fields["position"] = core.Text(position(index))
		}
		if date := text(file.Fields["date"]); len(date) >= 4 {
			year, err := strconv.ParseInt(date[:4], 10, 64)
			if err == nil {
				file.Fields["year"] = core.Int(year)
			}
		}
	}
	// A book without a series has an item of its own.
	if series == "" && len(item.Files) == 1 {
		book := &item.Files[0]
		folder = text(item.Value(book, "title"))
		authors, _ := item.Value(book, "author").(core.List)
		if item.Fields["series_author"] == nil && len(authors) > 0 {
			item.Fields["series_author"] = core.Text(authors[0])
		}
	}
	if folder != "" {
		item.Fields["series_or_title"] = core.Text(folder)
	}
	return item
}

var number = regexp.MustCompile(`^0*([0-9]+)(?:\.([0-9]*?)0*)?$`)

// tidyIndex writes a place in a series without zeros that say nothing. One
// that isn't a number stays as it is.
func tidyIndex(index string) string {
	parts := number.FindStringSubmatch(index)
	switch {
	case parts == nil:
		return index
	case parts[2] == "":
		return parts[1]
	}
	return parts[1] + "." + parts[2]
}

// position pads the whole part, so that 02.5 sorts between 02 and 03.
func position(index string) string {
	index = tidyIndex(index)
	whole, _, _ := strings.Cut(index, ".")
	if len(whole) == 1 && number.MatchString(index) {
		return "0" + index
	}
	return index
}

// withoutSeries takes the series off the end of a title that repeats it, as in
// "Sourcery (Discworld, #5)".
func withoutSeries(title, series string) string {
	if series == "" {
		return title
	}
	if len(series) > 4 && strings.EqualFold(series[:4], "the ") {
		series = series[4:]
	}
	repeated := regexp.MustCompile(`(?i)\s*[(\[](?:the\s+)?` +
		regexp.QuoteMeta(series) + `(?:\s+series)?` +
		`(?:,?\s*(?:#|book|volume|vol\.?|part|no\.?)?\s*[0-9]+(?:\.[0-9]+)?)?` +
		`[)\]]$`)
	if short := repeated.ReplaceAllLiteralString(title, ""); short != "" {
		return short
	}
	return title
}

func isbnDigits(isbn string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(isbn)
}

// tidyISBN returns an ISBN as an ISBN-13, if its check digit is right.
func tidyISBN(isbn string) (string, bool) {
	digits := isbnDigits(isbnPrefix.ReplaceAllLiteralString(isbn, ""))
	if !isbnShape.MatchString(digits) {
		return "", false
	}
	if len(digits) == 13 {
		known := strings.HasPrefix(digits, "978") || strings.HasPrefix(digits, "979")
		return digits, known && digits == withCheckDigit(digits[:12])
	}
	sum := 0
	for i, c := range strings.ToUpper(digits) {
		value := int(c - '0')
		if c == 'X' {
			value = 10
		}
		sum += (10 - i) * value
	}
	return withCheckDigit("978" + digits[:9]), sum%11 == 0
}

func withCheckDigit(digits string) string {
	sum := 0
	for i, c := range digits {
		sum += int(c-'0') * (1 + i%2*2)
	}
	return fmt.Sprint(digits, (10-sum%10)%10)
}

var (
	lineBreak = regexp.MustCompile(`(?i)<br\b[^<>]*>`)
	block     = regexp.MustCompile(
		`(?i)</?(?:p|div|h[1-6]|ul|ol|li|blockquote|hr|table|tr)\b[^<>]*>`)
	markup    = regexp.MustCompile(`(?s)<!--.*?-->|</?[a-zA-Z][^<>]*>`)
	manyEmpty = regexp.MustCompile(`\n{3,}`)
)

// plain turns a description into plain text, with an empty line between
// paragraphs.
func plain(s string) string {
	// White space means nothing in HTML, but plain text has lines.
	if lineBreak.MatchString(s) || block.MatchString(s) {
		s = strings.Join(strings.Fields(s), " ")
	}
	s = lineBreak.ReplaceAllLiteralString(s, "\n")
	s = block.ReplaceAllLiteralString(s, "\n\n")
	s = html.UnescapeString(markup.ReplaceAllLiteralString(s, ""))
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = strings.Join(strings.Fields(line), " ")
	}
	return strings.TrimSpace(manyEmpty.ReplaceAllLiteralString(
		strings.Join(lines, "\n"), "\n\n"))
}
