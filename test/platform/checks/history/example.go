package history

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// Example is a small fixture with the schedule of the real one, for tests with stand-ins. Its files
// are no real backups.
func Example(now time.Time) (Fixture, map[string][]byte) {
	f := Fixture{ID: "abcdefghijkl", Name: "retention-abcdefghijkl", Image: "sha256:1", SystemID: "7", SegmentSize: 1 << 20, Days: 6, Journal: []byte("{}")}
	content := map[string][]byte{}
	add := func(key string) {
		content[key] = []byte("content of " + key)
		f.Objects = append(f.Objects, NewObject(key, content[key]))
	}
	for _, key := range []string{"backup/main/backup.info", "backup/main/backup.info.copy", "archive/main/archive.info", "archive/main/archive.info.copy"} {
		add(key)
	}
	full := ""
	for i, offset := range []int{-26, -22, -18, -14, -10, -8, -6, -4, -2, 0} {
		at := now.Add(time.Duration(offset)*day - time.Minute)
		label := at.Format("20060102-150405")
		if slices.Contains([]int{-26, -18, -10, -2}, offset) {
			full = label + "F"
			label = full
		} else {
			label = full + "_" + label + "I"
		}
		first := fmt.Sprintf("0000000100000000%08X", 2*i+2)
		f.Backups = append(f.Backups, Backup{Label: label, First: first, Start: at, Stop: at.Add(10 * time.Second)})
		add("backup/main/" + label + "/backup.manifest")
		add("backup/main/" + label + "/bundle/1")
		add("backup/main/backup.history/2026/" + label + ".manifest.gz")
		add("archive/main/19-1/0000000100000000/" + first + "-" + strings.Repeat("a", 40) + ".gz")
		add("archive/main/19-1/0000000100000000/" + first + ".00000028.backup")
	}
	f.Moments = []Moment{
		{"oldest", now.Add(-10 * day).Format(time.RFC3339), "-26 -22 -18 -14 -10"},
		{"newest", "", "-26 -22 -18 -14 -10 -8 -6 -4 -2 0 1"},
	}
	return f, content
}
