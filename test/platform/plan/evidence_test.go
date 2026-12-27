package plan

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func facts(app string, at time.Time) platform.Facts {
	return platform.Facts{App: app, At: at, Source: "test", Image: testSpec(Sidecar).Image, Region: "DE",
		Runtime: "test", CPU: "1", Memory: "1 GiB", Volume: "5 GB"}
}

// finished is a real run, and not a simulation, with invented observations.
func finished(t *testing.T, change func(*rig)) *Evidence {
	return start(t, Sidecar).finish(change, 2)
}

// finish does all cases and the cleanup, and then records the measured costs.
func (r *rig) finish(change func(*rig), bills ...float64) *Evidence {
	r.t.Helper()
	name := r.app()
	app := platform.Resource{ID: "a1", Name: name}
	r.ok(r.RecordFacts(facts("a1", r.clock.Now())))
	for _, c := range Cases(Sidecar) {
		r.ok(r.RecordCase(Case{Name: c, App: "a1", Pass: true, At: r.clock.Now(), Source: "test"}, []byte("output")))
	}
	if change != nil {
		change(r)
	}
	r.ok(r.list(platform.App, "", true, app))
	r.ok(r.list(platform.Volume, "a1", true, platform.Resource{ID: "v1", Name: name + "-data"}))
	_, err := r.BeginDelete(platform.Volume, "v1")
	r.ok(err)
	r.ok(r.list(platform.Volume, "a1", true))
	_, err = r.BeginDelete(platform.App, "a1")
	r.ok(err)
	r.ok(r.list(platform.App, "", true))
	r.clock.Add(settle)
	r.empty()
	r.ok(r.Close())
	for _, usd := range bills {
		r.ok(r.spend(usd))
	}
	e, err := r.Evidence()
	r.ok(err)
	return e
}

func TestEvidence(t *testing.T) {
	good := finished(t, nil)
	if good.Verdict != VerdictComplete || len(good.Missing) > 0 {
		t.Errorf("%s: %q, %+v", good.Verdict, good.Missing, good.Problems)
	}

	for name, c := range map[string]struct {
		change func(*rig)
		want   string
	}{
		"other digest": {func(r *rig) {
			f := facts("a1", r.clock.Now())
			f.Image = platform.PublicRepository + ":v1@sha256:" + strings.Repeat("ab", 32)
			r.ok(r.RecordFacts(f))
		}, "digest"},
		"other place": {func(r *rig) {
			f := facts("a1", r.clock.Now())
			f.Image = strings.Replace(f.Image, platform.PublicRepository, "other/magic-postgres", 1)
			r.ok(r.RecordFacts(f))
		}, "digest"},
		"only a tag": {func(r *rig) {
			f := facts("a1", r.clock.Now())
			f.Image = platform.PublicRepository + ":latest"
			r.ok(r.RecordFacts(f))
		}, "digest"},
		"no memory": {func(r *rig) {
			f := facts("a1", r.clock.Now())
			f.Memory = ""
			r.ok(r.RecordFacts(f))
		}, "memory"},
		"other region": {func(r *rig) {
			f := facts("a1", r.clock.Now())
			f.Region = "SG"
			r.ok(r.RecordFacts(f))
		}, "region"},
		"failed, then passed": {func(r *rig) {
			r.ok(r.RecordCase(Case{Name: Cases(Sidecar)[0], App: "a1", At: r.clock.Now(), Source: "test"}, nil))
			r.ok(r.RecordCase(Case{Name: Cases(Sidecar)[0], App: "a1", Pass: true, At: r.clock.Now(), Source: "test"}, nil))
		}, "failed"},
	} {
		e := finished(t, c.change)
		if e.Verdict != VerdictIncomplete || !strings.Contains(strings.Join(e.Missing, "\n"), c.want) {
			t.Errorf("%s: %s, %q", name, e.Verdict, e.Missing)
		}
	}
}

// TestEvidenceIsNotTheSpec shows that wishes never become observations.
func TestEvidenceIsNotTheSpec(t *testing.T) {
	r := start(t, Sidecar)
	r.app()
	e, err := r.Evidence()
	r.ok(err)
	missing := strings.Join(e.Missing, "\n")
	for _, want := range append(Cases(Sidecar), "digest", "region", "runtime", "cpu", "memory", "volume", "not closed", "cost") {
		if !strings.Contains(missing, want) {
			t.Errorf("the evidence does not miss %q:\n%s", want, missing)
		}
	}
	text, err := json.Marshal(e)
	r.ok(err)
	for _, wish := range []string{"magic-test", "limit_usd", "work_hours", `"region":"DE"`} {
		if strings.Contains(string(text), wish) {
			t.Errorf("the evidence has %q from the specification", wish)
		}
	}
	if e.Verdict != VerdictIncomplete {
		t.Errorf("verdict %q", e.Verdict)
	}
}

func TestRecordRefusals(t *testing.T) {
	r := start(t, Sidecar)
	r.app()
	now := r.clock.Now()
	name := Cases(Sidecar)[0]
	for text, c := range map[string]Case{
		"unknown case": {Name: "x", App: "a1", At: now, Source: "test"},
		"other app":    {Name: name, App: "other", At: now, Source: "test"},
		"too early":    {Name: name, App: "a1", At: day, Source: "test"},
		"future":       {Name: name, App: "a1", At: now.Add(time.Hour), Source: "test"},
		"no source":    {Name: name, App: "a1", At: now},
	} {
		if err := r.RecordCase(c, nil); err == nil {
			t.Errorf("%s: no error", text)
		}
	}
	secret := facts("a1", now)
	secret.Runtime = "password=x"
	if err := r.RecordFacts(secret); err == nil {
		t.Error("a fact has a secret")
	}
	if err := r.RecordFacts(facts("other", now)); err == nil {
		t.Error("a fact of a different app")
	}
}

// TestReplacedVolume shows the normal way of a restore: this run deletes the
// volume, and the app gets a new one with the same name.
func TestReplacedVolume(t *testing.T) {
	r := start(t, Sidecar)
	name := r.app()
	_, err := r.BeginDelete(platform.Volume, "v1")
	r.ok(err)
	r.ok(r.list(platform.Volume, "a1", true, platform.Resource{ID: "v2", Name: name + "-data"}))
	if e := r.run().byID(platform.Volume, "v2"); e == nil || e.State != Owned {
		t.Errorf("wrong new volume %+v", e)
	}
	if p := r.run().Problems; len(p) > 0 {
		t.Errorf("a planned deletion is a problem: %+v", p)
	}
}

// TestGoal shows that a smaller scale run never counts as the proof for the goal.
func TestGoal(t *testing.T) {
	r := start(t, Scale)
	e, err := r.Evidence()
	r.ok(err)
	if !has(e.Missing, "the goal is 80.0 GB") {
		t.Errorf("the evidence hides the smaller size: %q", e.Missing)
	}
	// The free space of the volume is not negotiable.
	s := practical(Scale)
	s.Data, s.Volume, s.AllowLarge = scaleGoal, platform.MaxVolume*1e9, true
	if problems := s.Preflight(day, nil); !has(problems, "source_volume") {
		t.Errorf("a volume without enough free space is accepted: %q", problems)
	}
}
