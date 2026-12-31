package supervisor

import (
	"bytes"
	"io"
)

// hints are pairs of lines that Postgres writes in a private start. Both are
// correct there, and the customer cannot act on them:
//   - A change file waits, and archive_command is empty. The file waits for the
//     normal start.
//   - A replica has no connection to its primary. The normal start has one.
var hints = [][2][]byte{
	{[]byte(`WARNING:  "archive_mode" enabled, yet archiving is not configured`), []byte(`DETAIL:  "archive_command" is not set.`)},
	{[]byte(`WARNING:  specified neither "primary_conninfo" nor "restore_command"`),
		[]byte(`HINT:  The database server will regularly poll the pg_wal subdirectory to check for files placed there.`)},
}

// quiet is the log of a private Postgres without the hints. Each other line
// goes to the log. Call Close after Postgres ended.
type quiet struct {
	log io.Writer
	// rest is a line without its end.
	rest []byte
	// second is the line that belongs to the last one, if this was a hint.
	second []byte
}

// Write never fails, so the log cannot stop Postgres.
func (q *quiet) Write(p []byte) (int, error) {
	q.rest = append(q.rest, p...)
	end := bytes.LastIndexByte(q.rest, '\n') + 1
	var keep []byte
	for line := range bytes.Lines(q.rest[:end]) {
		text := bytes.TrimSuffix(line, []byte("\n"))
		hidden := q.second != nil && bytes.HasSuffix(text, q.second)
		q.second = nil
		for _, hint := range hints {
			if bytes.HasSuffix(text, hint[0]) {
				q.second, hidden = hint[1], true
			}
		}
		if !hidden {
			keep = append(keep, line...)
		}
	}
	q.rest = append(q.rest[:0], q.rest[end:]...)
	if len(keep) > 0 {
		q.log.Write(keep)
	}
	return len(p), nil
}

// Close writes a last line that has no end.
func (q *quiet) Close() {
	if len(q.rest) > 0 {
		q.log.Write(q.rest)
		q.rest = nil
	}
}
