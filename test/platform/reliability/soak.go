package reliability

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// The soak writes for hours. One command after the other writes a batch of orders, and
// beside it the run reads the events, and takes a sample. A lost answer costs one batch
// or one part of a sample, and never the run. Everything is on the disk directly.

const (
	ordersFile  = evidenceDir + "/orders.jsonl"
	samplesFile = evidenceDir + "/samples.jsonl"
	eventsFile  = evidenceDir + "/events.jsonl"
	archiveFile = evidenceDir + "/archive.jsonl"
	logFile     = evidenceDir + "/log.jsonl"
	// orderPause gives a little less than 5 orders each second.
	orderPause = 200 * time.Millisecond
)

// pace is the clock of the soak, and settle is for each track. Only tests have a different one.
type pace struct {
	minute time.Duration // of Config.Load
	batch  time.Duration // one command measured 299 seconds without a problem
	sample time.Duration
	event  time.Duration // limit for the real event, from the start of the load
	settle time.Duration // a log line can be late
}

var normalPace = pace{minute: time.Minute, batch: 2 * time.Minute, sample: 10 * time.Minute, event: time.Hour, settle: time.Minute}

// words are the texts that the run looks for in the log.
var words = []string{"WARNING", "ERROR", "FATAL", "PANIC", "REFUSED", "HINT", "MP201", "MP215"}

const (
	starts    = "MP201"
	cleanStop = "MP215"
	logLimit  = 1000 // the most lines of one answer
)

// Sample is one look at the database. The lines of the log are in a different file.
type Sample struct {
	At time.Time `json:"at"`
	// Status is the output of the command "status".
	Status []string `json:"status,omitempty"`
	// Facts has sizes in bytes, and the age of the oldest waiting change file.
	Facts map[string]string `json:"facts,omitempty"`
	// Lines counts the lines of the log since the last answer for the same word.
	Lines map[string]string `json:"log_lines,omitempty"`
	// Problems are the parts that have no answer.
	Problems []string `json:"problems,omitempty"`
}

// soaking is the state of one load.
type soaking struct {
	*Driver
	name, port string // S3
	counts     map[string]*count
	// soaked is what the end of the run judges.
	soaked
	// phase is the state of the real event, and known is the number of events before it.
	phase phase
	known int
}

type count struct {
	lines int
	more  bool // An answer was full, so the number is only a minimum.
	late  bool // The last look had no good answer, so newer lines are missing.
	until time.Time
}

func (c *count) String() string {
	switch {
	case c.until.IsZero():
		return "unknown"
	case c.more || c.late:
		return "at_least_" + strconv.Itoa(c.lines)
	}
	return strconv.Itoa(c.lines)
}

type phase int

const (
	before  phase = iota
	closed        // S3 is closed, or perhaps closed.
	opening       // changes_wait arrived.
	proven        // changes_arrive arrived.
	missed        // The limit came first, and S3 is open again.
)

