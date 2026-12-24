package platform

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

// Folder has all runs. Only one of them can be open, so the runs share one
// budget.
type Folder struct {
	Dir string
	// Now is the clock. If it is nil, then it is the clock of this computer.
	Now func() time.Time
}

// Session is one run on the disk. Several processes can use it.
type Session struct {
	dir string
	now func() time.Time
}

// ErrNoRun means that no run is open.
var ErrNoRun = errors.New("no run is open. Use start")

const (
	runFile   = "run.json"
	newPrefix = ".new-"
)

// lock works between processes, until the file closes.
func lock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, err
		}
	}
}

func (f Folder) clock() func() time.Time {
	if f.Now != nil {
		return f.Now
	}
	return time.Now
}

// outside refuses a folder in a repository, because a run has the IDs of the
// account.
func outside(dir string) error {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	// Resolve the part of the path that exists.
	rest := ""
	for {
		real, err := filepath.EvalSymlinks(dir)
		if err == nil {
			dir = filepath.Join(real, rest)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		dir, rest = filepath.Dir(dir), filepath.Join(filepath.Base(dir), rest)
	}
	for ; ; dir = filepath.Dir(dir) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return fmt.Errorf("%s is a repository. Use a folder outside of it", dir)
		} else if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return err
		}
		if dir == filepath.Dir(dir) {
			return nil
		}
	}
}

// runs returns all runs. One that nobody can read is an error, because it can
// have resources.
func (f Folder) runs() (sessions []*Session, runs []*Run, _ error) {
	list, err := os.ReadDir(f.Dir)
	if err != nil {
		return nil, nil, err
	}
	for _, item := range list {
		if !item.IsDir() || strings.HasPrefix(item.Name(), newPrefix) {
			continue
		}
		s := &Session{filepath.Join(f.Dir, item.Name()), f.clock()}
		r, err := s.Read()
		if err != nil {
			return nil, nil, err
		}
		sessions, runs = append(sessions, s), append(runs, r)
	}
	return sessions, runs, nil
}

// Open returns the only open run.
func (f Folder) Open() (*Session, error) {
	sessions, runs, err := f.runs()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for i, r := range runs {
		if r.Closed.IsZero() {
			return sessions[i], nil
		}
	}
	return nil, ErrNoRun
}

// Last returns the newest run, open or closed.
func (f Folder) Last() (*Session, error) {
	sessions, runs, err := f.runs()
	if err != nil {
		return nil, err
	}
	var last int
	for i, r := range runs {
		if r.Started.After(runs[last].Started) {
			last = i
		}
	}
	if len(runs) == 0 {
		return nil, ErrNoRun
	}
	return sessions[last], nil
}

// inherit compares an amount with all runs of the folder, also the open one.
// reserved is what they can still add to a bill. Allocations already have it.
func (f Folder) inherit(runs []*Run, spend Spend, now time.Time) (reserved float64, problems []string) {
	if spend.USD == nil {
		return 0, nil // The check of the amount refuses it.
	}
	least := 0.0
	for _, r := range runs {
		if spend.Basis == scale.SpentAllocated {
			least = max(least, r.committed(now))
			continue
		}
		if r.Closed.IsZero() || now.Sub(r.Closed) < billingDelay {
			reserved += r.allocation(now)
		}
		if m := r.newest(scale.SpentMeasured); m != nil {
			least = max(least, *m.USD)
		}
	}
	if *spend.USD < least {
		problems = append(problems, fmt.Sprintf("spent: the runs in this folder already have %.2f USD, %s. Give this amount or more", least, spend.Basis))
	}
	return reserved, problems
}

func (f Folder) preflight(spec Spec, spend Spend, runs []*Run, now time.Time) (reserved float64, problems []string) {
	reserved, problems = f.inherit(runs, spend, now)
	return reserved, append(problems, spec.Preflight(now, spend, reserved)...)
}

// Preflight checks a new run, and writes nothing.
func (f Folder) Preflight(spec Spec, spend Spend) (problems []string, _ error) {
	_, runs, err := f.runs()
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	_, problems = f.preflight(spec, spend, runs, f.clock()())
	return problems, nil
}

