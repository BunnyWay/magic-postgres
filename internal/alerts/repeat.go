package alerts

import (
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

const (
	// repeatAfter is the time until the target hears again of a failure that
	// continues.
	repeatAfter = 6 * time.Hour
	// mostReasons limits the different reasons of one event in this time.
	mostReasons = 5
)

// All events go out, except the ones in the next two lists. So nobody can
// forget to add a new failure here.
var (
	// quiet are only for the log.
	quiet = []string{"backups_deleted", "deletion_off"}
	// routine go out only if they end a failure.
	routine = []string{"backup_done", "certificate_new", "database_ready"}
	// ends has the failures that an event ends.
	ends = map[string][]string{
		"backup_done":    {"backup_failed", "changes_missing"},
		"changes_arrive": {"changes_wait"},
		"gap_closed":     {"changes_dropped", "changes_missing", "backup_failed"},

		"certificate_new": {"certificate_failed", "outside_closed"},
		"database_ready":  {"start_waits"},
	}
)

// memory knows what the target already heard. It has the time of the last call
// for each event and reason. An event with an entry is open, until a different
// event ends it.
type memory struct {
	sent map[string]map[string]time.Time
}

// cause separates two calls of the same event. Other facts always change.
func cause(e message.Event) string { return e.Code + " " + e.Facts[reasonFact] }

// take tells if an event must go out, and remembers it.
func (m *memory) take(e message.Event, now time.Time) bool {
	if slices.Contains(quiet, e.Name) {
		return false
	}
	ended := false
	for _, name := range ends[e.Name] {
		ended = ended || len(m.sent[name]) > 0
		delete(m.sent, name)
	}
	if ends[e.Name] != nil {
		// The end of a failure is no failure, so it is never open.
		return ended || !slices.Contains(routine, e.Name)
	}
	causes := m.sent[e.Name]
	last, known := causes[cause(e)]
	if known && now.Sub(last) < repeatAfter {
		return false
	}
	if !known && len(causes) >= mostReasons {
		oldest := ""
		for c, at := range causes {
			if oldest == "" || at.Before(causes[oldest]) {
				oldest = c
			}
		}
		if now.Sub(causes[oldest]) < repeatAfter {
			return false
		}
		delete(causes, oldest)
	}
	if causes == nil {
		causes = map[string]time.Time{}
		if m.sent == nil {
			m.sent = map[string]map[string]time.Time{}
		}
		m.sent[e.Name] = causes
	}
	causes[cause(e)] = now
	return true
}

// lost forgets the time of a call that never arrived, so the next one goes out.
// The failure stays open.
func (m *memory) lost(e message.Event) {
	if _, open := m.sent[e.Name][cause(e)]; open {
		m.sent[e.Name][cause(e)] = time.Time{}
	}
}