func (d *Driver) soak(ctx context.Context) error {
	d.odd = &atomic.Int64{}
	s := &soaking{Driver: d, counts: map[string]*count{}, soaked: soaked{full: d.Book.Config.Load >= fullLoad}}
	for _, w := range words {
		s.counts[w] = &count{}
	}
	layout := scale.Layout{Version: scale.LayoutVersion, Seed: d.Book.Run, Chunks: 1}
	var endpoint, key, url string
	var id string
	facts := func(k, v string) map[string]string { return map[string]string{k: v} }
	identity := func() (err error) {
		return d.Until(ctx, d.Time.Ready, "identity of the database", func() (bool, error) {
			got, err := d.ask(ctx, database, "identity", identityScript)
			if err == nil && id != "" && got["system_id"] != id {
				return false, stop("this is a different database")
			}
			id = got["system_id"]
			return id != "", err
		})
	}
	return d.parts(
		part{"Create one zone without a pull zone", func() (_ map[string]string, err error) {
			endpoint, key, err = d.NewZone(ctx)
			s.name, s.port = address(endpoint)
			return facts("zone", d.Book.Zone.ID), err
		}},
		part{"Start the receiver of the webhook", func() (_ map[string]string, err error) {
			url, err = d.receive(ctx)
			return facts("app", d.Book.Hook.ID), err
		}},
		part{"Deploy one private app with backups and the webhook", func() (map[string]string, error) {
			err := d.deploy(ctx, endpoint, map[string]string{"SECRET_S3_SECRET_KEY": key, "SECRET_WEBHOOK_URL": url})
			if err == nil {
				err = identity()
			}
			if err == nil {
				err = d.status(ctx, "first backup", func(s string) (bool, error) { return lastBackup.MatchString(s) && calmFiles.MatchString(s), nil })
			}
			return map[string]string{"app": d.Book.App.ID, "volume": d.Book.App.Volume, "system_id": id}, err
		}},
		part{"The receiver gets the test of the webhook", func() (map[string]string, error) { return s.testWebhook(ctx) }},
		part{"Make the tables", func() (map[string]string, error) {
			text, err := scale.LoadScript(layout, 0, 1, 64)
			if err != nil {
				return nil, err
			}
			return nil, d.Until(ctx, d.Time.Ready, "tables", func() (bool, error) {
				_, err := s.sql(ctx, d.Time.Change, "tables", "set client_min_messages = error;\ndrop schema if exists magic_scale cascade;\n"+text)
				return true, err
			})
		}},
		part{"Write orders, and take samples", func() (map[string]string, error) { return s.load(ctx) }},
		part{"Compare all confirmed orders", func() (map[string]string, error) { return s.compare(ctx, layout) }},
		part{"Clean stop: no instance, and the same volume is free", func() (map[string]string, error) {
			s.stopAsked = time.Now().UTC()
			err := d.stopApp(ctx)
			if err == nil {
				s.wait(ctx, d.pace.settle)
				s.lines(ctx, cleanStop, time.Now())
			}
			return facts("log_"+cleanStop, s.counts[cleanStop].String()), err
		}},
		part{"Start the same app, and compare all confirmed orders again", func() (map[string]string, error) {
			err := d.startApp(ctx)
			os.RemoveAll(filepath.Join(d.dir, appDir)) // It has secrets, and nothing needs it now.
			if err == nil {
				err = identity()
			}
			if err != nil {
				return nil, err
			}
			return s.compare(ctx, layout)
		}},
		part{"Judge the log, the samples, and the webhook", func() (map[string]string, error) {
			unread := s.rest(ctx)
			facts, err := s.judge()
			if unread != nil {
				err = unread // The other problems can come from the missing lines.
			}
			for w, c := range s.counts {
				facts["log_"+w] = c.String()
			}
			d.strangeness(facts)
			facts["outage_began"], facts["stop_began"] = s.s3Closed.Format(time.RFC3339), s.stopAsked.Format(time.RFC3339)
			return facts, err
		}},
	)
}

// rest reads the last events and the rest of the log. Without them, nothing is proven.
func (s *soaking) rest(ctx context.Context) error {
	s.wait(ctx, s.pace.settle)
	until := time.Now()
	return s.Until(ctx, s.Time.Ready, "complete log and list of events", func() (bool, error) {
		if err := s.collect(ctx); err != nil {
			_, again := s.hooked(ctx) // The receiver can have a new pod.
			return false, errors.Join(err, again)
		}
		for _, w := range words {
			if _, err := s.lines(ctx, w, until); err != nil {
				return false, err
			}
			if s.counts[w].more {
				return false, stop("the log has too many lines with " + w)
			}
		}
		return true, nil
	})
}

// The writes ------------------------------------------------------------------

