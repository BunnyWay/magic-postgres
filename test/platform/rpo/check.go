package rpo

import (
	nano "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

// The files of one run. The folder is on the computer of the runner, and never on a
// volume of the run.
const (
	SpecFile     = "spec.json"
	EvidenceFile = "evidence.json"
	// JournalFile is from the writer of the package scale.
	JournalFile = "journal.jsonl"
	// ManifestFile has the sums of the data from scale.LoadScript.
	ManifestFile = "manifest.json"
	// SourceFile and CopyFile are outputs of scale.CheckScript.
	SourceFile = "source.txt"
	CopyFile   = "copy.txt"
	// RecoveryFile is the evidence of test/manualrestore/recover.sh.
	RecoveryFile = "recovery.txt"

	maxFile = 4 << 20
)

// Evidence has the facts that the other files do not have. All times are from the
// clock of the runner, except Backup.
type Evidence struct {
	Began  time.Time `json:"began_at"`
	Ended  time.Time `json:"ended_at"`
	Zone   Zone      `json:"zone"`
	Source App       `json:"source"`
	Copy   App       `json:"copy"`
	// Backup is the end of the last backup before the crash.
	Backup time.Time `json:"backup_ended_at"`
	// Delay is how much longer the slowest answer of the writer was on its way than the
	// fastest one. An answer that arrives late makes the loss look smaller.
	Delay     float64   `json:"answer_delay_seconds"`
	Interrupt Interrupt `json:"interrupt"`
	Recovery  Recovery  `json:"recovery"`
}

// App is one app of the run, from its creation to the proof of its removal.
type App struct {
	Created time.Time     `json:"created_at"`
	Live    platform.Live `json:"live"`
	// Absent has the time of each successful platform.Live.Absent.
	Absent []time.Time `json:"absent_at"`
}

// Zone is the storage zone of the run.
type Zone struct {
	ID      string      `json:"id"`
	Name    string      `json:"name"`
	Created time.Time   `json:"created_at"`
	Absent  []time.Time `json:"absent_at"`
}

// Interrupt is the end of the source.
type Interrupt struct {
	Method string `json:"method"`
	// Asked is before the command, and Answered is after its answer.
	Asked    time.Time `json:"asked_at"`
	Answered time.Time `json:"answered_at"`
	// After is the first look, and Last is directly before the removal of the source.
	After Look `json:"after"`
	Last  Look `json:"last"`
}

// Recovery is the restore into the copy. Only a person or a runner starts it.
type Recovery struct {
	// Mode must be Manual. The image has no automatic takeover.
	Mode  string    `json:"mode"`
	Began time.Time `json:"began_at"`
	Ready time.Time `json:"ready_at"`
}

// Manual is a controlled recovery after the proven end of the source.
const Manual = "manual"

// The results. Evidence from this computer never gets Pass.
const (
	Pass    = "pass"
	Fail    = "fail"
	Blocked = "blocked"
)

// Verdict is the result of Check.
type Verdict struct {
	// Result is Pass, Fail, Blocked, or the class of a run that is no evidence for
	// the platform.
	Result   string   `json:"result"`
	Class    Class    `json:"class"`
	Problems []string `json:"problems"`
	Blockers []string `json:"blockers"`
	// Loss is the measurement, also if it is not enough. Loss.Uncertain counts the
	// orders without an answer: they are never a loss and never a success.
	Loss *scale.Loss `json:"loss"`
	// Failover is always the same, because a manual recovery proves nothing about it.
	Failover string `json:"automatic_failover"`
	Fencing  string `json:"fencing"`
}

// Text returns the verdict for a person. Its durations are nanoseconds.
func (v Verdict) Text() ([]byte, error) {
	return json.Marshal(v, jsontext.WithIndent("  "), nano.FormatDurationAsNano(true))
}

// Check reads the folder of a run. A file that is missing or damaged is an error.
func Check(dir string) (Verdict, error) {
	var s Spec
	var e Evidence
	if err := errors.Join(readJSON(dir, SpecFile, &s), readJSON(dir, EvidenceFile, &e)); err != nil {
		return Verdict{}, err
	}
	path := filepath.Join(dir, JournalFile)
	if _, err := os.Stat(path); err != nil {
		return Verdict{}, err // ReadJournal accepts a missing file.
	}
	r := record{spec: s, Evidence: e}
	var err error
	if r.journal, err = scale.ReadJournal(path); err != nil {
		return Verdict{}, err
	}
	if r.manifest, err = scale.ReadManifest(filepath.Join(dir, ManifestFile)); err != nil {
		return Verdict{}, err
	}
	for name, into := range map[string]*scale.Scan{SourceFile: &r.source, CopyFile: &r.copy} {
		text, err := read(dir, name)
		if err == nil {
			*into, err = scale.ParseScan(string(text))
		}
		if err != nil {
			return Verdict{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	text, err := read(dir, RecoveryFile)
	if err == nil {
		r.recovered, err = fields(string(text), func(name, _ string) bool { return name != "" })
	}
	if err != nil {
		return Verdict{}, fmt.Errorf("%s: %w", RecoveryFile, err)
	}
	return r.judge(), nil
}

func read(dir, name string) ([]byte, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	text, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err == nil && len(text) > maxFile {
		err = errors.New("too large")
	}
	return text, err
}

func readJSON(dir, name string, into any) error {
	text, err := read(dir, name)
	if err == nil && json.Unmarshal(text, into, json.RejectUnknownMembers(true)) != nil {
		err = errors.New(name + " does not have the known form")
	}
	return err
}

// record is everything that a run left.
type record struct {
	Evidence
	spec         Spec
	journal      scale.Journal
	manifest     scale.Manifest
	source, copy scale.Scan
	recovered    map[string]string

	problems []string
}

func (r *record) need(ok bool, format string, args ...any) {
	if !ok {
		r.problems = append(r.problems, fmt.Sprintf(format, args...))
	}
}

func (r *record) judge() Verdict {
	r.problems = r.spec.Check()
	r.identities()
	r.order()
	r.crash()
	r.restored()
	r.orders()
	loss := r.copy.Orders(r.journal, r.Backup)
	r.problems = append(r.problems, loss.Gate()...)
	delay := time.Duration(r.Delay * float64(time.Second))
	r.need(delay > 0, "the delay of the answers is unknown")
	r.need(loss.Window > writer.MaxLoss || loss.Window+delay <= writer.MaxLoss, "the loss with the delay of the answers is %v, and the limit is %v", loss.Window+delay, writer.MaxLoss)

	v := Verdict{Result: string(r.spec.Class), Class: r.spec.Class, Problems: r.problems, Loss: &loss, Failover: "not-tested", Fencing: "not-claimed"}
	if v.Class == Platform {
		v.Result, v.Blockers = Pass, Blockers
		if len(Blockers) > 0 {
			v.Result = Blocked
		}
	}
	if len(v.Problems) > 0 {
		v.Result = Fail
	}
	return v
}

// identities compares the resources with the names of the run.
func (r *record) identities() {
	for _, x := range []struct {
		name string
		app  App
	}{{r.spec.SourceName(), r.Source}, {r.spec.CopyName(), r.Copy}} {
		l := x.app.Live
		if err := l.Check(r.Ended); err != nil {
			r.need(false, "%s: %v", x.name, err)
			continue
		}
		want := r.spec.target(x.name, l.App, l.Pod, l.Volume.ID)
		r.need(len(l.Containers) == 1 && l.Containers[0] == want.Containers[0] && l.Name == want.Name && l.Profile == want.Profile &&
			l.Region == want.Region && l.Volume == want.Volume, "%s: the live app is not the planned one", x.name)
	}
	a, b := r.Source.Live, r.Copy.Live
	r.need(a.App != b.App && a.Volume.ID != b.Volume.ID && a.Pod != b.Pod, "the copy must have its own app, pod, and volume")
	r.need(number.MatchString(r.Zone.ID) && r.Zone.Name == r.spec.ZoneName(), "the zone is not the planned one")
}

type moment struct {
	name string
	at   time.Time
}

// order checks the times. The source must be gone before the recovery starts, so
// two databases never accept writes at the same time.
func (r *record) order() {
	last := func(name string, list []time.Time) moment {
		r.need(len(list) >= looks, "%s: %d looks must prove that it is gone, and not %d", name, looks, len(list))
		for i, at := range list {
			r.need(i == 0 || at.After(list[i-1]), "%s: the looks do not have different times", name)
		}
		if len(list) == 0 {
			return moment{name + " is gone", time.Time{}}
		}
		return moment{name + " is gone", list[len(list)-1]}
	}
	first := func(name string, list []time.Time) moment {
		if len(list) == 0 {
			return moment{"first look for " + name, time.Time{}}
		}
		return moment{"first look for " + name, list[0]}
	}
	chain := func(tolerance time.Duration, list ...moment) {
		for i, m := range list {
			r.need(!m.at.IsZero(), "no time: %s", m.name)
			if i > 0 && !m.at.IsZero() && !list[i-1].at.IsZero() {
				r.need(!m.at.Add(tolerance).Before(list[i-1].at), "wrong order: %s is before %s", m.name, list[i-1].name)
			}
		}
	}
	asked, live := moment{"crash", r.Interrupt.Asked}, moment{"live source", r.Source.Live.At}
	ready, copyLook := moment{"copy is ready", r.Recovery.Ready}, first("copy", r.Copy.Absent)
	chain(0, moment{"begin", r.Began}, moment{"creation of the zone", r.Zone.Created}, moment{"creation of the source", r.Source.Created}, live, asked,
		moment{"answer of the crash", r.Interrupt.Answered}, moment{"first look after the crash", r.Interrupt.After.At},
		moment{"last look at the source", r.Interrupt.Last.At}, first("source", r.Source.Absent), last("source", r.Source.Absent),
		moment{"begin of the recovery", r.Recovery.Began}, ready, copyLook, last("copy", r.Copy.Absent),
		first("zone", r.Zone.Absent), last("zone", r.Zone.Absent), moment{"end", r.Ended})
	chain(0, moment{"creation of the source", r.Source.Created}, moment{"creation of the copy", r.Copy.Created}, moment{"live copy", r.Copy.Live.At},
		moment{"begin of the recovery", r.Recovery.Began})
	// These times are from the clocks of the containers.
	chain(skew, live, moment{"end of the backup", r.Backup}, asked)
	chain(skew, live, moment{"check of the source", r.source.Began}, moment{"end of the check of the source", r.source.Ended}, asked)
	chain(skew, ready, moment{"check of the copy", r.copy.Began}, moment{"end of the check of the copy", r.copy.Ended}, copyLook)

	work, all := time.Duration(r.spec.Minutes)*time.Minute, time.Duration(r.spec.Minutes+r.spec.Cleanup)*time.Minute
	r.need(r.copy.Ended.Sub(r.Began) <= work, "the test took more than %v", work)
	r.need(r.Ended.Sub(r.Began) <= all, "the test and its cleanup took more than %v", all)
}

// crash proves an abrupt end that lasted until the removal of the source.
func (r *record) crash() {
	i := r.Interrupt
	if i.Method != Freeze {
		reason := refused[i.Method]
		if reason == "" {
			reason = "it is unknown"
		}
		r.need(false, "the end of the source does not count: %s", reason)
	}
	for _, x := range []struct {
		name string
		look Look
	}{{"first look", i.After}, {"last look", i.Last}} {
		for _, p := range x.look.Crashed() {
			r.need(false, "%s: %s", x.name, p)
		}
		r.need(lookForms["s3_last"].MatchString(x.look.S3Last), "%s: the newest change file in S3 is unknown", x.name)
	}
	r.need(i.After.Same(i.Last), "the source or S3 changed after the crash")
	r.need(i.After.SystemID == r.manifest.Server.SystemID, "the crash was in a different database")
}

// restored compares the copy with the source, and with the evidence of recover.sh.
func (r *record) restored() {
	r.need(r.Recovery.Mode == Manual, "the recovery must be manual. This test proves no automatic failover")
	class := "local-stand-in"
	if r.spec.Class == Platform {
		class = "manual-remote-storage"
	}
	for _, x := range [][2]string{{"result", "pass"}, {"class", class}, {"mode", "latest"}, {"automatic_failover", "not-tested"}, {"key_upload", "denied"},
		{"backups_unchanged", "yes"}, {"clean_stop", "yes"}, {"checksums", "good"}, {"system_id", r.manifest.Server.SystemID}} {
		r.need(x[1] != "" && r.recovered[x[0]] == x[1], "the evidence of the recovery does not have %s=%s", x[0], x[1])
	}
	r.need(r.recovered["last_file"] == r.Interrupt.Last.S3Last, "the recovery did not end with the newest change file from the moment of the crash")

	r.need(r.manifest.Run == r.spec.Run, "the manifest is from a different run")
	r.need(r.manifest.Data > 0 && r.manifest.Data <= maxData, "the data must have %d bytes at most", maxData)
	source, err := r.source.Result(r.manifest, nil)
	if err != nil {
		r.need(false, "the check of the source: %v", err)
		return
	}
	got, err := r.copy.Result(r.manifest, &source)
	if err != nil {
		r.need(false, "the check of the copy: %v", err)
		return
	}
	for _, p := range source.Problems {
		r.need(false, "source: %s", p)
	}
	for _, p := range got.Problems {
		r.need(false, "copy: %s", p)
	}
}

// orders checks the journal against the moment of the crash. The loss itself comes
// from the package scale.
func (r *record) orders() {
	lost, answered := r.journal.Lost, r.Interrupt.Answered
	r.need(!lost.Before(answered) && lost.Sub(answered) <= markLimit, "the journal must have the loss directly after the crash, at most %v later", markLimit)
	r.need(len(r.journal.Orders) <= maxOrders, "the journal has more than %d orders", maxOrders)
	early, dual, late := 0, 0, 0
	for _, o := range r.journal.Orders {
		if o.Sent.Before(r.Source.Live.At) {
			early++
		}
		// An answer can still be on its way when the crash ends. A new order cannot.
		if !o.Confirmed.IsZero() && (o.Sent.After(answered) || o.Confirmed.After(lost)) {
			dual++
		}
		if !o.Sent.Before(r.Recovery.Began) {
			late++
		}
	}
	r.need(early == 0, "%d orders are older than the source", early)
	r.need(dual == 0, "%d orders were confirmed after the crash, so a database still accepted writes", dual)
	r.need(late == 0, "the writer sent %d orders during or after the recovery", late)
}
