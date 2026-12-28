package host

import (
	"encoding/json/v2"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
)

const (
	Planned  = base.Planned
	Creating = base.Creating
	Owned    = base.Owned
	Gone     = base.Gone
)

// Resource is something that only this run creates. Old runs have this form, so it never changes.
type Resource struct {
	base.Resource
	// Dir is the private folder with the settings of an app.
	Dir string `json:"dir,omitempty"`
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

func newLedger(c Config, run string, simulated bool) *Ledger {
	name := func(part string) string { return "mpg-drill-" + run + "-" + part }
	s3, src, dst := name("s3"), name("src"), name("dst")
	if c.Loss != nil {
		s3, src, dst = c.Loss.ZoneName(), c.Loss.SourceName(), c.Loss.CopyName()
	}
	zone, _ := c.place().New() // Without a region, no command can create the zone.
	plan := func(kind platform.Kind, name string, region base.Place, dir string) *Resource {
		return &Resource{Resource: base.Resource{Kind: kind, Name: name, Region: region, State: Planned}, Dir: dir}
	}
	return &Ledger{Run: run, Simulated: simulated, Config: c,
		Zone:        plan(platform.Zone, s3, zone, ""),
		Source:      plan(platform.App, src, "", "source"),
		Destination: plan(platform.App, dst, "", "destination"),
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
	return base.WriteJSON(filepath.Join(dir, base.LedgerFile), l)
}

func loadLedger(dir string) (*Ledger, error) {
	text, err := os.ReadFile(filepath.Join(dir, base.LedgerFile))
	if err != nil {
		return nil, platform.Plain("the folder has no ledger")
	}
	var l Ledger
	if json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || l.Run == "" || l.Zone == nil || l.Source == nil || l.Destination == nil {
		return nil, platform.Plain("the ledger is damaged")
	}
	if !base.IsRun(l.Run) || l.Config.Loss != nil && l.Config.Loss.Run != l.Run {
		return nil, platform.Plain("the ledger is damaged")
	}
	if sent := []string{backupsDir, applog.ApprovalName}; len(l.Sent) > len(sent) || !slices.Equal(l.Sent, sent[:len(l.Sent)]) || len(l.Sent) > 0 && l.Config.Scale == nil {
		return nil, platform.Plain("the ledger is damaged")
	}
	if _, err := rpo.CrashScript(l.SystemID); l.SystemID != "" && err != nil {
		return nil, platform.Plain("the ledger is damaged")
	}
	for _, r := range l.all() {
		if !r.Valid(r.Kind) || r.Other != "" {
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
