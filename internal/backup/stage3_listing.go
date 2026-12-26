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
	// markers and folders have no files. Bunny S3 keeps a folder after its last file
	// is gone. The tool shows it as a file with the name of the folder, or as a path.
	markers, folders []string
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
	var folders []string
	for name, e := range entries {
		if e == nil {
			return Listing{}, errAnswer
		}
		if e.Type == "path" {
			if local(name) && name != "." {
				folders = append(folders, path.Join(base, name))
			}
			continue
		}
		// A list of S3 can have a folder as a file without content, and with this name.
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
	filled := map[string]bool{}
	for file := range l.files {
		for folder := path.Dir(file); folder != "." && !filled[folder]; folder = path.Dir(folder) {
			filled[folder] = true
		}
	}
	l.folders = slices.DeleteFunc(folders, func(folder string) bool { return filled[folder] })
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

// entered tells if the tool finds an entry in a folder without files. A path in it is
// an entry, and so is its own marker. Its own path is not.
func (l Listing) entered(folder string) bool {
	return slices.ContainsFunc(l.markers, func(marker string) bool { return inside(folder, marker) }) ||
		slices.ContainsFunc(l.folders, func(f string) bool { return f != folder && inside(folder, f) })
}
