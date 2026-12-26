package backup

import (
	"slices"
	"testing"
)

func listing(t *testing.T, base, text string) Listing {
	t.Helper()
	l, err := ParseListing(base, Output{Stdout: []byte(text)})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestListing(t *testing.T) {
	l := listing(t, "backup", `{
		".": {"type":"path"},
		"main": {"type":"path"},
		"main/20261201-000000F/": {"type":"file","size":0,"time":1},
		"main/odd/": {"type":"file","size":3,"time":1},
		"main/empty": {"type":"file","size":0,"time":1},
		"main/backup.info": {"type":"file","size":7,"time":1}}`)
	var got []string
	for path := range l.files {
		got = append(got, path)
	}
	slices.Sort(got)
	// A folder marker is not data. All other files are, also empty ones.
	if want := []string{"backup/main/backup.info", "backup/main/empty", "backup/main/odd/"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if l.Bytes() != 10 {
		t.Errorf("%d bytes", l.Bytes())
	}
	if !l.covers("backup/main") || l.covers("archive") || l.covers("") {
		t.Error("wrong coverage")
	}
	if !listing(t, "", `{}`).covers("archive/main") {
		t.Error("the root must cover everything")
	}
}

// TestFoldersWithoutFiles has the form of a live answer after a deletion: the tool
// shows a folder of Bunny S3 as a path, and never as a file.
func TestFoldersWithoutFiles(t *testing.T) {
	l := listing(t, "backup", `{
		".": {"type":"path"},
		"main": {"type":"path"},
		"main/20261101-030000F": {"type":"path"},
		"main/20261101-030000F_20261103-030000I": {"type":"path"},
		"main/20261101-030000F_20261103-030000I/": {"type":"file","size":0,"time":1},
		"main/20261108-030000F": {"type":"path"},
		"main/20261108-030000F/bundle": {"type":"path"},
		"main/20261108-030000F/bundle/1": {"type":"file","size":0,"time":1},
		"main/20261108-030000F/pg_data": {"type":"path"},
		"../20261108-030000F": {"type":"path"}}`)
	slices.Sort(l.folders)
	want := []string{"backup/main/20261101-030000F", "backup/main/20261101-030000F_20261103-030000I", "backup/main/20261108-030000F/pg_data"}
	if !slices.Equal(l.folders, want) {
		t.Errorf("%v, want %v", l.folders, want)
	}
}

func TestListingRefusesUncertainAnswers(t *testing.T) {
	for name, o := range map[string]Output{
		"failed":             {Exit: 41, Stdout: []byte(`{}`)},
		"error in text":      {Stdout: []byte(`{}`), Stderr: []byte("ERROR: [041]: x")},
		"nothing":            {},
		"null":               {Stdout: []byte(`null`)},
		"list":               {Stdout: []byte(`[]`)},
		"cut":                {Stdout: []byte(`{".":{"type":"path"}`)},
		"two answers":        {Stdout: []byte(`{}{}`)},
		"error as an answer": {Stdout: []byte(`{"error":"denied"}`)},
		"error as an entry":  {Stdout: []byte(`{"error":{"message":"denied"}}`)},
		"null entry":         {Stdout: []byte(`{"a":null}`)},
		"file, no size":      {Stdout: []byte(`{"a":{"type":"file"}}`)},
		"wrong size":         {Stdout: []byte(`{"a":{"type":"file","size":-1}}`)},
		"unknown type":       {Stdout: []byte(`{"a":{"type":"new","size":1}}`)},
		"other place":        {Stdout: []byte(`{"../a":{"type":"file","size":1}}`)},
		"full path":          {Stdout: []byte(`{"/a":{"type":"file","size":1}}`)},
	} {
		if _, err := ParseListing("", o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParseListing("../x", Output{Stdout: []byte(`{}`)}); err == nil {
		t.Error("a wrong base is accepted")
	}
	// The zero value is not an empty listing.
	if (Listing{}).covers("") {
		t.Error("a missing listing covers something")
	}
}
