package backup

import (
	"encoding/json"
	"errors"
	"path"
	"slices"
	"strings"
)

// Listing is a complete list of the files in a part of the repository.
type Listing struct {
	base  string
	valid bool
	files map[string]int64
	// markers are the folders that Bunny S3 keeps after their last file is gone.
	markers []string
}

var errAnswer = errors.New("the backup tool gave no answer that the image understands")

// ParseListing reads "repo-ls --recurse --output=json <base>". The base is a
// folder in the repository, and empty for all of it.
func ParseListing(base string, o Output) (Listing, error) {
	if o.failed() {
		return Listing{}, errAnswer
	}
	if base != "" && !local(base) {
		return Listing{}, errors.New("the listing must start inside the repository")
	}
	var entries map[string]*struct {
		Type string
		Size *int64
	}
	if err := json.Unmarshal(o.Stdout, &entries); err != nil || entries == nil {
		return Listing{}, errAnswer
	}
	l := Listing{base: base, valid: true, files: map[string]int64{}}
	for name, e := range entries {
		if e == nil {
			return Listing{}, errAnswer
		}
		if e.Type == "path" {
			continue
		}
		// Bunny S3 keeps a folder as a file without content, and with this name.
		marker := strings.HasSuffix(name, "/")
		if e.Type != "file" || e.Size == nil || *e.Size < 0 || !local(strings.TrimSuffix(name, "/")) {
			return Listing{}, errAnswer
		}
		if base != "" {
			name = base + "/" + name
		}
		if marker && *e.Size == 0 {
			l.markers = append(l.markers, strings.TrimSuffix(name, "/"))
			continue
		}
		l.files[name] = *e.Size
	}
	return l, nil
}

// local tells if a path stays inside the repository.
func local(name string) bool {
	return name != "" && path.Clean(name) == name && !path.IsAbs(name) && name != ".." && !strings.HasPrefix(name, "../")
}

// Bytes is the size of all files.
func (l Listing) Bytes() (sum int64) {
	for _, size := range l.files {
		sum += size
	}
	return sum
}

// covers tells if the list has all files of a folder.
func (l Listing) covers(folder string) bool {
	return l.valid && (l.base == "" || inside(l.base, folder))
}

// has tells if a file exists and is not empty.
func (l Listing) has(file string) bool { return l.files[file] > 0 }

// marked tells if a folder, or a folder in it, stays without files.
func (l Listing) marked(folder string) bool {
	return slices.ContainsFunc(l.markers, func(marker string) bool { return inside(folder, marker) })
}
