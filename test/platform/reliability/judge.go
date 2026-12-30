package reliability

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The limits come from the values of one soak of 24 hours. README.md has the reasons.
const (
	fullLoad = maxLoad // minutes: a shorter load cannot show a growth without an end
	// The growth is the median of the last hour, minus the median of an hour before it.
	memoryLag   = 2 * time.Hour
	memoryLimit = 1_000_000 // bytes
	filesLag    = 20 * time.Hour
	filesLimit  = 10
	hourValues  = 4 // Of about 6 samples in an hour, some can have no answer.

	archiveLimit = 60 // seconds
	blindLimit   = 30 * time.Minute
	// The platform gives a log line its time up to 3 seconds late.
	logDelay = 5 * time.Second
	// startTime is how long before MP201 a start can refuse or end a connection.
	startTime = 10 * time.Second
)

// Line is one line of the log that has one of the words.
type Line struct {
	At   time.Time `json:"at"`
	Word string    `json:"word"`
	// Text is empty for the codes of the image, because the code says everything.
	Text string `json:"text,omitempty"`
}

// soaked is everything that decides about a soak, except the orders.
type soaked struct {
	full           bool // the load had 24 hours
	samples, looks []Sample
	lines          []Line
	events         []Event
	tests          int       // how often the run asked for a test of the webhook
	s3Closed       time.Time // directly before the run closed S3
	stopAsked      time.Time // directly before the planned stop
}

var (
	startingUp = regexp.MustCompile(` UTC \[\d+\] FATAL:  the database system is starting up$`)
	// A start checks the sort order in a private Postgres, and stops it directly after the last client.
	checkEnds = regexp.MustCompile(` UTC \[\d+\] FATAL:  terminating connection due to administrator command$`)
	cronEnds  = regexp.MustCompile(` UTC \[\d+\] FATAL:  terminating background worker "pg_cron launcher" due to administrator command$`)
	lateFile  = regexp.MustCompile(` UTC \[\d+\] WARNING:  archiving write-ahead log file "[0-9A-F]{24}" failed too many times, will try again later$`)
)