const (
	identityScript = query + `"select 'system_id=' || system_identifier from pg_control_system()"`
	archiveScript  = query + `"select 'waiting=' || count(*) from pg_ls_archive_statusdir() where name like '%.ready'" ` +
		`-c "select 'oldest_waiting_seconds=' || greatest(coalesce(extract(epoch from now() - min(modification)), 0), 0)::bigint from pg_ls_archive_statusdir() where name like '%.ready'"`
	sampleScript = archiveScript + ` ` +
		`-c "select 'database_bytes=' || sum(pg_database_size(oid)) from pg_database" ` +
		`-c "select 'postgres_started=' || extract(epoch from pg_postmaster_start_time())::bigint"; ` +
		`read -r used size < <(df -B1 --output=used,size /var/lib/postgresql | tail -n 1); echo volume_used_bytes=$used; echo volume_size_bytes=$size; ` +
		`echo volume_files=$(find /var/lib/postgresql -xdev -type f 2>/dev/null | wc -l); ` +
		`c=/sys/fs/cgroup; m=$c/memory.current; [ -r $m ] || m=$c/memory/memory.usage_in_bytes; echo memory_bytes=$(cat $m 2>/dev/null || echo unknown); ` +
		`[ -r $c/memory.stat ] || c=$c/memory; a=$(awk '$1 == "anon" || $1 == "total_rss" { print $2; exit }' $c/memory.stat 2>/dev/null || true); ` +
		// gVisor has no memory.stat, but its meminfo is only about the container.
		`[ -n "$a" ] || a=$(awk '$1 == "AnonPages:" { print $2 * 1024 }' /proc/meminfo); echo memory_programs_bytes=${a:-unknown}; ` +
		// The time of /proc/1 is the time of the first look in gVisor.
		`echo container_started=$(($(awk '$1 == "btime" { print $2 }' /proc/stat) + $(cut -d " " -f 22 /proc/1/stat) / $(getconf CLK_TCK)))`
)

// storedScript asks the backup tool of the image for all files in S3. The platform also
// has a size of the zone, but it was still 0 after one hour.
const storedScript = `gosu postgres pgbackrest --config=/run/magic-postgres/backup.conf --stanza=main --io-timeout=15 repo-ls --recurse --output=json | ` +
	`perl -MJSON::PP -e 'local $/; my ($n, $b) = (0, 0); for (values %{decode_json(<STDIN>)}) { next if $_->{type} ne "file"; $n++; $b += $_->{size} } print "s3_bytes=$b\ns3_files=$n\n"'`

// sql runs a script of the package scale. Base64 needs no quotes on the way, and without
// gzip the scripts are longer than maxCommand.
func (s *soaking) sql(ctx context.Context, limit time.Duration, label, text string) (string, error) {
	var small bytes.Buffer
	z := gzip.NewWriter(&small)
	_, err := z.Write([]byte(text))
	if err = errors.Join(err, z.Close()); err != nil {
		return "", fatal{Err: err}
	}
	return s.long(ctx, limit, database, label, "echo "+base64.StdEncoding.EncodeToString(small.Bytes())+" | base64 -d | gzip -d | psql -Xw -U postgres -d postgres -f - 2>/dev/null")
}

var confirmedLine = regexp.MustCompile(`(?m)^confirmed=([0-9]{1,18})\n`)

// batch writes the orders one time. Each complete line of the output is an answer of
// Postgres, also if the command failed later.
func (s *soaking) batch(ctx context.Context, first, last int64) map[int64]bool {
	out, err := s.sql(ctx, 2*s.pace.batch+s.Time.Call, fmt.Sprintf("orders %d to %d", first, last), scale.BatchScript(first, last, orderPause))
	if err != nil {
		s.Log("# " + err.Error())
	}
	good := map[int64]bool{}
	for _, m := range confirmedLine.FindAllStringSubmatch(out, -1) {
		if n, err := strconv.ParseInt(m[1], 10, 64); err == nil && n >= first && n <= last {
			good[n] = true
		}
	}
	return good
}

