package scale

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func newReport(t *testing.T) *Report { return reportOf(t, DefaultSpec()) }

func reportOf(t *testing.T, s Spec) *Report {
	t.Helper()
	r, err := NewReport(t.TempDir(), s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestReportFile(t *testing.T) {
	r := newReport(t)
	dir := r.dir
	if _, err := NewReport(dir, DefaultSpec()); err == nil {
		t.Error("a second run replaces the first")
	}
	if left := time.Until(r.Expires).Hours(); left > r.Spec.MaxHours || left < r.Spec.MaxHours-0.1 {
		t.Errorf("the run ends in %.1f hours, and max_hours is %.1f", left, r.Spec.MaxHours)
	}
	start := time.Now().Add(-time.Minute)
	record := func(p Phase) error {
		attempt, err := r.Begin(PhaseBackup)
		if err != nil {
			t.Fatal(err)
		}
		return r.Finish(attempt, p, nil)
	}
	if err := record(Phase{Name: PhaseBackup, Start: start, End: start.Add(2 * time.Second), Bytes: 10e6, Source: "test"}); err != nil {
		t.Fatal(err)
	}
	again, err := OpenReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	if again.Run != r.Run || len(again.Phases) != 1 || again.Phases[0].Speed() != 5e6 || !again.Expires.Equal(r.Expires) {
		t.Errorf("%+v", again)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*"))
	hidden, _ := filepath.Glob(filepath.Join(dir, ".*"))
	if len(files) != 2 || len(hidden) != 0 { // the report and its lock
		t.Errorf("files %q %q", files, hidden)
	}
	for name, p := range map[string]Phase{
		"other name":           {Name: PhaseReplay, Start: start, End: start, Source: "test"},
		"end before start":     {Name: PhaseBackup, Start: start, End: start.Add(-1), Source: "test"},
		"end in the future":    {Name: PhaseBackup, Start: start, End: time.Now().Add(time.Hour), Source: "test"},
		"no start":             {Name: PhaseBackup, End: start, Source: "test"},
		"no source of numbers": {Name: PhaseBackup, Start: start, End: start},
	} {
		if err := record(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := r.Begin("bakcup"); err == nil {
		t.Error("an unknown name is accepted")
	}
}

// good returns the report of a complete and correct run.
func good(t *testing.T) *Report {
	t.Helper()
	r := newReport(t)
	zero := time.Now().Add(-time.Hour).UTC()
	at := func(minutes int) time.Time { return zero.Add(time.Duration(minutes) * time.Minute) }
	size := r.Spec.Layout().Size()
	r.Manifest = "sum"
	for i, p := range []Phase{
		{Name: PhaseLoad, Start: at(0), End: at(5)},
		{Name: PhaseArchive, Start: at(5), End: at(6)},
		{Name: PhaseVerifySource, Start: at(6), End: at(8)},
		{Name: PhaseBackup, Start: at(8), End: at(12)},
		{Name: PhaseTransfer, Start: at(20), End: at(25)},
		{Name: PhaseReplay, Start: at(25), End: at(27)},
		{Name: PhaseReady, Start: at(20), End: at(28)},
		{Name: PhaseVerifyRestored, Start: at(28), End: at(30)},
	} {
		p.Attempt, p.Source = i+1, "test"
		r.Phases = append(r.Phases, p)
	}
	r.Source = &Result{Server: Server{SystemID: "1", Timeline: 1}, Size: size, Data: size, Manifest: "sum"}
	r.Restored = &Result{Server: Server{SystemID: "1", Timeline: 2}, Size: size, Data: size, Manifest: "sum"}
	r.Ready = &Server{SystemID: "1", Timeline: 2}
	r.Loss = &Loss{Lost: at(20), Backup: at(12), Confirmed: 100, Survived: 90, AfterBackup: 50, Missing: 10,
		Active: 2 * time.Minute, Window: 5 * time.Second}
	if err := r.update(func(fresh *Report) error {
		dir := fresh.dir
		*fresh = *r
		fresh.dir = dir
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := r.Missing(); len(got) != 0 {
		t.Fatalf("a complete report misses %q", got)
	}
	return r
}

// TestIncomplete shows that a run without a phase does not look complete.
func TestIncomplete(t *testing.T) {
	r := newReport(t)
	if got := r.Missing(); len(got) < len(phases)+3 {
		t.Errorf("a new report misses only %q", got)
	}
}

// TestMissing changes one part of a good report.
func TestMissing(t *testing.T) {
	phase := func(r *Report, name PhaseName) *Phase {
		for i := range r.Phases {
			if r.Phases[i].Name == name {
				return &r.Phases[i]
			}
		}
		return nil
	}
	move := func(name PhaseName, start, end time.Duration) func(*Report) {
		return func(r *Report) {
			p := phase(r, name)
			p.Start, p.End = p.Start.Add(start), p.End.Add(end)
		}
	}
	const m = time.Minute
	for name, c := range map[string]struct {
		change func(*Report)
		want   string
	}{
		"failed phase":            {func(r *Report) { phase(r, PhaseBackup).Incomplete = true }, `"backup" is not measured`},
		"no manifest":             {func(r *Report) { r.Manifest = "" }, "manifest"},
		"source, other manifest":  {func(r *Report) { r.Source.Manifest = "x" }, "source: verified with a different manifest"},
		"copy, other manifest":    {func(r *Report) { r.Restored.Manifest = "x" }, "restored copy: verified with a different manifest"},
		"source not verified":     {func(r *Report) { r.Source = nil }, "source is not verified"},
		"copy not verified":       {func(r *Report) { r.Restored = nil }, "restored copy is not verified"},
		"problem in the source":   {func(r *Report) { r.Source.Problems = []string{"broken"} }, "source: broken"},
		"problem in the copy":     {func(r *Report) { r.Restored.Problems = []string{"broken"} }, "copy: broken"},
		"small source":            {func(r *Report) { r.Source.Data /= 2 }, "source: the measured size"},
		"small copy":              {func(r *Report) { r.Restored.Data /= 2 }, "restored copy: the measured size"},
		"same timeline":           {func(r *Report) { r.Restored.Server.Timeline = 1 }, "timeline"},
		"source has a newer one":  {func(r *Report) { r.Source.Server.Timeline = 2 }, "timeline"},
		"other system":            {func(r *Report) { r.Restored.Server.SystemID = "2" }, "different database"},
		"no server was ready":     {func(r *Report) { r.Ready = nil }, "ready: "},
		"the source was ready":    {func(r *Report) { r.Ready.Timeline = 1 }, "ready: this is not a restored copy"},
		"other server was ready":  {func(r *Report) { r.Ready.SystemID = "2" }, "ready: this is a different database"},
		"copy restored again":     {func(r *Report) { r.Restored.Server.Timeline = 3 }, "ready: the verified copy"},
		"no loss":                 {func(r *Report) { r.Loss = nil }, "loss of writes"},
		"empty loss":              {func(r *Report) { r.Loss = &Loss{} }, "no confirmed order"},
		"loss for another backup": {func(r *Report) { r.Loss.Backup = r.Loss.Backup.Add(-m) }, "different backup"},
		"loss at another time":    {func(r *Report) { r.Loss.Lost = r.Loss.Lost.Add(m / 2) }, "does not start at the volume loss"},

		"source verified during the load": {move(PhaseVerifySource, -2*m, 0), "order"},
		"source verified after the loss":  {move(PhaseVerifySource, 15*m, 15*m), "order"},
		"archive before the load":         {move(PhaseArchive, -2*m, 0), "order"},
		"archive after the loss":          {move(PhaseArchive, 0, 15*m), "order"},
		"transfer after ready, no replay": {func(r *Report) {
			move(PhaseTransfer, 0, 4*m)(r)
			phase(r, PhaseReplay).Incomplete = true
			r.Skipped[PhaseReplay] = "no log"
		}, "order"},
		"backup before the load":     {move(PhaseBackup, -5*m, 0), "order"},
		"backup after the loss":      {move(PhaseBackup, 0, 10*m), "order"},
		"transfer before the loss":   {move(PhaseTransfer, -m, 0), "order"},
		"replay during the transfer": {move(PhaseReplay, -m, 0), "order"},
		"ready before the replay":    {move(PhaseReplay, 0, 2*m), "order"},
		"copy verified before ready": {move(PhaseVerifyRestored, -m, 0), "order"},
	} {
		r := good(t)
		c.change(r)
		if got := strings.Join(r.Missing(), "\n"); !strings.Contains(got, c.want) {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
	// A phase that nobody can skip stays necessary in a changed file.
	r := good(t)
	phase(r, PhaseReady).Incomplete = true
	r.Skipped[PhaseReady] = "no time"
	if got := r.Missing(); len(got) == 0 {
		t.Error("a skipped phase ready passes")
	}
}

// TestNewAttempt shows that the start of a new attempt removes the old result,
// so a failure or a crash cannot hide behind it.
func TestNewAttempt(t *testing.T) {
	for _, name := range phases {
		r := good(t)
		attempt, err := r.Begin(name)
		if err != nil {
			t.Fatal(err)
		}
		disk, err := OpenReport(r.dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Join(disk.Missing(), "\n"); !strings.Contains(got, `"`+string(name)+`" is not measured`) {
			t.Errorf("%s: a new attempt keeps the old result: %q", name, got)
		}
		if (disk.Source == nil) != (name == PhaseVerifySource || name == PhaseLoad) ||
			(disk.Restored == nil) != (name == PhaseVerifyRestored || name == PhaseLoad) ||
			(disk.Ready == nil) != (name == PhaseReady || name == PhaseLoad) ||
			(disk.Loss == nil) != (name == PhaseVerifyRestored || name == PhaseLoad || name == PhaseBackup) ||
			(disk.Manifest == "") != (name == PhaseLoad) {
			t.Errorf("%s: wrong evidence after the start: %+v", name, disk)
		}
		// An older attempt cannot replace a newer one.
		if _, err := disk.Begin(name); err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if err := r.Finish(attempt, Phase{Name: name, Start: now, End: now, Source: "test"}, func(r *Report) { r.Manifest = "old" }); err == nil {
			t.Errorf("%s: an old attempt replaces a newer one", name)
		}
		if disk, _ = OpenReport(r.dir); disk.Manifest == "old" {
			t.Errorf("%s: an old attempt changes the evidence", name)
		}
	}
}

func TestSkip(t *testing.T) {
	r := newReport(t)
	for _, name := range phases {
		allowed := name == PhaseArchive || name == PhaseTransfer || name == PhaseReplay
		if err := r.Skip(0, name, "not possible here"); (err == nil) != allowed {
			t.Errorf("skip of %q: %v", name, err)
		}
	}
	if err := r.Skip(0, PhaseArchive, " "); err == nil {
		t.Error("a phase without a reason is accepted")
	}
	attempt, err := r.Begin(PhaseReplay)
	if err != nil {
		t.Fatal(err)
	}
	if r.Skipped[PhaseReplay] != "" {
		t.Error("the old reason stays after a new attempt")
	}
	if err := r.Skip(0, PhaseReplay, "it failed"); err == nil {
		t.Error("a reason hides a failed attempt")
	}
	// The attempt itself can find that there is nothing to measure.
	if err := r.Skip(attempt, PhaseReplay, "nothing to replay"); err != nil || r.Skipped[PhaseReplay] == "" {
		t.Error(err)
	}
}

// TestCleanup shows that the cleanup never lists a resource of somebody else,
// and never forgets one that perhaps exists.
func TestCleanup(t *testing.T) {
	r := reportOf(t, small())
	for name, resource := range map[string]Resource{
		"foreign name":        {Kind: "app", ID: "1", Name: "production"},
		"name of another run": {Kind: "app", ID: "1", Name: "scale-20200101-000000-aaaaaa-db"},
		"longer run name":     {Kind: "app", ID: "1", Name: r.Run + "x-db"},
		"only the run":        {Kind: "app", ID: "1", Name: r.Run + "-"},
		"no kind":             {ID: "1", Name: r.Run + "-db"},
		"line in the name":    {Kind: "app", ID: "1", Name: r.Run + "-db\nx"},
		"line in the kind":    {Kind: "app\nx", ID: "1", Name: r.Run + "-db"},
		"escape in the kind":  {Kind: "app\x1b[2K", ID: "1", Name: r.Run + "-db"},
		"space in the kind":   {Kind: " app", ID: "1", Name: r.Run + "-db"},
	} {
		if err := r.Plan(resource.Kind, resource.Name); err == nil {
			t.Errorf("%s: planned", name)
		}
		if err := r.Own(resource); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	app := Resource{Kind: "app", ID: "1", Name: r.Run + "-db"}
	zone := Resource{Kind: "zone", ID: "2", Name: r.Run + "-backup"}
	if err := r.Own(app); err == nil || !strings.Contains(err.Error(), "plan") {
		t.Errorf("a resource without a plan: %v", err)
	}
	for _, resource := range []Resource{app, zone} {
		if err := r.Plan(resource.Kind, resource.Name); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Plan(app.Kind, app.Name); err == nil {
		t.Error("a second creation can use the same name")
	}
	owned, unknown, err := r.Cleanup()
	if err != nil || len(owned) != 0 || len(unknown) != 2 {
		t.Errorf("before the creation: %v, %v, %v", owned, unknown, err)
	}
	for _, id := range badIDs {
		if err := r.Own(Resource{Kind: "app", ID: id, Name: app.Name}); err == nil {
			t.Errorf("the ID %q is accepted", id)
		}
	}
	// A repeated request can create two resources with the same name.
	twin := Resource{Kind: "app", ID: "3", Name: app.Name}
	for _, resource := range []Resource{app, app, twin} {
		if err := r.Own(resource); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Own(Resource{Kind: "zone", ID: "2", Name: app.Name}); err == nil {
		t.Error("the kind does not fit the plan")
	}
	owned, unknown, err = r.Cleanup()
	if err != nil || len(owned) != 2 || owned[0] != twin || owned[1] != app || len(unknown) != 1 || unknown[0] != (Resource{Kind: "zone", Name: zone.Name}) {
		t.Errorf("got %v, %v, %v", owned, unknown, err)
	}
	// Somebody changes the file by hand.
	for _, bad := range []Resource{
		{Kind: "app", ID: "9", Name: "production"},
		{Kind: "app", ID: "9\napp\t10", Name: app.Name},
		{Kind: "app", Name: app.Name},
	} {
		changed := *r
		changed.Resources = append(slices.Clone(r.Resources), bad)
		if owned, unknown, err := changed.Cleanup(); err == nil || owned != nil || unknown != nil {
			t.Errorf("a report with %+v gives %v, %v", bad, owned, unknown)
		}
	}
}

// badIDs can change the list of the cleanup, or hide a part of it.
var badIDs = []string{"", "?", " ", " 1", "1 ", "1\n2", "1\t2", "1\r2", "1\x00", "\x1b[2K1", "1\x7f", "1\u0085", "1\u2028", "1\u202e2", "1\xff"}

// TestPlanNeedsBudget shows that a run without a checked budget cannot lead to a
// resource, also after a change of its file.
func TestPlanNeedsBudget(t *testing.T) {
	r := reportOf(t, small())
	if e := r.Estimate; !e.Checked || e.Cost == nil || *e.Cost <= 0 {
		t.Errorf("the estimate of a platform run: %+v", e)
	}
	if err := r.Plan("app", r.Run+"-db"); err != nil {
		t.Fatal(err)
	}
	estimated := reportOf(t, allowed(small()))
	if e := estimated.Estimate; !e.Checked || e.Basis != BasisAllowance || *e.Cost != 40 {
		t.Errorf("the estimate with an allowance: %+v", e)
	}
	if err := estimated.Plan("app", estimated.Run+"-db"); err != nil {
		t.Fatal(err)
	}
	local := newReport(t)
	if e := local.Estimate; e.Checked || e.Cost != nil {
		t.Errorf("the estimate of a local run: %+v", e)
	}
	largeLocal := large()
	largeLocal.Region, largeLocal.Runtime = localRegion, localRuntime
	for name, c := range map[string]struct {
		r      *Report
		change func(*Report)
	}{
		"local":                  {local, func(*Report) {}},
		"local, marked":          {local, func(r *Report) { r.Estimate.Checked = true }},
		"local, renamed":         {local, func(r *Report) { r.Estimate.Checked, r.Spec.Region, r.Spec.Runtime = true, "DE", "magic-containers" }},
		"local with a budget":    {reportOf(t, largeLocal), func(*Report) {}},
		"platform, not checked":  {reportOf(t, small()), func(r *Report) { r.Estimate.Checked = false }},
		"local with allowance":   {reportOf(t, allowed(largeLocal)), func(*Report) {}},
		"allowance taken":        {reportOf(t, allowed(small())), func(r *Report) { r.Spec.Budget.Allowance = nil }},
		"allowance removed":      {reportOf(t, allowed(small())), func(r *Report) { r.Spec.Budget.Allowance.Source = "" }},
		"platform, budget taken": {reportOf(t, small()), func(r *Report) { r.Spec.Budget = nil }},
	} {
		if err := c.r.update(func(r *Report) error { c.change(r); return nil }); err != nil {
			t.Fatal(err)
		}
		if err := c.r.Plan("app", c.r.Run+"-db"); err == nil || !strings.Contains(err.Error(), "budget") {
			t.Errorf("%s: %v", name, err)
		}
		if disk, err := OpenReport(c.r.dir); err != nil || len(disk.Planned) != 0 {
			t.Errorf("%s: planned %v, %v", name, disk.Planned, err)
		}
	}
}

// TestFound shows that a person can record a resource without a plan, and only
// one of this run.
func TestFound(t *testing.T) {
	r := newReport(t) // Also a local run, because the cleanup must always work.
	good := Resource{Kind: "volume", ID: "7", Name: r.Run + "-db"}
	for name, resource := range map[string]Resource{
		"foreign name":        {Kind: "app", ID: "1", Name: "production"},
		"name of another run": {Kind: "app", ID: "1", Name: "scale-20200101-000000-aaaaaa-db"},
		"part of the run":     {Kind: "app", ID: "1", Name: r.Run[:20] + "-db"},
		"line in the kind":    {Kind: "app\nx", ID: "1", Name: r.Run + "-db"},
	} {
		if err := r.Found(resource, "the platform lists it"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, id := range badIDs {
		if err := r.Found(Resource{Kind: "app", ID: id, Name: good.Name}, "the platform lists it"); err == nil {
			t.Errorf("the ID %q is accepted", id)
		}
	}
	for _, reason := range []string{"", " ", "a\nb", "a\x1b[2K"} {
		if err := r.Found(good, reason); err == nil {
			t.Errorf("the reason %q is accepted", reason)
		}
	}
	for range 2 { // A repetition changes nothing.
		if err := r.Found(good, "the platform lists it"); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Found(Resource{Kind: "volume", ID: "7", Name: r.Run + "-other"}, "the platform lists it"); err == nil {
		t.Error("one ID has two names")
	}
	disk, err := OpenReport(r.dir)
	if err != nil {
		t.Fatal(err)
	}
	if owned, unknown, err := disk.Cleanup(); err != nil || len(owned) != 1 || owned[0] != good || len(unknown) != 0 || disk.Reason(good) == "" {
		t.Errorf("got %v, %v, %v", owned, unknown, err)
	}

	// A plan and a found resource stay different, also with the same name.
	r = reportOf(t, small())
	app := Resource{Kind: "app", ID: "7", Name: r.Run + "-db"}
	volume := Resource{Kind: "volume", ID: "7", Name: app.Name}
	if err := r.Plan(app.Kind, app.Name); err != nil {
		t.Fatal(err)
	}
	if err := r.Found(app, "the platform lists it"); err == nil || !strings.Contains(err.Error(), "own") {
		t.Errorf("a planned resource is found: %v", err)
	}
	if err := r.Own(app); err != nil {
		t.Fatal(err)
	}
	if err := r.Found(volume, "the platform lists it"); err != nil {
		t.Fatal(err)
	}
	if r.Reason(app) != "" || r.Reason(volume) == "" {
		t.Errorf("the reasons are %q and %q", r.Reason(app), r.Reason(volume))
	}
	if err := r.Plan(volume.Kind, volume.Name); err == nil {
		t.Error("a new creation can use the name of a found resource")
	}
}

// TestParallelUpdates shows that each change starts from the newest file.
func TestParallelUpdates(t *testing.T) {
	r := reportOf(t, small())
	var group sync.WaitGroup
	const n = 30
	for i := range n {
		mine, err := OpenReport(r.dir)
		if err != nil {
			t.Fatal(err)
		}
		group.Go(func() {
			if err := mine.Plan("app", r.Run+"-"+strings.Repeat("x", i+1)); err != nil {
				t.Error(err)
			}
			if _, err := mine.Begin(PhaseTransfer); err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	got, err := OpenReport(r.dir)
	if err != nil || len(got.Planned) != n || len(got.Phases) != n {
		t.Errorf("%d names and %d phases after %d changes each, %v", len(got.Planned), len(got.Phases), n, err)
	}
	attempts := map[int]bool{}
	for _, p := range got.Phases {
		attempts[p.Attempt] = true
	}
	if len(attempts) != n {
		t.Errorf("%d different attempts", len(attempts))
	}
}

func TestRestoreLog(t *testing.T) {
	log, err := os.ReadFile("testdata/restore.log")
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	got, err := PhasesFromLog(string(log), started)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	for i, want := range []struct {
		name    PhaseName
		seconds float64
	}{{PhaseTransfer, 90}, {PhaseReplay, 30.5}} {
		if got[i].Name != want.name || got[i].Seconds() != want.seconds || got[i].Source == "" {
			t.Errorf("got %+v, want %+v", got[i], want)
		}
	}
	if _, err := PhasesFromLog("nothing", started); err == nil {
		t.Error("a log without a restore is accepted")
	}
	if _, err := PhasesFromLog(string(log), started.Add(time.Hour)); err == nil {
		t.Error("a restore from before the start is accepted")
	}
}
