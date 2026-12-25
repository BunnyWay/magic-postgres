package restore

import (
	"bytes"
	"regexp"
	"time"
)

// maxLine limits the memory for the log. No line that matters is longer.
const maxLine = 4096

// postgresTime is how Postgres writes a moment in UTC.
const postgresTime = "2006-01-02 15:04:05.999999-07"

// The texts are those of Postgres 19, with the prefix and the language from
// ReplayOptions. If a text changes, there is no evidence, so the restore
// refuses.
var (
	filePattern = regexp.MustCompile(`^\S+ \S+ UTC \[\d+\] LOG:  restored log file "([0-9A-F]{24})" from archive$`)
	stopPattern = regexp.MustCompile(`^\S+ \S+ UTC \[\d+\] LOG:  recovery stopping before (?:commit|abort) of transaction \d+, time (\S+ \S+)$`)
	// The replay process writes these during a good replay.
	quietPattern  = regexp.MustCompile(`^(starting (backup|archive|point-in-time) recovery|completed backup recovery|redo starts at |redo in progress|consistent recovery state reached|entering standby mode|recovery restart point|restored log file )`)
	redoPattern   = regexp.MustCompile(`^redo done at [0-9A-F]+/[0-9A-F]+ `)
	prefixPattern = regexp.MustCompile(`^\S+ \S+ UTC (\[\d+\]) ([A-Z0-9]+):  (.*)$`)
	missedPattern = regexp.MustCompile(`^\S+ \S+ UTC \[\d+\] FATAL:  recovery ended before configured recovery target was reached$`)
	// The checkpoint after the replay is complete now.
	readyPattern    = regexp.MustCompile(`^\S+ \S+ UTC \[\d+\] LOG:  database system is ready to accept connections$`)
	completePattern = regexp.MustCompile(`^\S+ \S+ UTC \[\d+\] LOG:  archive recovery complete$`)
)

// ReplayLog reads the log of Postgres during a replay. Connect it to both
// outputs, and read Evidence after Postgres ended.
type ReplayLog struct {
	// OnFile receives the name of each change file. It is optional.
	OnFile func(name string)

	// onEnd runs one time, when Postgres accepts connections. It is not a proof.
	onEnd func()
	ready bool

	evidence Evidence
	// missed means that the changes ended before the moment.
	missed bool
	// reader is the process that receives the change files. quiet means that it
	// reported nothing unknown after the last one.
	reader string
	quiet  bool
	rest   []byte
	// long means that the current line is too long. The log ignores all of it.
	long bool
}

// Evidence returns the part of the evidence that is in the log.
func (l *ReplayLog) Evidence() Evidence { return l.evidence }

// Write takes a part of the log. It never fails, so the log cannot stop
// Postgres.
func (l *ReplayLog) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		part, after, end := bytes.Cut(p, []byte("\n"))
		p = after
		if l.long = l.long || len(l.rest)+len(part) > maxLine; !l.long {
			l.rest = append(l.rest, part...)
		}
		if end {
			if !l.long {
				l.line(l.rest)
			}
			l.rest, l.long = l.rest[:0], false
		}
	}
	return n, nil
}

func (l *ReplayLog) line(text []byte) {
	l.order(text)
	if m := filePattern.FindSubmatch(text); m != nil {
		name := string(m[1])
		// At the end, Postgres can read an older file again.
		if later(name, l.evidence.LastFile) {
			l.evidence.LastFile = name
		}
		if l.OnFile != nil {
			l.OnFile(name)
		}
	}
	if m := stopPattern.FindSubmatch(text); m != nil {
		if at, err := time.Parse(postgresTime, string(m[1])); err == nil {
			l.evidence.StoppedBefore = at
		}
	}
	if missedPattern.Match(text) {
		l.missed = true
	}
	if completePattern.Match(text) {
		l.evidence.Complete = true
	}
	if readyPattern.Match(text) && !l.ready {
		l.ready = true
		if l.onEnd != nil {
			l.onEnd()
		}
	}
}

// order finds a line between the last change file and the end of the replay.
func (l *ReplayLog) order(text []byte) {
	m := prefixPattern.FindSubmatch(text)
	switch {
	case m == nil:
	case filePattern.Match(text):
		l.reader, l.quiet = string(m[1]), true
	case string(m[1]) != l.reader:
	case redoPattern.Match(m[3]):
		l.evidence.ReadAll = l.quiet
		l.reader = ""
	case !quietPattern.Match(m[3]):
		l.quiet = false
	}
}

// later compares the positions first, and then the timelines.
func later(a, b string) bool {
	return b == "" || a[8:] > b[8:] || a[8:] == b[8:] && a[:8] > b[:8]
}