func (s *soaking) load(ctx context.Context) (facts map[string]string, err error) {
	record, err := scale.OpenBatches(filepath.Join(s.dir, ordersFile))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, record.Close()) }()
	count := max(int(s.pace.batch/orderPause), 1)
	began := time.Now()
	end, late := began.Add(time.Duration(s.Book.Config.Load)*s.pace.minute), began.Add(s.pace.event)
	next, answered := began, began
	batches, partly, all := 0, 0, 0
	for time.Now().Before(end) || s.phase != proven && time.Now().Before(late) {
		if err := ctx.Err(); err != nil {
			return nil, errors.Join(platform.Plain("the load did not end before the time limit or a stop"), err)
		}
		// Beside the batch, nothing may change the ledger.
		var confirmed int
		var broken, lost error
		var beside sync.WaitGroup
		beside.Go(func() {
			confirmed, broken = record.Write(count, func(first, last int64) map[int64]bool { return s.batch(ctx, first, last) })
		})
		lost = errors.Join(s.collect(ctx), s.look(ctx))
		if !time.Now().Before(next) {
			for !next.After(time.Now()) { // After a long pause, one sample is enough.
				next = next.Add(s.pace.sample)
			}
			lost = errors.Join(lost, s.sample(ctx))
		} else if time.Now().Before(late) {
			s.outageStep(ctx)
		} else if (s.phase == closed || s.phase == opening) && s.openS3(ctx) {
			s.phase = missed // S3 must not stay closed for the other hours.
		}
		beside.Wait()
		if broken != nil {
			return nil, broken
		}
		if f, ok := errors.AsType[fatal](lost); ok {
			return nil, f
		}
		batches++
		all += confirmed
		if confirmed > 0 {
			answered = time.Now()
		} else if time.Since(answered) > 3*s.Time.Ready {
			return nil, stop("the database confirmed no order for " + (3 * s.Time.Ready).String())
		}
		if confirmed < count { // The app can have a new pod.
			partly++
			if err := s.again(ctx, s.live(ctx)); err != nil {
				return nil, err
			}
		}
		if lost != nil {
			_, err := s.hooked(ctx)
			if err := s.again(ctx, err); err != nil {
				return nil, err
			}
		}
	}
	s.sample(ctx) // Its problems are in the file.
	facts = s.totals()
	maps.Copy(facts, map[string]string{"batches": strconv.Itoa(batches), "batches_not_complete": strconv.Itoa(partly), "orders_confirmed": strconv.Itoa(all)})
	if s.phase != proven {
		return facts, platform.Plain("the receiver did not get changes_wait and changes_arrive in " + s.pace.event.String())
	}
	return facts, nil
}

// again tells if the load can continue. An error that is not fatal costs only a pause.
func (s *soaking) again(ctx context.Context, err error) error {
	if f, ok := errors.AsType[fatal](err); ok {
		return f
	}
	if err != nil {
		s.Log("# " + err.Error())
		s.wait(ctx, s.Time.Poll)
	}
	return nil
}

func (d *Driver) wait(ctx context.Context, pause time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(pause):
	}
}

// compare reads all orders in the database, and compares them with the file.
func (s *soaking) compare(ctx context.Context, l scale.Layout) (map[string]string, error) {
	journal, err := scale.ReadJournal(filepath.Join(s.dir, ordersFile))
	if err != nil {
		return nil, err
	}
	text, err := scale.CheckScript(l)
	if err != nil {
		return nil, err
	}
	var scan scale.Scan
	if err := s.Until(ctx, s.Time.Ready, "complete list of the orders", func() (bool, error) {
		out, err := s.sql(ctx, s.Time.Change, "check of the orders", text)
		if err == nil {
			scan, err = scale.ParseScan(out)
		}
		return true, err
	}); err != nil {
		return nil, err
	}
	loss := scan.Orders(journal, time.Time{})
	if len(loss.Problems) > 0 {
		return nil, stop("ORDERS ARE LOST OR CHANGED: " + strings.Join(loss.Problems, "; "))
	}
	if loss.Confirmed == 0 {
		return nil, stop("the database confirmed no order")
	}
	return map[string]string{"orders_confirmed": strconv.Itoa(loss.Confirmed), "orders_unknown": strconv.Itoa(loss.Uncertain), "orders_missing": strconv.Itoa(loss.Missing)}, nil
}

// The webhook -----------------------------------------------------------------

// collect saves the new calls of the receiver. A second call with the same ID is a new line.
func (s *soaking) collect(ctx context.Context) error {
	list, err := s.received(ctx)
	if err != nil {
		return err
	}
	for _, e := range list {
		if slices.ContainsFunc(s.events, func(old Event) bool { return old.ID == e.ID && old.Received.Equal(e.Received) }) {
			continue
		}
		if err := s.append(eventsFile, e); err != nil {
			return err
		}
		s.events = append(s.events, e)
	}
	return nil
}

// arrived looks for an event after the first known ones.
func (s *soaking) arrived(known int, name, code string) bool {
	return slices.ContainsFunc(s.events[known:], func(e Event) bool { return e.Name == name && e.Code == code })
}

func (s *soaking) testWebhook(ctx context.Context) (map[string]string, error) {
	return map[string]string{"event": "webhook_test"}, s.Until(ctx, s.Time.Ready, "test of the webhook", func() (bool, error) {
		if err := s.collect(ctx); err != nil {
			return false, err
		}
		known := len(s.events)
		s.tests++
		if _, err := s.inside(ctx, database, "test webhook", "magic-postgres test webhook"); err != nil {
			return false, err
		}
		err := s.collect(ctx)
		return err == nil && s.arrived(known, "webhook_test", "MP701"), err
	})
}

