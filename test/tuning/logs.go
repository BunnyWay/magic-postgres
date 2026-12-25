package tuning

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"
	"time"
)

// Hints counts the messages of Postgres about frequent checkpoints. It has only
// numbers, because a log can contain passwords.
type Hints struct {
	// Matches are the texts that contain "max_wal_size".
	Matches int `json:"matches"`
	// Hints are the matches that are the hint of Postgres.
	Hints int `json:"hints"`
	// Limit is the limit of the request. Capped means that more can exist.
	Limit  int  `json:"limit,omitempty"`
	Capped bool `json:"capped"`
	// Seconds is the time from the first to the last hint. PerMinute uses it.
	// Both are zero if fewer than two hints have a time.
	Seconds   float64 `json:"seconds"`
	PerMinute float64 `json:"per_minute"`
}

const (
	hint      = `Consider increasing the configuration parameter "max_wal_size"`
	parameter = "max_wal_size"
	// largestLog is far above an answer with 20 lines.
	largestLog = 64 << 20
)

// stamp is the start of a log line of Postgres, with the default prefix.
var stamp = regexp.MustCompile(`\b(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d(?:\.\d+)?) UTC\b`)

// errLog never has a part of the input.
var errLog = errors.New("the answer is not JSON, is empty, or is too large. Nothing of it is shown, because it can contain passwords")

// CountAnswer counts in the JSON answer of the platform. It looks at all texts
// in it, because nobody recorded the form of the answer.
func CountAnswer(r io.Reader, limit int) (Hints, error) {
	text, err := io.ReadAll(io.LimitReader(r, largestLog+1))
	if err != nil || len(text) > largestLog {
		return Hints{}, errLog
	}
	var answer any
	decoder := json.NewDecoder(bytes.NewReader(text))
	if decoder.Decode(&answer) != nil || decoder.Decode(new(any)) != io.EOF {
		return Hints{}, errLog
	}
	// A single value, such as null, is not an answer with log lines.
	switch answer.(type) {
	case []any, map[string]any:
	default:
		return Hints{}, errLog
	}
	h := countLines(texts(answer, nil))
	h.Limit, h.Capped = limit, limit > 0 && h.Matches >= limit
	return h, nil
}

// texts collects all lines of all texts, but no names of fields.
func texts(value any, lines []string) []string {
	switch v := value.(type) {
	case string:
		return append(lines, strings.Split(v, "\n")...)
	case []any:
		for _, x := range v {
			lines = texts(x, lines)
		}
	case map[string]any:
		for _, x := range v {
			lines = texts(x, lines)
		}
	}
	return lines
}

func countLines(lines []string) (h Hints) {
	var first, last time.Time
	timed := 0
	for _, line := range lines {
		if !strings.Contains(line, parameter) {
			continue
		}
		h.Matches++
		if !strings.Contains(line, hint) {
			continue
		}
		h.Hints++
		found := stamp.FindStringSubmatch(line)
		if found == nil {
			continue
		}
		at, err := time.Parse("2006-01-02 15:04:05.999999", found[1])
		if err != nil {
			continue
		}
		if timed++; timed == 1 || at.Before(first) {
			first = at
		}
		if at.After(last) {
			last = at
		}
	}
	if span := last.Sub(first).Seconds(); timed > 1 && span > 0 {
		h.Seconds, h.PerMinute = span, float64(timed-1)/span*60
	}
	return h
}
