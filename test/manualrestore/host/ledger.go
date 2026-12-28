package host

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
)

// State is how far a resource is.
type State string

const (
	// Planned: no command to create it started.
	Planned State = "planned"
	// Creating: it can exist, also after an error.
	Creating State = "creating"
	// Owned: its ID is known.
	Owned State = "owned"
	// Gone: several looks proved that it does not exist.
	Gone State = "gone"
)

// Resource is something that only this run creates.
type Resource struct {
	Kind platform.Kind `json:"kind"`
	Name string        `json:"name"`
	// Region is only for the zone. An older record has none: see platform.Place.Code.
	Region base.Place `json:"region,omitzero"`
	// Dir is the private folder with the settings of an app.
	Dir    string    `json:"dir,omitempty"`
	State  State     `json:"state"`
	ID     string    `json:"id,omitempty"`
	Volume string    `json:"volume,omitempty"`
	Pod    string    `json:"pod,omitempty"`
	Began  time.Time `json:"began,omitzero"`
	// Jobs has each job that perhaps started in this app. No job starts again.
	Jobs []string `json:"jobs,omitempty"`
	// Absent has the time of each look that proved the state Gone.
	Absent []time.Time `json:"absent,omitempty"`
}

// Ledger is on the disk before each creation, so a new process can clean up.
type Ledger struct {
	Run string `json:"run"`
	// Simulated keeps a rehearsal away from the real CLI, and the other way round.
	Simulated   bool      `json:"simulated"`
	Config      Config    `json:"config"`
	Zone        *Resource `json:"zone"`
	Source      *Resource `json:"source"`
	Destination *Resource `json:"destination"`
	// SystemID is only for the crash test: the only database that it can end.
	SystemID string `json:"system_id,omitempty"`
	// Sent is only for the large run: each change of the settings that perhaps started, as
	// backupsDir and then applog.ApprovalName. None of them starts again.
	Sent []string `json:"sent,omitempty"`
}

const ledgerFile = "ledger.json"

func newLedger(c Config, run string, simulated bool) *Ledger {
	name := func(part string) string { return "mpg-drill-" + run + "-" + part }
	s3, src, dst := name("s3"), name("src"), name("dst")
	if c.Loss != nil {
		s3, src, dst = c.Loss.ZoneName(), c.Loss.SourceName(), c.Loss.CopyName()
	}
	zone, _ := c.place().New() // Without a region, no command can create the zone.
	return &Ledger{Run: run, Simulated: simulated, Config: c,
		Zone:        &Resource{Kind: platform.Zone, Name: s3, Region: zone, State: Planned},
		Source:      &Resource{Kind: platform.App, Name: src, Dir: "source", State: Planned},
		Destination: &Resource{Kind: platform.App, Name: dst, Dir: "destination", State: Planned},
	}
}

// jobs returns all jobs of an app, in their order.
func (l *Ledger) jobs(r *Resource) []string {
	switch {
	case r == l.Source && l.Config.Loss != nil:
		return []string{loadJob, afterJob, checkSourceJob}
	case l.Config.Loss != nil:
		return []string{"latest", checkCopyJob}
	case r == l.Source && l.Config.Scale != nil:
		return []string{loadPartsJob, tailJob, checkPartsJob, archivedJob}
	case r == l.Source:
		return []string{afterJob}
	case l.Config.Scale != nil:
		return []string{checkPartsJob}
	}
	return modes
}

// all returns the resources in the order of the cleanup.
func (l *Ledger) all() []*Resource { return []*Resource{l.Destination, l.Source, l.Zone} }

func (l *Ledger) save(dir string) error {
	text, err := json.Marshal(l, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return writeSynced(filepath.Join(dir, ledgerFile), text)
}

// writeSynced replaces a file, so that a crash leaves the old or the new one.
func writeSynced(path string, text []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".new-") // It has the mode 600.
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(text, '\n'))
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return err
	}
	folder, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer folder.Close()
	return folder.Sync()
}

func loadLedger(dir string) (*Ledger, error) {
	text, err := os.ReadFile(filepath.Join(dir, ledgerFile))
	if err != nil {
		return nil, platform.Plain("the folder has no ledger")
	}
	var l Ledger
	if json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || l.Run == "" || l.Zone == nil || l.Source == nil || l.Destination == nil {
		return nil, platform.Plain("the ledger is damaged")
	}
	if !runName.MatchString(l.Run) || l.Config.Loss != nil && l.Config.Loss.Run != l.Run {
		return nil, platform.Plain("the ledger is damaged")
	}
	if sent := []string{backupsDir, applog.ApprovalName}; len(l.Sent) > len(sent) || !slices.Equal(l.Sent, sent[:len(l.Sent)]) || len(l.Sent) > 0 && l.Config.Scale == nil {
		return nil, platform.Plain("the ledger is damaged")
	}
	if _, err := rpo.CrashScript(l.SystemID); l.SystemID != "" && err != nil {
		return nil, platform.Plain("the ledger is damaged")
	}
	for _, r := range l.all() {
		known := slices.Contains([]State{Planned, Creating, Owned, Gone}, r.State)
		word := func(v string) bool { return v == "" || identity.MatchString(v) }
		if !known || r.Region.Check() != nil || r.Region != "" && r != l.Zone || !r.id(r.ID) || !word(r.Volume) || !word(r.Pod) ||
			r.State == Owned && r.ID == "" || (r.State == Planned || r.State == Creating) && r.ID != "" {
			return nil, platform.Plain("the ledger is damaged")
		}
		jobs := l.jobs(r)
		if len(r.Jobs) > len(jobs) || !slices.Equal(r.Jobs, jobs[:len(r.Jobs)]) || len(r.Jobs) > 0 && (r.ID == "" || r.Kind != platform.App) {
			return nil, platform.Plain("the ledger is damaged")
		}
	}
	// The names come only from the run, so a changed file selects no other resource.
	want := newLedger(l.Config, l.Run, l.Simulated)
	for i, r := range l.all() {
		if w := want.all()[i]; r.Kind != w.Kind || r.Name != w.Name || r.Dir != w.Dir {
			return nil, platform.Plain("the ledger has a resource of a different run")
		}
	}
	return &l, l.Config.Check()
}

var (
	runName  = regexp.MustCompile(`^[0-9a-f]{8}\z`)
	identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)
	number   = regexp.MustCompile(`^[0-9]{1,18}\z`)
)

// id tells if an ID from the platform is usable, or empty. With a number, the CLI
// reads the exact zone. With each other text, it looks for a name.
func (r *Resource) id(id string) bool {
	return id == "" || identity.MatchString(id) && (r.Kind != platform.Zone || number.MatchString(id))
}

// lock permits only one process for each folder. The system removes it with the
// process, also after SIGKILL.
func lock(dir string) (unlock func(), err error) {
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, platform.Plain("the folder of the run is not usable")
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, platform.Plain("a different process uses this run")
	}
	return func() {
		// Close is not enough: a child between fork and exec has the file too.
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}