// Start checks everything, and creates only files. The run appears in one step.
func (f Folder) Start(spec Spec, spend Spend, simulated bool) (*Session, error) {
	if err := outside(f.Dir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		return nil, err
	}
	l, err := lock(filepath.Join(f.Dir, ".lock"))
	if err != nil {
		return nil, err
	}
	defer l.Close()
	_, runs, err := f.runs()
	if err != nil {
		return nil, err
	}
	for _, r := range runs {
		if r.Closed.IsZero() {
			return nil, fmt.Errorf("the run %s is still open. Clean up and close it first", r.ID)
		}
		if r.Simulated != simulated {
			return nil, errors.New("a simulation and a real run cannot share a folder")
		}
	}
	now := f.clock()()
	reserved, problems := f.preflight(spec, spend, runs, now)
	if len(problems) > 0 {
		return nil, fmt.Errorf("the run is refused:\n- %s", strings.Join(problems, "\n- "))
	}
	hours := func(h float64) time.Duration { return time.Duration(h * float64(time.Hour)) }
	r := &Run{
		ID:        "mpv-" + now.UTC().Format("20060102-150405") + "-" + strings.ToLower(rand.Text()[:6]),
		Simulated: simulated, Spec: spec, Reserved: reserved, Started: now,
		WorkUntil: now.Add(hours(spec.WorkHours)), CleanupUntil: now.Add(hours(spec.WorkHours + spec.CleanupHours)),
		Spend: []Spend{spend},
	}
	r.Estimate, _ = spec.Cost(spec.WorkHours + spec.CleanupHours)

	work, err := os.MkdirTemp(f.Dir, newPrefix)
	if err != nil {
		return nil, err
	}
	if spec.Template == Scale {
		report, err := scale.NewReport(filepath.Join(work, "scale"), spec.scale(spend, reserved))
		if err != nil {
			return nil, err
		}
		r.ID = report.Run // Its commands accept only names with this prefix.
	}
	if err := writeFile(filepath.Join(work, runFile), r); err != nil {
		return nil, err
	}
	s := &Session{filepath.Join(f.Dir, r.ID), f.clock()}
	if err := os.Rename(work, s.dir); err != nil {
		return nil, err
	}
	return s, syncDir(f.Dir)
}

func (s *Session) path() string { return filepath.Join(s.dir, runFile) }

// ScaleDir is the folder for the commands of the package scale.
func (s *Session) ScaleDir() string { return filepath.Join(s.dir, "scale") }

// Read returns a copy of the run.
func (s *Session) Read() (*Run, error) {
	text, err := os.ReadFile(s.path())
	if err != nil {
		return nil, err
	}
	r := &Run{}
	if err := Decode(text, r); err != nil {
		return nil, fmt.Errorf("%s: %w", s.path(), err)
	}
	unknown := func(s Spend) bool { return s.USD == nil || s.Basis == "" }
	if r.ID != filepath.Base(s.dir) || len(r.Spend) == 0 || slices.ContainsFunc(r.Spend, unknown) || !r.CleanupUntil.After(r.Started) {
		return nil, fmt.Errorf("%s: this is not a complete run", s.path())
	}
	return r, nil
}

// update changes the run on the disk. If the change fails, it writes nothing.
func (s *Session) update(change func(*Run, time.Time) error) error {
	l, err := lock(s.path() + ".lock")
	if err != nil {
		return err
	}
	defer l.Close()
	r, err := s.Read()
	if err != nil {
		return err
	}
	if err := change(r, s.now()); err != nil {
		return err
	}
	if err := writeFile(s.path(), r); err != nil {
		return err
	}
	return s.copyToScale(r)
}

// copyToScale gives all names and IDs to the scale test. It is complete each
// time, so a crash between the two files does no harm.
func (s *Session) copyToScale(r *Run) error {
	if r.Spec.Template != Scale {
		return nil
	}
	report, err := scale.OpenReport(s.ScaleDir())
	if err != nil {
		return err
	}
	planned := map[scale.Resource]bool{}
	for _, p := range report.Planned {
		planned[p] = true
	}
	for _, e := range r.Entries {
		name := scale.Resource{Kind: string(e.Kind), Name: e.Name}
		if !planned[name] {
			if err := report.Plan(name.Kind, name.Name); err != nil {
				return err
			}
			planned[name] = true
		}
		if e.ID != "" {
			name.ID = e.ID
			if err := report.Own(name); err != nil {
				return err
			}
		}
	}
	return nil
}

// Costs describes the cost for a person, and always with its origin.
func (s *Session) Costs() ([]string, error) {
	r, err := s.Read()
	if err != nil {
		return nil, err
	}
	now := s.now()
	lines := []string{fmt.Sprintf("this run: at most %.2f USD, %s", r.allocation(now), r.Spec.Origin())}
	if a := r.newest(scale.SpentAllocated); a != nil {
		lines = append(lines, fmt.Sprintf("other runs: %.2f USD, allocated and not measured (%s)", *a.USD, a.Source))
	}
	if m := r.newest(scale.SpentMeasured); m != nil {
		lines = append(lines, fmt.Sprintf("all runs: %.2f USD, measured at %s (%s)", *m.USD, m.At.UTC().Format(time.RFC3339), m.Source))
	}
	return append(lines, fmt.Sprintf("all runs together: at most %.2f of %d USD. The next run starts with this amount", r.committed(now), TotalLimit)), nil
}

