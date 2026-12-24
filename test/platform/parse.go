package platform

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"regexp"
)

// listFields has the fields of an answer that we saw with HelpVersion: the ID,
// the name, and one more field that shows the kind of the list. The answers of
// all other commands are unknown.
var listFields = map[Op][3]string{
	ListApps:  {"id", "name", "status"},
	ListZones: {"Id", "Name", "Region"},
}

var wholeNumber = regexp.MustCompile(`^[0-9]+\z`)

// ParseList reads the standard output of a list. It accepts exactly one JSON
// value, so an update notice in the output is an error, and never an empty list.
// The answer does not say if a page is missing: a caller must not set Complete
// because of it. An error never shows the output, because the list of zones has
// passwords. The result has names of other people. Observe does not save them.
func ParseList(op Op, stdout []byte) ([]Resource, error) {
	fields, known := listFields[op]
	if !known {
		return nil, Plain("nobody recorded the form of this answer")
	}
	var items []map[string]jsontext.Value
	if err := json.Unmarshal(stdout, &items); err != nil || items == nil {
		return nil, Plain("the output is not exactly one JSON list")
	}
	var found []Resource
	for i, item := range items {
		id, name := text(item[fields[0]]), text(item[fields[1]])
		if v := item[fields[0]]; id == "" && wholeNumber.Match(v) {
			id = string(v)
		}
		if id == "" || name == "" || text(item[fields[2]]) == "" {
			return nil, Plain(fmt.Sprintf("the item %d does not have the fields %q", i+1, fields))
		}
		found = append(found, Resource{ID: id, Name: name})
	}
	return found, nil
}

// text returns a JSON text, or nothing for all other values.
func text(v jsontext.Value) (s string) {
	if v.Kind() != '"' || json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}
