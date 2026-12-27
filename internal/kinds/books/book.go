package books

import "github.com/belak/jeeves/internal/core"

// book holds what a book's metadata says.
type book struct {
	title       string
	authors     []string
	series      string
	seriesIndex string
	date        string
	publisher   string
	language    string
	description string
}

type textField struct {
	name  string
	value *string
}

// texts pairs each text field with its name.
func (b *book) texts() []textField {
	return []textField{
		{"title", &b.title},
		{"series", &b.series},
		{"series_index", &b.seriesIndex},
		{"date", &b.date},
		{"publisher", &b.publisher},
		{"language", &b.language},
		{"description", &b.description},
	}
}

func newBook(fields core.Fields) book {
	var b book
	for _, field := range b.texts() {
		text, _ := fields[field.name].(core.Text)
		*field.value = string(text)
	}
	authors, _ := fields["author"].(core.List)
	b.authors = authors
	return b
}

func (b book) fields() core.Fields {
	fields := core.Fields{}
	for _, field := range b.texts() {
		if *field.value != "" {
			fields[field.name] = core.Text(*field.value)
		}
	}
	if b.authors != nil {
		fields["author"] = core.List(b.authors)
	}
	return fields
}