// Origin tells where the estimate comes from.
func (s Spec) Origin() string {
	if s.Allowance != nil {
		return fmt.Sprintf("an allowance and not a calculation (%s)", s.Allowance.Source)
	}
	return fmt.Sprintf("calculated from the prices (%s)", s.Prices.Source)
}

// RecordSpend records a new amount, measured or allocated.
func (s *Session) RecordSpend(spend Spend) error {
	return s.update(func(r *Run, now time.Time) error { return r.recordSpend(spend, now) })
}

// RecordImage records the check of the image. A bad check also removes an older,
// good one.
func (s *Session) RecordImage(c ImageCheck) error {
	bad := false
	err := s.update(func(r *Run, now time.Time) error {
		if err := checkText("image: source", c.Source); err != nil {
			return err
		}
		if c.At.After(now.Add(skew)) || c.At.Before(r.Started) {
			return errors.New("image: wrong time")
		}
		r.Image = &c
		if bad = !c.Private || c.Digest != r.Spec.Digest(); bad {
			r.Image = nil
			r.problem(now, "the image is public, or it has a different digest")
		}
		return nil
	})
	if err == nil && bad {
		err = errors.New("image: it is public, or it has a different digest")
	}
	return err
}

// VerifyImage asks the registry, and records the answer. An error also removes an
// older, good check.
func (s *Session) VerifyImage(ctx context.Context, registry Registry, source string) error {
	r, err := s.Read()
	if err != nil {
		return err
	}
	c, err := limited(ctx, func(ctx context.Context) (ImageCheck, error) {
		return checkImage(ctx, registry, r.Spec.Image, source, s.now())
	})
	if err != nil {
		return errors.Join(err, s.update(func(r *Run, _ time.Time) error {
			r.Image = nil
			return nil
		}))
	}
	return s.RecordImage(c)
}

// Plan makes the name of a new app or zone, before anything can exist.
func (s *Session) Plan(kind Kind, role string) (name string, _ error) {
	err := s.update(func(r *Run, now time.Time) (err error) {
		name, err = r.plan(kind, role, now)
		return err
	})
	return name, err
}

// Begin checks the file of an app and all limits, records that the resource can
// exist now, and only then returns the command. Each plan gives one command, so nobody repeats it.
func (s *Session) Begin(kind Kind, name string, file []byte) (Command, error) {
	return s.begin(kind, name, file, func(r *Run) (string, error) { return r.checkFile(kind, name, file) })
}

func (s *Session) begin(kind Kind, name string, file []byte, check func(*Run) (string, error)) (c Command, _ error) {
	err := s.update(func(r *Run, now time.Time) (err error) {
		sum, err := check(r)
		if err != nil {
			return err
		}
		if err := r.begin(kind, name, now); err != nil {
			return err
		}
		r.find(kind, name).Config = sum
		c, err = r.Spec.Command(map[Kind]Op{App: DeployApp, Zone: CreateZone}[kind], Resource{Name: name})
		c.file = slices.Clone(file)
		return err
	})
	if err != nil {
		return Command{}, err
	}
	return c, nil
}

func (s *Session) created(kind Kind, name string, a Answer) error {
	return s.update(func(r *Run, now time.Time) error { return r.created(kind, name, a.Resources, now) })
}

// Observe compares a list of the platform with the run.
func (s *Session) Observe(l Listing) error {
	return s.update(func(r *Run, now time.Time) error { return r.observe(l, now) })
}

// BeginStop returns the command that stops an app before its cleanup.
func (s *Session) BeginStop(id string) (c Command, _ error) {
	r, err := s.Read()
	if err != nil {
		return c, err
	}
	e, err := r.target(App, id, s.now())
	if err != nil {
		return c, err
	}
	return r.Spec.Command(UndeployApp, e.Resource)
}

// BeginDelete returns the command for one resource, if a fresh list has its ID
// and its name.
func (s *Session) BeginDelete(kind Kind, id string) (c Command, _ error) {
	err := s.update(func(r *Run, now time.Time) error {
		e, err := r.beginDelete(kind, id, now)
		if err == nil {
			c, err = r.Spec.Command(map[Kind]Op{App: DeleteApp, Zone: DeleteZone, Volume: RemoveVolume}[kind], e.Resource)
		}
		return err
	})
	if err != nil {
		return Command{}, err
	}
	return c, nil
}

// Pause stops new creations. It does not stop the cost or the time limit.
func (s *Session) Pause(reason string) error {
	return s.update(func(r *Run, now time.Time) error { return r.pause(reason, now) })
}

// Resume continues a run, after new checks of everything.
func (s *Session) Resume() error {
	return s.update(func(r *Run, now time.Time) error { return r.resume(now) })
}

// Close ends a run, if nothing is left.
func (s *Session) Close() error {
	return s.update(func(r *Run, now time.Time) error { return r.close(now) })
}

// writeFile replaces a file in one step.
func writeFile(path string, value any) (err error) {
	text, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+"-*") // only for this user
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

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}
