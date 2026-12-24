package backup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Queue is what waits for S3.
type Queue struct {
	Files int
	// Bytes counts only change files. The others are very small.
	Bytes int64
	// Oldest is when the first of them became ready.
	Oldest time.Time
	// First and Last are the ends of the change files that wait. Last has the
	// timeline of First.
	First, Last Segment
}

// ReadQueue reads the marks that Postgres writes for each file that waits.
// "wal" is the folder pg_wal.
func ReadQueue(wal string, segmentSize int64) (Queue, error) {
	if !validSize(segmentSize) {
		return Queue{}, errSegmentSize
	}
	entries, err := os.ReadDir(filepath.Join(wal, "archive_status"))
	if err != nil {
		return Queue{}, err
	}
	var q Queue
	// The names are in order.
	for _, e := range entries {
		name, ready := strings.CutSuffix(e.Name(), ".ready")
		if !ready {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			// Postgres finished this one just now.
			continue
		}
		if err != nil {
			return Queue{}, err
		}
		q.Files++
		if s, err := ParseSegment(name); err == nil {
			q.Bytes += segmentSize
			if q.First == (Segment{}) {
				q.First = s
			}
			if s.Timeline == q.First.Timeline {
				q.Last = s
			}
		}
		if q.Oldest.IsZero() || info.ModTime().Before(q.Oldest) {
			q.Oldest = info.ModTime()
		}
	}
	return q, nil
}
