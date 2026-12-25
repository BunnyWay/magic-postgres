package scale

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Some databases have no address, and a single command for each order is too slow. For
// them, one long command writes all orders inside the container, and its output is the
// only connection to this computer. So the record has a different rule than WriteEach:
//
//   - "sent" arrives directly before an order starts, and becomes the intent.
//   - "confirmed" arrives after its commit. Only this line makes an order confirmed.
//   - An order without this line is uncertain, and never lost.
//
// The commands run one after the other, so the lines have the order of the commits.

// StreamScript writes orders from 1 to count for psql, with a pause after each one.
func StreamScript(count int, pause time.Duration) string {
	numbered := func(query string) string { return "replace(" + quoted(query) + ", '$1', n::text)" }
	return scriptHead + "select " + strings.Join([]string{
		numbered("select 'sent', $1"),
		numbered(addOrder),
		numbered("select 'confirmed', $1 || ' ' || " + scriptClock),
		quoted(fmt.Sprintf("do $$begin perform pg_sleep(%.3f); end$$", pause.Seconds())),
	}, ",\n  ") + fmt.Sprintf("\n  from generate_series(1::bigint, %d) n order by n \\gexec\n", count)
}

var (
	sentLine      = regexp.MustCompile(`^sent=([1-9][0-9]{0,8})\z`)
	confirmedLine = regexp.MustCompile(`^confirmed=([1-9][0-9]{0,8}) ([0-9T:.-]{23}Z)\z`)
)

// Stream saves the output of StreamScript in a journal, line by line.
type Stream struct {
	f *journalFile
	// sent and confirmed are the numbers of the newest order.
	sent, confirmed int64
	at              time.Time
	least, most     time.Duration
}

// ErrOtherLine is for a line that is not from StreamScript, for example the error of
// psql after the end of the database. The journal does not change.
var ErrOtherLine = errors.New("the writer sent a line that does not have the known form")

// NewStream starts a new journal.
func NewStream(path string) (*Stream, error) {
	f, err := openJournal(path)
	if err != nil {
		return nil, err
	}
	if f.last > 0 {
		return nil, errors.Join(errors.New("the journal of a stream must be new"), f.Close())
	}
	return &Stream{f: f}, nil
}

// Line saves one complete line that arrived at this moment. A confirmation is on the
// disk before Line returns.
func (s *Stream) Line(text string, at time.Time) error {
	// Two lines can arrive together, and the clock can go back. The order must stay.
	if !at.After(s.at) {
		at = s.at.Add(1)
	}
	if m := sentLine.FindStringSubmatch(text); m != nil {
		if n, _ := strconv.ParseInt(m[1], 10, 64); n != s.sent+1 || s.confirmed != s.sent {
			return ErrOtherLine
		}
		s.sent, s.at = s.sent+1, at
		_, err := s.f.add(line{Type: Intent, N: s.sent, At: at})
		return err
	}
	m := confirmedLine.FindStringSubmatch(text)
	if m == nil {
		return ErrOtherLine
	}
	n, _ := strconv.ParseInt(m[1], 10, 64)
	committed, err := time.Parse(time.RFC3339, m[2])
	if err != nil || n != s.sent || s.confirmed == s.sent {
		return ErrOtherLine
	}
	delay := at.Sub(committed)
	if s.confirmed == 0 {
		s.least, s.most = delay, delay
	}
	s.least, s.most = min(s.least, delay), max(s.most, delay)
	s.confirmed, s.at = n, at
	return s.f.write(line{Type: Confirmed, N: n, At: at})
}

// Delay is how much longer the slowest answer was on its way than the fastest one. A
// constant difference between the two clocks is not in it.
func (s *Stream) Delay() time.Duration { return s.most - s.least }

// Close ends the record. An order without an answer stays uncertain.
func (s *Stream) Close() error { return s.f.Close() }
