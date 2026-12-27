package plan

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// Cases returns the cases that a template needs. They are a first canary, and
// not the complete acceptance test.
func Cases(t Template) []string {
	cases := []string{"connect-inside", "restart-keeps-data", "password-change", "clean-stop-under-load", "backup-in-storage", "restore-to-new-volume"}
	switch t {
	case Sidecar:
		return cases
	case Standalone:
		return append(cases, "connect-outside-with-tls")
	}
	return nil // The scale test has its own report.
}

// Verdict is the summary of the evidence.
type Verdict string

// scaleGoal is the size that the scale test must prove.
const scaleGoal scale.Bytes = 80e9

const (
	// VerdictSimulated is for each run with a stand-in. It says nothing about
	// the platform.
	VerdictSimulated  Verdict = "simulated"
	VerdictIncomplete Verdict = "incomplete"
	VerdictComplete   Verdict = "complete"
)

// Cost keeps an allocated amount apart from a measured one.
type Cost struct {
	// Allocated is the estimate or the allowance of the run, and
	// never an observation.
	Allocated float64     `json:"allocated_usd"`
	Basis     scale.Basis `json:"allocated_basis"`
	Source    string      `json:"allocated_source"`
	// Measured is how much the bill grew, from the start until after the cleanup.
	// It is nil if nobody measured both.
	Measured *float64 `json:"measured_usd"`
}

func (r *Run) cost(now, end time.Time) Cost {
	c := Cost{Allocated: r.allocation(now), Basis: scale.BasisPrices, Source: r.Spec.Prices.Source}
	if a := r.Spec.Allowance; a != nil {
		c.Basis, c.Source = scale.BasisAllowance, a.Source
	}
	if bill := r.bill(); bill != nil && !r.Closed.IsZero() && bill.At.After(end) {
		grown := *bill.USD - *r.Spend[0].USD
		c.Measured = &grown
	}
	return c
}

// Evidence has only observations. The specification is never a part of it, except
// the allocated cost with its origin: a
// value that nobody observed is in Missing.
type Evidence struct {
	Run       string    `json:"run"`
	Verdict   Verdict   `json:"verdict"`
	Simulated bool      `json:"simulated"`
	Template  Template  `json:"template"`
	Started   time.Time `json:"started"`
	Closed    time.Time `json:"closed,omitzero"`

	Image     *ImageCheck      `json:"image"`
	Facts     []platform.Facts `json:"facts"`
	Cases     []Case           `json:"cases"`
	Spend     []Spend          `json:"spend"`
	Cost      Cost             `json:"cost"`
	Resources []*Entry         `json:"resources"`
	Pauses    []Pause          `json:"pauses"`

	Missing  []string  `json:"missing"`
	Problems []Problem `json:"problems"`
}

// factProblems compares the newest facts of an app with the verified image.
func (r *Run) factProblems(app string) (problems []string) {
	add := func(format string, args ...any) {
		problems = append(problems, "app "+app+": "+fmt.Sprintf(format, args...))
	}
	f := platform.Facts{}
	for _, x := range r.Facts {
		if x.App == app {
			f = x
		}
	}
	if m := reported.FindStringSubmatch(f.Image); r.Image == nil || m == nil || m[1] != r.Image.Digest || platform.Shown(f.Image) != platform.Shown(r.Spec.Image) {
		add("the platform does not confirm the digest of the image")
	}
	for _, v := range []struct{ name, value string }{
		{"region", f.Region}, {"runtime", f.Runtime}, {"cpu", f.CPU}, {"memory", f.Memory}, {"volume", f.Volume},
	} {
		if v.value == "" {
			add("the %s is not observed", v.name)
		}
	}
	if f.Region != "" && f.Region != r.Spec.Region {
		add("the region is %s, and not %s", f.Region, r.Spec.Region)
	}
	return problems
}

