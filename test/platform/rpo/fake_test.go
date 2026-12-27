package rpo

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// world is a complete run in memory, with its own clock. A test changes one part
// before Check reads the files.
type world struct {
	spec     Spec
	evidence Evidence
	// orders are the lines of the journal. shipped is the last upload before the
	// crash: the copy has each order that was confirmed until then.
	orders      []scale.Order
	lost        time.Time
	shipped     time.Time
	missing     map[int64]bool // more orders that the copy does not have
	extra       []int64        // orders that nobody sent
	wrong       string
	copyLine    string // the server in the check of the copy
	copyChunk   string
	recovery    map[string]string
	manifestRun string
	zero        time.Time
}

const (
	fakeSystem = "7500000000000000001"
	fakeFile   = "000000010000000000000042"
	fakeChunk  = "chunk=0 17000:1 300:2 16500:3\n"
)

func (w *world) at(seconds float64) time.Time {
	return w.zero.Add(time.Duration(seconds * float64(time.Second)))
}

// newWorld has a writer with one order each second, an upload each 30 seconds, and
// a crash after 131 seconds.
func newWorld(class Class) *world {
	w := &world{zero: time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second), missing: map[int64]bool{}, wrong: "0 0",
		copyLine: "2|" + fakeSystem + "|19.0", copyChunk: fakeChunk, manifestRun: "0123abcd"}
	w.spec = Spec{Run: "0123abcd", Class: class, Profile: "default", Registry: "42", Region: platform.Regions[0].Apps,
		Image:   platform.PublicRepository + ":test@sha256:" + strings.Repeat("a", 64),
		Minutes: 45, Cleanup: 60, Allowance: 2}
	for n := int64(1); n <= 135; n++ {
		o := scale.Order{N: n, Sent: w.at(float64(n))}
		// Two orders have no answer, and Postgres does not answer after the crash.
		if n != 40 && n != 41 && n < 131 {
			o.Confirmed = o.Sent.Add(300 * time.Millisecond)
		}
		w.orders = append(w.orders, o)
	}
	w.shipped, w.lost = w.at(120), w.at(132)

	app := func(name, id string, created, live float64, absent ...float64) App {
		a := App{Created: w.at(created), Live: platform.Live{Target: w.spec.target(name, id, "pod-"+id, "vol-"+id), At: w.at(live)}}
		for _, s := range absent {
			a.Absent = append(a.Absent, w.at(s))
		}
		return a
	}
	look := Look{At: w.at(133), Cluster: "in_production", SystemID: fakeSystem, Checkpoint: "0/2A000028", S3Last: fakeFile, Boot: "100.101", Supervisor: "T"}
	last := look
	last.At = w.at(140)
	w.evidence = Evidence{Began: w.at(-300), Ended: w.at(900), Backup: w.at(20), Delay: 0.2,
		Zone:      Zone{ID: "77", Name: w.spec.ZoneName(), Created: w.at(-290), Absent: []time.Time{w.at(700), w.at(710), w.at(720)}},
		Source:    app(w.spec.SourceName(), "src", -280, -200, 150, 160, 170),
		Copy:      app(w.spec.CopyName(), "cpy", 171, 180, 500, 510, 520),
		Interrupt: Interrupt{Method: Freeze, Asked: w.at(130.6), Answered: w.at(131.6), After: look, Last: last},
		Recovery:  Recovery{Mode: Manual, Began: w.at(200), Ready: w.at(300)}}
	recovered := "local-stand-in"
	if class == Platform {
		recovered = "manual-remote-storage"
	}
	w.recovery = map[string]string{"result": "pass", "class": recovered, "automatic_failover": "not-tested", "source_stopped": "stated-by-operator", "mode": "latest",
		"system_id": fakeSystem, "last_file": fakeFile, "key_upload": "denied", "backups_unchanged": "yes", "clean_stop": "yes", "checksums": "good"}
	return w
}

// check returns the output of scale.CheckScript.
func (w *world) check(began, ended float64, server, chunk, orders, wrong string) string {
	form := "2006-01-02T15:04:05.000Z"
	return "began=" + w.at(began).Format(form) + "\nserver=" + server + "\nusage=42000000 41000000 0\n" + chunk +
		"outside=0\nindexes=7 0\norders=" + orders + "\nwrong=" + wrong + "\nended=" + w.at(ended).Format(form) + "\ncomplete=yes\n"
}

// save writes the files of the run, like a runner does.
func (w *world) save(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	object := func(name string, v any) {
		t.Helper()
		text, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		write(name, string(text))
	}
	object(SpecFile, w.spec)
	object(EvidenceFile, w.evidence)

	var journal strings.Builder
	line := func(kind any, n int64, at time.Time) {
		number := ""
		if n > 0 {
			number = fmt.Sprintf(`"n":%d,`, n)
		}
		fmt.Fprintf(&journal, `{"type":"%v",%s"at":"%s"}`+"\n", kind, number, at.Format(time.RFC3339Nano))
	}
	var found []string
	for _, o := range w.orders {
		line(scale.Intent, o.N, o.Sent)
		if !o.Confirmed.IsZero() {
			line(scale.Confirmed, o.N, o.Confirmed)
		} else if o.N != 41 { // A crash of the runner leaves no second line.
			line(scale.Unknown, o.N, o.Sent)
		}
		// Order 40 is in the database, although nobody got the answer.
		if (o.N == 40 || !o.Confirmed.IsZero() && !o.Confirmed.After(w.shipped)) && !w.missing[o.N] {
			found = append(found, fmt.Sprint(o.N))
		}
	}
	if !w.lost.IsZero() {
		line(scale.VolumeLost, 0, w.lost)
	}
	write(JournalFile, journal.String())
	for _, n := range w.extra {
		found = append(found, fmt.Sprint(n))
	}

	layout := scale.Layout{Version: scale.LayoutVersion, Seed: "magic", Chunks: 1}
	load, err := scale.ParseScan("began=2026-12-25T10:00:00.000Z\nserver=1|" + fakeSystem + "|19.0\nusage=42000000 41000000 0\n" + fakeChunk + "ended=2026-12-25T10:00:09.000Z\ncomplete=yes\n")
	if err != nil {
		t.Fatal(err)
	}
	m, err := load.Manifest(w.manifestRun, layout)
	if err != nil {
		t.Fatal(err)
	}
	object(ManifestFile, m)
	write(SourceFile, w.check(-100, -90, "1|"+fakeSystem+"|19.0", fakeChunk, "", "0 0"))
	write(CopyFile, w.check(310, 320, w.copyLine, w.copyChunk, strings.Join(found, " "), w.wrong))
	var recovery strings.Builder
	for name, value := range w.recovery {
		recovery.WriteString(name + "=" + value + "\n")
	}
	write(RecoveryFile, recovery.String())
	return dir
}