// outageStep does the next part of the real event. After a lost answer, the next call
// does the same part again.
func (s *soaking) outageStep(ctx context.Context) {
	report := func(err error) {
		if err != nil {
			s.Log("# " + err.Error())
		}
	}
	if s.phase == closed && s.arrived(s.known, "changes_wait", "MP311") {
		s.phase = opening
	}
	if s.phase == opening && s.arrived(s.known, "changes_arrive", "MP312") {
		s.phase = proven
		return
	}
	switch s.phase {
	case before:
		s.phase, s.known = closed, len(s.events)
		fallthrough
	case closed:
		got, err := s.ask(ctx, database, "reach S3", reachScript(s.name, s.port))
		if report(err); err != nil || got["s3"] == "closed" {
			return
		}
		if s.s3Closed.IsZero() {
			s.s3Closed = time.Now().UTC()
		}
		// A restart of the container opens S3 again, so this can happen two times.
		if _, err := s.ask(ctx, database, "close S3", closeScript(s.name)); err != nil {
			report(err)
			return
		}
		_, err = s.ask(ctx, database, "end the change file", walScript)
		report(err)
	case opening:
		s.openS3(ctx)
	}
}

func (s *soaking) openS3(ctx context.Context) bool {
	_, err := s.ask(ctx, database, "open S3", openScript)
	if err != nil {
		s.Log("# " + err.Error())
	}
	return err == nil
}

// The samples -----------------------------------------------------------------

// look saves the state of the archive, more often than a sample. Only a broken disk is an
// error.
func (s *soaking) look(ctx context.Context) error {
	x := Sample{At: time.Now().UTC()}
	got, err := s.ask(ctx, database, "archive", archiveScript)
	if err != nil {
		s.Log("# " + err.Error())
		x.Problems = []string{err.Error()}
	}
	x.Facts = got
	s.looks = append(s.looks, x)
	return s.append(archiveFile, x)
}

// sample saves what it can read. Only a broken disk is an error.
func (s *soaking) sample(ctx context.Context) error {
	x := Sample{At: time.Now().UTC(), Facts: map[string]string{}, Lines: map[string]string{}}
	problem := func(err error) bool {
		if err != nil {
			x.Problems = append(x.Problems, err.Error())
		}
		return err != nil
	}
	out, err := s.inside(ctx, database, "status", statusScript)
	if !problem(err) {
		for line := range strings.Lines(out) {
			x.Status = append(x.Status, strings.Join(strings.Fields(line), " "))
		}
	}
	got, err := s.ask(ctx, database, "sample", sampleScript)
	problem(err)
	maps.Copy(x.Facts, got)
	got, err = s.ask(ctx, database, "size of S3", storedScript)
	problem(err)
	maps.Copy(x.Facts, got)
	for _, w := range words {
		n, err := s.lines(ctx, w, x.At.Add(-s.pace.settle))
		if f, ok := errors.AsType[fatal](err); ok {
			return f
		}
		if !problem(err) {
			x.Lines[w] = n
		}
	}
	s.samples = append(s.samples, x)
	return s.append(samplesFile, x)
}

var logPath = regexp.MustCompile(`^/mc/apps/[A-Za-z0-9_-]+/logs\?search=[A-Za-z0-9]+&limit=1000&from=[0-9TZ:.-]+&to=[0-9TZ:.-]+\z`)

const logTime = "2006-01-02T15:04:05.000Z"

