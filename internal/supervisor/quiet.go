package supervisor

import (
	"bytes"
	"io"
)

// Postgres writes this line, and a second one with the detail, if a change file
// waits and archive_command is empty. This is correct for a private start: the
// file waits for the normal start. The customer cannot act on it.
var (
	hint       = []byte(`WARNING:  "archive_mode" enabled, yet archiving is not configured`)
	hintDetail = []byte(`DETAIL:  "archive_command" is not set.`)
)

// quiet is the log of a private Postgres without this one hint. Each other line
// goes to the log. Call Close after Postgres ended.
type quiet struct {
	log io.Writer
	// rest is a line without its end.
	rest []byte
	// hinted means that the last line was the hint.
	hinted bool
}

// Write never fails, so the log cannot stop Postgres.
func (q *quiet) Write(p []byte) (int, error) {
	q.rest = append(q.rest, p...)
	end := bytes.LastIndexByte(q.rest, '\n') + 1
	var keep []byte
	for line := range bytes.Lines(q.rest[:end]) {
		text := bytes.TrimSuffix(line, []byte("\n"))
		detail := q.hinted && bytes.HasSuffix(text, hintDetail)
		if q.hinted = bytes.HasSuffix(text, hint); !q.hinted && !detail {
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