// Evidence checks everything again, and says what is missing.
func (s *Session) Evidence() (*Evidence, error) {
	r, err := s.Read()
	if err != nil {
		return nil, err
	}
	e := &Evidence{
		Run: r.ID, Simulated: r.Simulated, Template: r.Spec.Template, Started: r.Started, Closed: r.Closed,
		Image: r.Image, Facts: r.Facts, Cases: r.Cases, Spend: r.Spend, Resources: r.Entries, Pauses: r.Pauses,
		Problems: r.Problems,
	}
	add := func(format string, args ...any) { e.Missing = append(e.Missing, fmt.Sprintf(format, args...)) }
	if r.Image == nil {
		add("the image is not verified")
	}
	apps := 0
	var last time.Time
	for _, x := range r.Entries {
		if x.Kind == platform.App && x.ID != "" {
			apps++
			e.Missing = append(e.Missing, r.factProblems(x.ID)...)
		}
		if x.GoneAt.After(last) {
			last = x.GoneAt
		}
	}
	if apps == 0 {
		add("no app was observed")
	}
	for _, name := range Cases(r.Spec.Template) {
		passed, failed := false, false
		for _, c := range r.Cases {
			passed = passed || c.Name == name && c.Pass
			failed = failed || c.Name == name && !c.Pass
		}
		// A later success never hides a failure.
		if failed {
			add("case %s: failed", name)
		} else if !passed {
			add("case %s: not run", name)
		}
	}
	for _, i := range r.Inventories {
		if doubt := i.doubt(); doubt != "" {
			add("the newest list of the kind %s: %s", i.Kind, doubt)
		}
	}
	if r.Spec.Template == Scale {
		if r.Spec.Data < scaleGoal {
			add("scale: the goal is %v, and this run has at most %v", scaleGoal, r.Spec.Data)
		}
		report, err := scale.OpenReport(s.ScaleDir())
		if err != nil {
			return nil, err
		}
		for _, m := range report.Missing() {
			add("scale: %s", m)
		}
	}
	if r.Closed.IsZero() {
		add("the run is not closed, so resources can still exist")
	}
	// A run that started without a bill does not need one at the end.
	if e.Cost = r.cost(s.now(), last); len(r.Spend) > 0 && e.Cost.Measured == nil {
		add("the cost was not measured after the cleanup")
	}
	switch {
	case r.Simulated:
		e.Verdict = VerdictSimulated
	case len(e.Missing) > 0 || len(e.Problems) > 0:
		e.Verdict = VerdictIncomplete
	default:
		e.Verdict = VerdictComplete
	}
	return e, nil
}

// ownedAt refuses an observation of an app that the run did not own then.
func (r *Run) ownedAt(app string, at, now time.Time) error {
	e := r.byID(platform.App, app)
	if e == nil {
		return errors.New("the run does not own this app")
	}
	if at.Before(e.OwnedAt) || at.After(now.Add(skew)) || !e.DeletedAt.IsZero() && at.After(e.DeletedAt) {
		return errors.New("wrong time: the run did not own the app then")
	}
	return nil
}

// RecordFacts records what the platform says about an app.
func (s *Session) RecordFacts(f platform.Facts) error {
	return s.update(func(r *Run, now time.Time) error {
		if err := r.ownedAt(f.App, f.At, now); err != nil {
			return fmt.Errorf("facts: %w", err)
		}
		if err := checkText("facts: source", f.Source); err != nil {
			return err
		}
		for _, v := range []string{f.Image, f.Region, f.Runtime, f.CPU, f.Memory, f.Volume} {
			if v != "" {
				if err := checkText("facts", v); err != nil {
					return err
				}
			}
		}
		r.Facts = append(r.Facts, f)
		return nil
	})
}

// RecordCase records a result, and only the sum of its output.
func (s *Session) RecordCase(c Case, output []byte) error {
	c.SHA256, c.Bytes = fmt.Sprintf("%x", sha256.Sum256(output)), len(output)
	return s.update(func(r *Run, now time.Time) error {
		if cases := Cases(r.Spec.Template); !slices.Contains(cases, c.Name) {
			return fmt.Errorf("case: use one of: %s", strings.Join(cases, ", "))
		}
		if err := r.ownedAt(c.App, c.At, now); err != nil {
			return fmt.Errorf("case: %w", err)
		}
		if err := checkText("case: source", c.Source); err != nil {
			return err
		}
		r.Cases = append(r.Cases, c)
		return nil
	})
}