// lines saves and counts the lines of the log with the word until this moment. The next
// call for the word begins there. After an error, it begins at the old place.
func (s *soaking) lines(ctx context.Context, word string, until time.Time) (string, error) {
	c := s.counts[word]
	from := c.until
	if from.IsZero() {
		from = s.Book.Began
	}
	from, until = from.UTC().Truncate(time.Millisecond), until.UTC().Truncate(time.Millisecond)
	if !from.Before(until) {
		return "0", nil
	}
	args := []string{"api", "GET", fmt.Sprintf("/mc/apps/%s/logs?search=%s&limit=%d&from=%s&to=%s", s.Book.App.ID, word, logLimit, from.Format(logTime), until.Format(logTime)),
		"--profile", s.Book.Config.Profile, "--output", "json"}
	c.late = true
	reply, err := s.Call(ctx, emptyDir, s.Time.Call, args, strings.Join(args, " "))
	if err != nil {
		return "", err
	}
	list, full, err := findLines(reply.Out, word, from, until)
	if err != nil || reply.Code != 0 {
		return "", platform.Plain("log " + word + ": the answer does not have the known form")
	}
	n := len(list)
	for _, l := range list {
		if strings.HasPrefix(word, "MP") {
			l.Text = "" // Nobody needs it.
		}
		if err := s.append(logFile, l); err != nil {
			return "", err
		}
		s.soaked.lines = append(s.soaked.lines, l)
	}
	c.lines, c.more, c.late, c.until = c.lines+n, c.more || full, false, until
	return (&count{lines: n, more: full, until: until}).String(), nil
}

// has tells if a line counts for the word. The image writes each message as text and as
// JSON, and only the text counts. A code counts only in its own message, because other
// messages also name MP201.
func has(line, word string) bool {
	if strings.HasPrefix(word, "MP") {
		word = " " + word + ": "
	}
	return strings.Contains(line, word) && !strings.HasPrefix(line, "[magic] {")
}

// findLines knows two forms of "message": the object is from a real answer, and the text
// from the description of the API. The time in the object can be some seconds before
// "timestamp", and from and to are about "timestamp".
func findLines(answer []byte, word string, from, until time.Time) (list []Line, full bool, err error) {
	unknown := platform.Plain("the log does not have the known form")
	var page struct {
		Items *[]struct {
			Message   jsontext.Value `json:"message"`
			Timestamp time.Time      `json:"timestamp"`
		} `json:"items"`
	}
	if json.Unmarshal(answer, &page) != nil || page.Items == nil {
		return nil, false, unknown
	}
	for _, x := range *page.Items {
		var real struct {
			Log string `json:"log"`
		}
		text := &real.Log
		if x.Message.Kind() == '"' {
			err = json.Unmarshal(x.Message, text)
		} else {
			err = json.Unmarshal(x.Message, &real)
		}
		if err != nil || *text == "" || x.Timestamp.IsZero() {
			return nil, false, unknown
		}
		if x.Timestamp.Before(from) || !x.Timestamp.Before(until) {
			continue
		}
		for line := range strings.Lines(*text) {
			if has(line, word) {
				list = append(list, Line{x.Timestamp.UTC(), word, strings.TrimSpace(line)})
			}
		}
	}
	return list, len(*page.Items) >= logLimit, nil
}

// totals is the short form of all samples for the summary.
func (s *soaking) totals() map[string]string {
	incomplete, waited := 0, 0
	first, last := map[string]string{}, map[string]string{}
	for _, x := range s.samples {
		if len(x.Problems) > 0 {
			incomplete++
		}
		if n, err := strconv.Atoi(x.Facts["oldest_waiting_seconds"]); err == nil {
			waited = max(waited, n)
		}
		for k, v := range x.Facts {
			if first[k] == "" {
				first[k] = v
			}
			last[k] = v
		}
	}
	facts := map[string]string{"samples": strconv.Itoa(len(s.samples)), "samples_not_complete": strconv.Itoa(incomplete),
		"longest_oldest_waiting_seconds": strconv.Itoa(waited), "events": strconv.Itoa(len(s.events))}
	for _, k := range []string{"volume_used_bytes", "database_bytes", "memory_bytes", "memory_programs_bytes", "s3_bytes", "container_started", "postgres_started"} {
		if first[k] != "" {
			facts["first_"+k], facts["last_"+k] = first[k], last[k]
		}
	}
	for w, c := range s.counts {
		facts["log_"+w] = c.String()
	}
	return facts
}

// append adds one line to a file of the evidence.
func (s *soaking) append(name string, v any) error {
	text, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return fatal{Err: err}
	}
	if s.Leaks(string(text)) {
		return stop("a secret must not be in the evidence")
	}
	f, err := os.OpenFile(filepath.Join(s.dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fatal{Err: err}
	}
	_, err = f.Write(append(text, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return fatal{Err: err}
	}
	return nil
}
