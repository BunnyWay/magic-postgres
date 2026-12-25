package scale

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

// PhaseName is one timed part of a run.
type PhaseName string

const (
	PhaseLoad         PhaseName = "load"
	PhaseVerifySource PhaseName = "verify source"
	// PhaseArchive is the wait for the change files of the load. A backup cannot
	// finish before them, so it is a separate phase.
	PhaseArchive PhaseName = "archive"
	// PhaseBackup is the full copy, with its upload.
	PhaseBackup PhaseName = "backup"
	// PhaseTransfer is the download of the copy to the new volume.
	PhaseTransfer PhaseName = "transfer"
	// PhaseReplay is the replay of the change files.
	PhaseReplay PhaseName = "replay"
	// PhaseReady is from the volume loss until the database accepts writes.
	PhaseReady          PhaseName = "ready"
	PhaseVerifyRestored PhaseName = "verify restored"
)

var phases = []PhaseName{PhaseLoad, PhaseVerifySource, PhaseArchive, PhaseBackup, PhaseTransfer, PhaseReplay, PhaseReady, PhaseVerifyRestored}

// optional has the phases that a run can miss with a reason. All others are
// necessary for the result.
var optional = []PhaseName{PhaseArchive, PhaseTransfer, PhaseReplay}

// Phase is one attempt to measure a phase. Only the newest attempt counts.
type Phase struct {
	Attempt int       `json:"attempt"`
	Name    PhaseName `json:"name"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	// Bytes is the measured size of the data that this phase moved. For a load
	// that continues, it is only the new data.
	Bytes Bytes `json:"bytes,omitzero"`
	// WAL is how many bytes of changes Postgres wrote.
	WAL Bytes `json:"wal,omitzero"`
	// Source says where the times come from, for example "runner clock".
	Source string `json:"source"`
	// Incomplete marks an attempt that still runs, or that ended without a
	// result.
	Incomplete bool `json:"incomplete,omitzero"`
}

// Seconds returns the length of the phase.
func (p Phase) Seconds() float64 { return p.End.Sub(p.Start).Seconds() }

// Speed returns bytes per second, or zero if it is unknown.
func (p Phase) Speed() float64 {
	if p.Seconds() <= 0 {
		return 0
	}
	return float64(p.Bytes) / p.Seconds()
}

// Resource is something that the runner created for this run.
type Resource struct {
	Kind string `json:"kind"`
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
}

// Unplanned is a resource without a plan, and why it belongs to the run.
type Unplanned struct {
	Resource
	Reason string `json:"reason"`
}

// Report is the evidence of one run. Each change goes to the file at once, so
// that a long run can continue after a failure of the runner. Several processes
// can change it at the same time. It never contains a connection text.
type Report struct {
	Run      string   `json:"run"`
	Spec     Spec     `json:"spec"`
	Estimate Estimate `json:"estimate"`
	// Expires is the time limit of the run.
	Expires time.Time `json:"expires"`
	Phases  []Phase   `json:"phases"`
	// Skipped has the reason for each phase that this run cannot measure.
	Skipped map[PhaseName]string `json:"skipped"`
	// Planned has the names of all resources, from before their creation. So a
	// resource without an ID in Resources can exist too.
	Planned   []Resource `json:"planned"`
	Resources []Resource `json:"resources"`
	// Unplanned has the reason for each one of Resources that has no plan.
	Unplanned []Unplanned `json:"unplanned"`
	// Manifest is the sum of the manifest of the newest load.
	Manifest string  `json:"manifest"`
	Source   *Result `json:"source"`
	Restored *Result `json:"restored"`
	Loss     *Loss   `json:"loss"`
	// Ready is the server that ended the phase "ready".
	Ready *Server `json:"ready"`

	dir string
}

const reportFile = "report.json"

// NewReport starts a run in a folder that has no run.
func NewReport(dir string, spec Spec) (*Report, error) {
	if problems := spec.Preflight(); len(problems) > 0 {
		return nil, fmt.Errorf("the run is refused:\n- %s", strings.Join(problems, "\n- "))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	now := time.Now()
	estimate := spec.Estimate()
	estimate.Checked = estimate.Cost != nil // Preflight compared it with all limits.
	r := &Report{
		Run:      "scale-" + now.UTC().Format("20060102-150405") + "-" + strings.ToLower(rand.Text()[:6]),
		Spec:     spec,
		Estimate: estimate,
		Expires:  now.Add(time.Duration(spec.MaxHours * float64(time.Hour))).UTC(),
		Skipped:  map[PhaseName]string{},
		dir:      dir,
	}
	return r, r.locked(func() error {
		if _, err := os.Stat(r.path()); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s already has a run (%v)", dir, err)
		}
		return writeJSON(r.path(), r)
	})
}

// Costs describes the cost for a person, and always with its origin. It is empty
// if the cost is not checked.
func (r *Report) Costs() (lines []string) {
	b, e := r.Spec.Budget, r.Estimate
	if !e.Checked || e.Cost == nil || b == nil || b.Spent == nil {
		return nil
	}
	origin := "origin not stated"
	switch {
	case e.Basis == BasisPrices:
		origin = "calculated from the prices"
	case e.Basis == BasisAllowance && b.Allowance != nil:
		origin = fmt.Sprintf("an allowance and not a calculation (%s)", b.Allowance.Source)
	}
	lines = append(lines, fmt.Sprintf("estimated cost: at most %.2f USD, %s", *e.Cost, origin))
	origin = "origin not stated"
	switch b.SpentBasis {
	case SpentMeasured:
		origin = fmt.Sprintf("measured (%s)", b.SpentSource)
	case SpentAllocated:
		origin = fmt.Sprintf("allocated and not measured (%s)", b.SpentSource)
	}
	return append(lines, fmt.Sprintf("earlier runs: %.2f USD, %s", *b.Spent, origin))
}

// OpenReport continues a run.
func OpenReport(dir string) (*Report, error) {
	r := &Report{dir: dir, Skipped: map[PhaseName]string{}}
	return r, readJSON(r.path(), r)
}

func (r *Report) path() string { return filepath.Join(r.dir, reportFile) }

func (r *Report) locked(f func() error) error {
	lock, err := openLock(r.path()+".lock", syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer lock.Close()
	return f()
}

// update changes the newest report on the disk, and not the copy in memory. So
// it keeps the changes of other processes. A failed change writes nothing.
func (r *Report) update(change func(*Report) error) error {
	return r.locked(func() error {
		fresh, err := OpenReport(r.dir)
		if err != nil {
			return err
		}
		if err := change(fresh); err != nil {
			return err
		}
		if err := writeJSON(r.path(), fresh); err != nil {
			return err
		}
		*r = *fresh
		return nil
	})
}

// newest returns the newest attempt of a phase, or nil.
func (r *Report) newest(name PhaseName) *Phase {
	for i := range slices.Backward(r.Phases) {
		if r.Phases[i].Name == name {
			return &r.Phases[i]
		}
	}
	return nil
}

// Measured returns the newest attempt of a phase, if it has a result.
func (r *Report) Measured(name PhaseName) (Phase, bool) {
	p := r.newest(name)
	if p == nil || p.Incomplete {
		return Phase{}, false
	}
	return *p, true
}

// Begin starts a new attempt, and removes all evidence that it replaces. Call it
// before anything that can fail. So a failure or a crash never leaves an old,
// good result.
func (r *Report) Begin(name PhaseName) (attempt int, _ error) {
	if !slices.Contains(phases, name) {
		return 0, fmt.Errorf("unknown phase %q", name)
	}
	return attempt, r.update(func(r *Report) error {
		for _, p := range r.Phases {
			attempt = max(attempt, p.Attempt)
		}
		attempt++
		r.Phases = append(r.Phases, Phase{Attempt: attempt, Name: name, Start: time.Now(), Incomplete: true})
		delete(r.Skipped, name)
		switch name {
		case PhaseLoad:
			r.Manifest, r.Source, r.Restored, r.Loss, r.Ready = "", nil, nil, nil, nil
		case PhaseVerifySource:
			r.Source = nil
		case PhaseBackup:
			r.Loss = nil
		case PhaseReady:
			r.Ready = nil
		case PhaseVerifyRestored:
			r.Restored, r.Loss = nil, nil
		}
		return nil
	})
}

// current returns an attempt, if no newer one of the same phase exists.
func (r *Report) current(attempt int, name PhaseName) (*Phase, error) {
	p := r.newest(name)
	if p == nil || p.Attempt != attempt || !p.Incomplete {
		return nil, fmt.Errorf("phase %q: attempt %d is not the newest one, or it already ended", name, attempt)
	}
	return p, nil
}

// Finish saves the result of an attempt, together with its evidence. If the
// result is wrong, then the attempt stays without a result.
func (r *Report) Finish(attempt int, p Phase, evidence func(*Report)) error {
	switch {
	case p.Start.IsZero() || p.End.Before(p.Start) || p.End.After(time.Now().Add(skew)):
		return fmt.Errorf("phase %q: wrong times", p.Name)
	case p.Source == "":
		return fmt.Errorf("phase %q: say where the times come from", p.Name)
	}
	return r.update(func(r *Report) error {
		saved, err := r.current(attempt, p.Name)
		if err != nil {
			return err
		}
		p.Attempt = attempt
		*saved = p
		if evidence != nil {
			evidence(r)
		}
		return nil
	})
}

// Skip gives the reason why a phase has no times. The attempt is 0 if there was
// none. A reason never replaces a different attempt, because it can hide a
// failure.
func (r *Report) Skip(attempt int, name PhaseName, reason string) error {
	if !slices.Contains(optional, name) {
		return fmt.Errorf("phase %q is necessary, so no reason replaces it", name)
	}
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("phase %q: give a reason", name)
	}
	return r.update(func(r *Report) error {
		if attempt != 0 {
			if _, err := r.current(attempt, name); err != nil {
				return err
			}
		} else if r.newest(name) != nil {
			return fmt.Errorf("phase %q already has an attempt. Measure it again", name)
		}
		r.Skipped[name] = reason
		return nil
	})
}

// LossNotMeasured is the line of Missing for a run without a volume loss.
const LossNotMeasured = "the loss of writes is not measured"

// Missing returns everything that a complete and correct run still needs. It
// checks the numbers again, and does not trust an earlier result.
func (r *Report) Missing() (missing []string) {
	add := func(format string, args ...any) { missing = append(missing, fmt.Sprintf(format, args...)) }
	for _, name := range phases {
		skipped := r.Skipped[name] != "" && slices.Contains(optional, name)
		if _, ok := r.Measured(name); !ok && !skipped {
			add("phase %q is not measured", name)
		}
	}
	if r.Manifest == "" {
		add("the load has no manifest")
	}
	for _, side := range []struct {
		name   string
		result *Result
	}{{"source", r.Source}, {"restored copy", r.Restored}} {
		if side.result == nil {
			add("the %s is not verified", side.name)
			continue
		}
		for _, p := range side.result.Problems {
			add("%s: %s", side.name, p)
		}
		if side.result.Manifest != r.Manifest {
			add("%s: verified with a different manifest", side.name)
		}
		if err := r.Spec.CheckSize(side.result.Data); err != nil {
			add("%s: %v", side.name, err)
		}
	}
	if r.Source != nil && r.Restored != nil {
		for _, p := range notRestored(r.Source.Server, r.Restored.Server) {
			add("restored copy: %s", p)
		}
	}
	if r.Ready == nil {
		add("ready: no restored copy was seen. Run the command ready")
	} else {
		if r.Source != nil {
			for _, p := range notRestored(r.Source.Server, *r.Ready) {
				add("ready: %s", p)
			}
		}
		if r.Restored != nil && r.Restored.Server.Timeline != r.Ready.Timeline {
			add("ready: the verified copy has the timeline %d, and the ready one had %d", r.Restored.Server.Timeline, r.Ready.Timeline)
		}
	}
	if r.Loss == nil {
		add(LossNotMeasured)
	} else {
		for _, p := range r.Loss.Gate() {
			add("writes: %s", p)
		}
		missing = append(missing, r.wrongOrder()...)
	}
	return missing
}

// wrongOrder finds phases that do not belong together, for example a backup from
// before a repeated load.
func (r *Report) wrongOrder() (problems []string) {
	lost := r.Loss.Lost
	if backup, ok := r.Measured(PhaseBackup); ok && !backup.End.Equal(r.Loss.Backup) {
		problems = append(problems, "the loss of writes was measured with a different backup")
	}
	if ready, ok := r.Measured(PhaseReady); ok && !ready.Start.Equal(lost) {
		problems = append(problems, `phase "ready" does not start at the volume loss`)
	}
	start := func(p Phase) time.Time { return p.Start }
	end := func(p Phase) time.Time { return p.End }
	loss := func(Phase) time.Time { return lost }
	type moment struct {
		phase PhaseName // empty for the volume loss
		at    func(Phase) time.Time
		text  string
	}
	volumeLoss := moment{"", loss, "the volume loss"}
	starts := func(name PhaseName) moment { return moment{name, start, fmt.Sprintf("the start of %q", name)} }
	ends := func(name PhaseName) moment { return moment{name, end, fmt.Sprintf("the end of %q", name)} }
	for _, rule := range []struct {
		first, then moment
		// allowed is for times that come from different clocks.
		allowed time.Duration
	}{
		{ends(PhaseLoad), starts(PhaseVerifySource), 0},
		{ends(PhaseLoad), starts(PhaseArchive), 0},
		{ends(PhaseLoad), starts(PhaseBackup), 0},
		{ends(PhaseVerifySource), volumeLoss, 0},
		{ends(PhaseArchive), volumeLoss, 0},
		{ends(PhaseBackup), volumeLoss, 0},
		{volumeLoss, starts(PhaseTransfer), 0},
		{ends(PhaseTransfer), starts(PhaseReplay), 0},
		{ends(PhaseTransfer), ends(PhaseReady), skew},
		{ends(PhaseReplay), ends(PhaseReady), skew},
		{ends(PhaseReady), starts(PhaseVerifyRestored), 0},
	} {
		first, ok1 := r.Measured(rule.first.phase)
		then, ok2 := r.Measured(rule.then.phase)
		if (!ok1 && rule.first.phase != "") || (!ok2 && rule.then.phase != "") {
			continue // Missing already reports it.
		}
		if a, b := rule.first.at(first), rule.then.at(then); a.After(b.Add(rule.allowed)) {
			problems = append(problems, fmt.Sprintf("wrong order: %s (%s) is after %s (%s)",
				rule.first.text, a.Format(time.RFC3339), rule.then.text, b.Format(time.RFC3339)))
		}
	}
	return problems
}

// Plan records the name of a resource before its creation. So a failure between
// the creation and Own leaves a name to search for. Each creation needs a new
// name, also when it repeats a failed one. A run without a checked budget plans
// nothing.
func (r *Report) Plan(kind, name string) error {
	planned := Resource{Kind: kind, Name: name}
	if err := r.belongs(planned); err != nil {
		return err
	}
	return r.update(func(r *Report) error {
		if !r.Estimate.Checked || r.Spec.local() || len(r.Spec.Preflight()) > 0 {
			return errors.New("the run is local, or its budget is not checked, so it plans no resource. Start a new run with a specification for the platform")
		}
		if r.planned(planned) || slices.ContainsFunc(r.Resources, func(o Resource) bool { return o.Kind == kind && o.Name == name }) {
			return fmt.Errorf("the name %s is already used. Use a new name for each creation", name)
		}
		r.Planned = append(r.Planned, planned)
		return nil
	})
}

// Own records the ID of a planned resource directly after its creation. Two
// resources can have the same name, if the platform created it twice.
func (r *Report) Own(resource Resource) error {
	if err := r.belongs(resource); err != nil {
		return err
	}
	if err := checkID(resource.ID); err != nil {
		return err
	}
	return r.update(func(r *Report) error {
		if !r.planned(resource) {
			return fmt.Errorf("the %s %s has no plan. If you found it on the platform, use the command found", resource.Kind, resource.Name)
		}
		return r.record(resource)
	})
}

// Found records a resource that exists on the platform without a plan. A person
// compared it, and gives the reason why it belongs to this run. It also works
// after the time limit and for a local run, because it only helps the cleanup.
func (r *Report) Found(resource Resource, reason string) error {
	if err := r.belongs(resource); err != nil {
		return err
	}
	if err := checkID(resource.ID); err != nil {
		return err
	}
	if !printable(reason) {
		return errors.New("give the reason why the resource belongs to this run, in one line")
	}
	return r.update(func(r *Report) error {
		if r.planned(resource) {
			return fmt.Errorf("the %s %s has a plan. Use the command own", resource.Kind, resource.Name)
		}
		if slices.Contains(r.Resources, resource) {
			return nil
		}
		r.Unplanned = append(r.Unplanned, Unplanned{resource, reason})
		return r.record(resource)
	})
}

// Reason returns why a resource without a plan belongs to the run. It is empty
// for a planned one.
func (r *Report) Reason(resource Resource) string {
	for _, u := range r.Unplanned {
		if u.Resource == resource {
			return u.Reason
		}
	}
	return ""
}

func (r *Report) planned(resource Resource) bool {
	return slices.Contains(r.Planned, Resource{Kind: resource.Kind, Name: resource.Name})
}

// record adds a resource once. The cleanup deletes by ID, so an ID with two
// names is a mistake.
func (r *Report) record(resource Resource) error {
	for _, o := range r.Resources {
		if o == resource {
			return nil
		}
		if o.Kind == resource.Kind && o.ID == resource.ID {
			return fmt.Errorf("the %s with the ID %s already has the name %s", o.Kind, o.ID, o.Name)
		}
	}
	r.Resources = append(r.Resources, resource)
	return nil
}

var resourceName = regexp.MustCompile(`^[A-Za-z0-9._-]+\z`)

// printable tells if a text is one visible line. Other characters can change the
// list of the cleanup, or hide a part of it.
func printable(text string) bool {
	return text != "" && strings.TrimSpace(text) == text && utf8.ValidString(text) &&
		!strings.ContainsFunc(text, func(c rune) bool { return !unicode.IsPrint(c) })
}

func (r *Report) belongs(resource Resource) error {
	rest, ok := strings.CutPrefix(resource.Name, r.Run+"-")
	if !printable(resource.Kind) || !ok || !resourceName.MatchString(rest) {
		return fmt.Errorf("the %q %q is not a resource of %s: it needs a kind, and a name with this prefix", resource.Kind, resource.Name, r.Run)
	}
	return nil
}

// checkID refuses "?" too, because Cleanup uses it for an unknown ID.
func checkID(id string) error {
	if !printable(id) || id == "?" {
		return fmt.Errorf("%q is not an ID", id)
	}
	return nil
}

// Cleanup returns the resources to delete, the newest first, and the planned
// names without an ID. Those can exist, so somebody must search for them. It
// returns nothing if one of them does not belong to this run.
func (r *Report) Cleanup() (owned, unknown []Resource, _ error) {
	for _, resource := range slices.Concat(r.Planned, r.Resources) {
		if err := r.belongs(resource); err != nil {
			return nil, nil, err
		}
	}
	for _, resource := range r.Resources {
		if err := checkID(resource.ID); err != nil {
			return nil, nil, err
		}
	}
	for _, planned := range r.Planned {
		if !slices.ContainsFunc(r.Resources, func(o Resource) bool { return o.Kind == planned.Kind && o.Name == planned.Name }) {
			unknown = append(unknown, planned)
		}
	}
	owned = slices.Clone(r.Resources)
	slices.Reverse(owned)
	return owned, unknown, nil
}

func readJSON(path string, into any) error {
	text, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// writeJSON replaces a file in one step. The new file is on the disk before it
// gets the name, and each process has its own temporary file.
func writeJSON(path string, value any) (err error) {
	text, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*")
	if err != nil {
		return err
	}
	_, err = f.Write(append(text, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(f.Name()))
	}
	return syncDir(filepath.Dir(path))
}