// judge returns the measured values, and all problems. A missing value is a problem too.
func (s soaked) judge() (facts map[string]string, err error) {
	facts = map[string]string{}
	var problems []string
	bad := func(format string, a ...any) { problems = append(problems, fmt.Sprintf(format, a...)) }
	count := func(name string, n int) { facts[name] = strconv.Itoa(n) }

	// The webhook. A second call with the same ID is a repetition, and permitted.
	calls, ids := map[string]int{}, map[string]string{}
	for _, e := range s.events {
		name := e.Name + " " + e.Code
		if before, ok := ids[e.ID]; !ok {
			calls[name]++
		} else if before != name {
			bad("two different events have the same ID")
		}
		ids[e.ID] = name
	}
	count("webhooks", len(ids))
	count("webhooks_again", len(s.events)-len(ids))
	most := map[string]int{"webhook_test MP701": max(s.tests, 1), "changes_wait MP311": 1, "changes_arrive MP312": 1}
	for name, n := range most {
		if calls[name] < 1 || calls[name] > n {
			bad("the event %s arrived with %d IDs, and not with 1 to %d", name, calls[name], n)
		}
	}
	for name := range calls {
		if most[name] == 0 {
			bad("the event %s is not expected", name)
		}
	}

	// The planned outage.
	var opened time.Time
	if i := slices.IndexFunc(s.events, func(e Event) bool { return e.Name == "changes_arrive" }); i >= 0 {
		opened = s.events[i].Received
	}
	outage := func(at time.Time) bool {
		return !s.s3Closed.IsZero() && !at.Before(s.s3Closed) && !at.After(opened.Add(logDelay))
	}

	// The log.
	var ready, ends []time.Time
	for _, l := range s.lines {
		switch l.Word {
		case starts:
			ready = append(ready, l.At)
		case cleanStop:
			ends = append(ends, l.At)
		}
	}
	if len(ends) != 1 || ends[0].Before(s.stopAsked) {
		bad("the log does not have exactly one clean stop, and only after the planned stop began")
	}
	early := 0
	for _, at := range ready {
		if at.Before(s.stopAsked) {
			early++
		}
	}
	count("starts_before_stop", early)
	count("starts_after_stop", len(ready)-early)
	if early != 1 || len(ready) != 2 {
		bad("the log has %d starts before the planned stop, and %d after it, and not 1 and 1", early, len(ready)-early)
	}
	known, unknown := map[string]int{}, map[string]int{}
	for _, l := range s.lines {
		text := strings.TrimSpace(l.Text)
		switch {
		case l.Word == starts || l.Word == cleanStop:
		case l.Word == "FATAL" && (startingUp.MatchString(text) || checkEnds.MatchString(text)) && slices.ContainsFunc(ready, func(at time.Time) bool {
			return !l.At.Before(at.Add(-startTime)) && !l.At.After(at.Add(logDelay))
		}):
			known["log_FATAL_in_a_start"]++
		case l.Word == "FATAL" && cronEnds.MatchString(text) && slices.ContainsFunc(ends, func(at time.Time) bool {
			return !l.At.Before(s.stopAsked) && !l.At.After(at.Add(logDelay))
		}):
			known["log_FATAL_in_the_stop"]++
		case l.Word == "WARNING" && outage(l.At) && (strings.HasPrefix(text, "[magic] WARNING MP311: ") || lateFile.MatchString(text)):
			known["log_WARNING_in_the_outage"]++
		default:
			unknown[l.Word]++
		}
	}
	for _, name := range []string{"log_FATAL_in_a_start", "log_FATAL_in_the_stop", "log_WARNING_in_the_outage"} {
		count(name, known[name])
	}
	for _, w := range words {
		if unknown[w] > 0 {
			bad("the log has %d lines with %s without a known reason. They are in %s", unknown[w], w, logFile)
		}
	}

	// Postgres also tells its start. The log alone could miss one.
	begun := map[string]bool{}
	for _, x := range s.samples {
		if v := x.Facts["postgres_started"]; v != "" {
			begun[v] = true
		}
	}
	if len(begun) != 1 {
		bad("the samples have %d start times of Postgres, and not 1", len(begun))
	}

	// The archive.
	longest, during, good := 0, 0, 0
	var last time.Time
	all := slices.Concat(s.looks, s.samples)
	slices.SortStableFunc(all, func(a, b Sample) int { return a.At.Compare(b.At) })
	for _, x := range all {
		n, err := strconv.Atoi(x.Facts["oldest_waiting_seconds"])
		if err != nil {
			continue
		}
		if good++; good > 1 && x.At.Sub(last) > blindLimit {
			bad("no look at the archive for %s", x.At.Sub(last).Round(time.Second))
		}
		last = x.At
		if outage(x.At) {
			during = max(during, n)
		} else {
			longest = max(longest, n)
		}
	}
	count("archive_looks", good)
	count("archive_longest_seconds", longest)
	count("archive_longest_seconds_in_the_outage", during)
	if good == 0 || all[len(all)-1].At.Sub(last) > blindLimit {
		bad("no look at the archive at the end")
	}
	if longest > archiveLimit {
		bad("a change file waited %d seconds outside of the planned outage, and the limit is %d", longest, archiveLimit)
	}

	// The growth.
	if !s.full {
		facts["growth"] = "not judged: only a load of 24 hours shows it"
	} else {
		for _, x := range []struct {
			fact, name string
			lag        time.Duration
			limit      float64
		}{{"memory_programs_bytes", "memory_growth_bytes", memoryLag, memoryLimit}, {"volume_files", "volume_files_growth", filesLag, filesLimit}} {
			n, ok := growth(s.samples, x.fact, x.lag)
			if !ok {
				bad("%s: the samples do not have enough values", x.fact)
				continue
			}
			facts[x.name] = strconv.FormatFloat(n, 'f', -1, 64)
			if n > x.limit {
				bad("%s grew by %.0f in %s until the end, and the limit is %.0f", x.fact, n, x.lag, x.limit)
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return facts, platform.Plain("THE SOAK IS NOT GOOD: " + strings.Join(problems, "; "))
	}
	return facts, nil
}

// growth compares the last hour with the hour that ended lag before the end. A median
// ignores a short peak.
func growth(samples []Sample, fact string, lag time.Duration) (n float64, ok bool) {
	if len(samples) == 0 {
		return 0, false
	}
	end := samples[len(samples)-1].At
	median := func(until time.Time) float64 {
		var hour []float64
		for _, x := range samples {
			if v, err := strconv.ParseFloat(x.Facts[fact], 64); err == nil && !x.At.After(until) && x.At.After(until.Add(-time.Hour)) {
				hour = append(hour, v)
			}
		}
		if len(hour) < hourValues {
			ok = false
			return 0
		}
		slices.Sort(hour)
		return (hour[(len(hour)-1)/2] + hour[len(hour)/2]) / 2
	}
	ok = true
	n = median(end) - median(end.Add(-lag))
	return n, ok
}
