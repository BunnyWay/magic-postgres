package ownership

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const writers = 4

// options uses long limits. A test of a hanging server makes them short.
func options(d *double) Options {
	return Options{
		Connect: func() (Store, error) { return NewClient(d.config()) },
		Writers: writers, Rounds: 2,
		Limits: Limits{Requests: 100, Time: time.Minute, Cleanup: 30 * time.Second, Request: 10 * time.Second},
	}
}

func mustRun(t *testing.T, o Options) Report {
	t.Helper()
	report, err := Run(t.Context(), o)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func find(t *testing.T, r Report, name string) Check {
	t.Helper()
	for _, c := range r.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in\n%s", name, r)
	return Check{}
}

func TestStrictServer(t *testing.T) {
	d := startDouble(t, &double{gate: writers})
	o := options(d)
	r := mustRun(t, o)
	if !r.Observed() || r.Cleanup.State != Clean {
		t.Fatalf("not observed:\n%s", r)
	}
	for _, c := range r.Checks {
		if c.Verdict != Pass {
			t.Errorf("%+v", c)
		}
	}
	if keys := d.keys(); len(keys) != 0 {
		t.Errorf("left %v", keys)
	}
	if n := len(d.log("")); n != r.Requests || n > o.Planned() {
		t.Errorf("server saw %d requests, report %d, plan %d", n, r.Requests, o.Planned())
	}
	if c := find(t, r, CheckCreateRace); c.Overlap != writers {
		t.Errorf("overlap %d, want %d", c.Overlap, writers)
	}
}

// TestRecordedBunnyBehaviour uses the behaviour that test/s3 records: parallel
// creates all succeed, and a PUT does not support If-Match.
func TestRecordedBunnyBehaviour(t *testing.T) {
	d := startDouble(t, &double{gate: writers, racy: true, noIfMatch: true})
	r := mustRun(t, options(d))
	for name, want := range map[string]Verdict{
		CheckCreate: Pass, CheckCreateRace: Fail, CheckUpdate: NotSupported, CheckUpdateRace: NotSupported,
		CheckRead: Pass, CheckList: Pass,
	} {
		if c := find(t, r, name); c.Verdict != want {
			t.Errorf("%+v, want %v", c, want)
		}
	}
	if r.Observed() || r.Cleanup.State != Clean || len(d.keys()) != 0 {
		t.Fatalf("observed %v, left %v\n%s", r.Observed(), d.keys(), r)
	}
}

func TestDefectsFailClosed(t *testing.T) {
	answer := func(method, part string, status int, code string) func(http.ResponseWriter, *http.Request, string, func()) bool {
		return func(w http.ResponseWriter, r *http.Request, key string, _ func()) bool {
			if r.Method != method || !strings.Contains(key, part) || r.Header.Get("If-Match")+r.Header.Get("If-None-Match") == "" {
				return false
			}
			refuse(w, status, code)
			return true
		}
	}
	for name, c := range map[string]struct {
		double *double
		check  string
		want   Verdict
	}{
		"If-None-Match ignored":           {&double{ignoreIfNoneMatch: true}, CheckCreate, Fail},
		"If-None-Match ignored in a race": {&double{ignoreIfNoneMatch: true}, CheckCreateRace, Fail},
		"If-Match ignored":                {&double{ignoreIfMatch: true}, CheckUpdate, Fail},
		"If-Match race":                   {&double{racy: true}, CheckUpdateRace, Fail},
		"create not implemented":          {&double{intercept: answer("PUT", "", 501, "NotImplemented")}, CheckCreate, NotSupported},
		"create denied":                   {&double{intercept: answer("PUT", "", 403, "AccessDenied")}, CheckCreate, Inconclusive},
		"server error":                    {&double{intercept: answer("PUT", "", 500, "InternalError")}, CheckCreate, Inconclusive},
		"nobody wins":                     {&double{intercept: answer("PUT", "create-race", 412, "")}, CheckCreateRace, Fail},
		"update never works":              {&double{intercept: answer("PUT", "update", 412, "")}, CheckUpdate, Fail},
		"refused but written": {&double{intercept: func(w http.ResponseWriter, r *http.Request, _ string, commit func()) bool {
			if r.Header.Get("If-None-Match") == "" {
				return false
			}
			commit()
			refuse(w, 412, "PreconditionFailed")
			return true
		}}, CheckCreate, Fail},
		"stale write refused but written": {&double{intercept: func() func(http.ResponseWriter, *http.Request, string, func()) bool {
			var n atomic.Int32
			return func(w http.ResponseWriter, r *http.Request, key string, commit func()) bool {
				if r.Header.Get("If-Match") == "" || !strings.HasSuffix(key, "-update") || n.Add(1) != 2 {
					return false
				}
				commit()
				refuse(w, 412, "PreconditionFailed")
				return true
			}
		}()}, CheckUpdate, Fail},
		"If-Match creates an object": {&double{intercept: func(w http.ResponseWriter, r *http.Request, key string, commit func()) bool {
			if r.Header.Get("If-Match") == "" || !strings.Contains(key, "absent") {
				return false
			}
			commit()
			w.Header().Set("ETag", `"x"`)
			return true
		}}, CheckUpdate, Fail},
		"no ETag": {&double{intercept: func(w http.ResponseWriter, r *http.Request, _ string, commit func()) bool {
			if r.Method != "PUT" {
				return false
			}
			commit()
			return true
		}}, CheckUpdate, Fail},
		"constant ETag": {&double{intercept: func(w http.ResponseWriter, r *http.Request, key string, commit func()) bool {
			if r.Method != "PUT" {
				return false
			}
			commit()
			w.Header().Set("ETag", `"same"`)
			return true
		}}, CheckUpdate, Fail},
		"read with a different body": {&double{readBody: "other"}, CheckRead, Fail},
		"read with a different ETag": {&double{readETag: `"other"`}, CheckRead, Fail},
		"old read":                   {&double{seen: func(_ string, v [][]byte) [][]byte { return v[:max(len(v)-1, min(len(v), 1))] }}, CheckRead, Fail},
		"late read":                  {&double{seen: func(_ string, v [][]byte) [][]byte { return nil }}, CheckRead, Fail},
		"late list": {&double{page: func(p *doublePage) {
			if p.IsTruncated == "false" && len(p.Contents) > 0 {
				p.Contents = p.Contents[:len(p.Contents)-1]
			}
		}}, CheckList, Fail},
		"list ignores the page size": {&double{page: func(p *doublePage) {
			if len(p.Contents) == 2 {
				p.Contents = append(p.Contents, p.Contents[0])
			}
		}}, CheckList, Fail},
		"list cut to one page": {&double{page: func(p *doublePage) { p.IsTruncated, p.NextContinuationToken = "false", "" }}, CheckList, Fail},
		"list repeats a page": {&double{page: func(p *doublePage) {
			if len(p.Contents) > 0 {
				p.IsTruncated, p.NextContinuationToken = "true", "!"
			}
		}}, CheckList, Fail},
		"list without a token": {&double{page: func(p *doublePage) { p.NextContinuationToken = "" }}, CheckList, Inconclusive},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := c.double
			d.gate = writers
			if name == "If-None-Match ignored" { // the race has its own case
				d.gate = 0
			}
			r := mustRun(t, options(startDouble(t, d)))
			if got := find(t, r, c.check); got.Verdict != c.want || got.Reason == "" {
				t.Errorf("got %+v, want %v", got, c.want)
			}
			if r.Observed() {
				t.Errorf("observed:\n%s", r)
			}
		})
	}
}

// TestUncertainWrite covers a write that S3 stores without an answer, and a
// write that S3 stores after the client left.
func TestUncertainWrite(t *testing.T) {
	for name, late := range map[string]bool{"stored, no answer": false, "stored late": true} {
		for _, target := range []string{"-create", "-create-race-0"} {
			t.Run(name+target, func(t *testing.T) {
				t.Parallel()
				stored := make(chan struct{}, 100)
				d := startDouble(t, &double{intercept: func(_ http.ResponseWriter, r *http.Request, key string, commit func()) bool {
					if r.Method != "PUT" || !strings.HasSuffix(key, target) {
						return false
					}
					if !late {
						commit()
					}
					<-r.Context().Done()
					if late {
						commit()
					}
					stored <- struct{}{}
					return true
				}})
				o := options(d)
				o.Limits.Request = time.Second
				r := mustRun(t, o)
				check := CheckCreate
				if strings.Contains(target, "race") {
					check = CheckCreateRace
				}
				if c := find(t, r, check); c.Verdict != Inconclusive {
					t.Errorf("%+v", c)
				}
				if r.Observed() || r.Cleanup.State != CleanupUncertain || len(r.Cleanup.Recheck) != 1 {
					t.Errorf("observed %v, cleanup %+v", r.Observed(), r.Cleanup)
				}
				<-stored
			})
		}
	}
}

// TestJudgeRace also shows that an unknown writer never hides a proven defect.
func TestJudgeRace(t *testing.T) {
	at := time.Now()
	result := func(o Outcome, from, to int) Result {
		return Result{Outcome: o, Sent: at.Add(time.Duration(from) * time.Second), Answered: at.Add(time.Duration(to) * time.Second)}
	}
	win, lose, unknown := result(Done, 0, 9), result(PreconditionFailed, 0, 9), result(Unknown, 0, 9)
	noTimes := Result{Outcome: PreconditionFailed}
	for name, c := range map[string]struct {
		results []Result
		want    Verdict
		overlap int
	}{
		"one winner":               {[]Result{lose, win, lose}, Pass, 3},
		"one winner, conflict":     {[]Result{result(Conflict, 0, 9), win}, Pass, 2},
		"two winners":              {[]Result{win, win, lose}, Fail, 3},
		"two winners, one unknown": {[]Result{win, unknown, win}, Fail, 3},
		"one winner, one unknown":  {[]Result{win, unknown, lose}, Inconclusive, 3},
		"not sent":                 {[]Result{win, {Outcome: NotSent}}, Inconclusive, 1},
		"missing":                  {[]Result{win, result(Missing, 0, 9)}, Inconclusive, 2},
		"unsupported":              {[]Result{result(Unsupported, 0, 9), result(Unsupported, 0, 9)}, NotSupported, 2},
		"no winner":                {[]Result{lose, lose}, Fail, 2},
		"no writers":               {nil, Inconclusive, 0},
		"one after the other":      {[]Result{result(Done, 0, 1), result(PreconditionFailed, 2, 3)}, Inconclusive, 1},
		"touching":                 {[]Result{result(Done, 0, 1), result(PreconditionFailed, 1, 2)}, Inconclusive, 1},
		"winner was alone":         {[]Result{result(Done, 0, 1), result(PreconditionFailed, 2, 9), result(PreconditionFailed, 2, 9)}, Inconclusive, 1},
		"no times":                 {[]Result{{Outcome: Done}, noTimes}, Inconclusive, 0},
	} {
		if _, verdict, _, overlap := judgeRace(c.results); verdict != c.want || overlap != c.overlap {
			t.Errorf("%s: got %v, overlap %d", name, verdict, overlap)
		}
	}
}

// TestReasons covers defects that a second rule would also find, with a less
// exact reason.
func TestReasons(t *testing.T) {
	sameETag := &double{intercept: func(w http.ResponseWriter, r *http.Request, _ string, commit func()) bool {
		if r.Method != "PUT" {
			return false
		}
		commit()
		w.Header().Set("ETag", `"same"`)
		return true
	}}
	largePage := &double{page: func(p *doublePage) {
		if len(p.Contents) == 2 {
			p.Contents = append(p.Contents, p.Contents[0])
		}
	}}
	loop := &double{page: func(p *doublePage) {
		if len(p.Contents) > 0 {
			p.IsTruncated, p.NextContinuationToken = "true", "!"
		}
	}}
	for _, c := range []struct {
		double        *double
		check, reason string
	}{
		{sameETag, CheckUpdate, "an update did not change the ETag"},
		{largePage, CheckList, "a page is larger than its limit"},
		{loop, CheckList, "a page leads to itself"},
	} {
		c.double.gate = writers
		if got := find(t, mustRun(t, options(startDouble(t, c.double))), c.check); got.Reason != c.reason {
			t.Errorf("got %q, want %q", got.Reason, c.reason)
		}
	}
}

// TestRequestLimit tests the counter alone, because Run refuses a limit that is
// smaller than the plan.
func TestRequestLimit(t *testing.T) {
	d := startDouble(t, &double{})
	r := &run{Options: options(d), prefix: "x", allowed: 1}
	if got := r.put(t.Context(), "a", nil, Always()); got.Outcome != Done {
		t.Fatalf("first: %+v", got)
	}
	if got := r.put(t.Context(), "b", nil, Always()); got.Outcome != NotSent || r.requests != 1 || len(d.log("")) != 1 {
		t.Fatalf("second: %+v, %d requests", got, len(d.log("")))
	}
}

func TestCleanupDeletesOnlyOwnObjects(t *testing.T) {
	var foreign string
	var once sync.Once
	d := startDouble(t, &double{gate: writers})
	d.write("customer-object", []byte("keep"))
	d.intercept = func(_ http.ResponseWriter, r *http.Request, key string, _ func()) bool {
		// Another program writes under the prefix of this run.
		if r.Method == "PUT" && strings.HasSuffix(key, "-create") {
			once.Do(func() {
				foreign = key + "-foreign"
				d.write(foreign, []byte("keep"))
			})
		}
		return false
	}
	r := mustRun(t, options(d))
	if got, want := d.keys(), []string{"customer-object", foreign}; !slices.Equal(got, want) {
		t.Fatalf("left %v, want %v", got, want)
	}
	if r.Cleanup.State != CleanupIncomplete || r.Cleanup.Foreign != 1 || r.Observed() {
		t.Fatalf("%+v", r.Cleanup)
	}
	for _, request := range d.log("DELETE") {
		if !strings.HasPrefix(request, "DELETE "+r.Prefix) {
			t.Errorf("deleted %s", request)
		}
	}
}

func TestCleanupReportsWhatStays(t *testing.T) {
	d := startDouble(t, &double{gate: writers, intercept: func(w http.ResponseWriter, r *http.Request, key string, _ func()) bool {
		if r.Method == "DELETE" && strings.HasSuffix(key, "-create") {
			refuse(w, 500, "InternalError")
			return true
		}
		return false
	}})
	r := mustRun(t, options(d))
	if r.Cleanup.State != CleanupIncomplete || !slices.Equal(r.Cleanup.Recheck, d.keys()) || len(d.keys()) != 1 || r.Observed() {
		t.Fatalf("cleanup %+v, left %v", r.Cleanup, d.keys())
	}
	if !strings.Contains(r.String(), d.keys()[0]) {
		t.Fatalf("the text does not name the object:\n%s", r)
	}
}

func TestCleanupAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	d := startDouble(t, &double{})
	d.intercept = func(_ http.ResponseWriter, r *http.Request, key string, _ func()) bool {
		if r.Method == "PUT" && strings.HasSuffix(key, "-update") {
			cancel()
		}
		return false
	}
	o := options(d)
	r, err := Run(ctx, o)
	if err != nil || r.Observed() {
		t.Fatalf("error %v\n%s", err, r)
	}
	if len(d.log("DELETE")) == 0 {
		t.Fatal("no cleanup")
	}
	if c := find(t, r, CheckList); c.Verdict != Inconclusive {
		t.Fatalf("%+v", c)
	}
}

func TestNoWriteWithoutProvenEmptyPrefix(t *testing.T) {
	for name, page := range map[string]func(*doublePage){
		"object exists": func(p *doublePage) { p.Contents = []doubleEntry{{"x"}} },
		"no answer":     func(p *doublePage) { p.IsTruncated = "" },
		"more pages":    func(p *doublePage) { p.IsTruncated, p.NextContinuationToken = "true", "x" },
	} {
		d := startDouble(t, &double{page: page})
		if r, err := Run(t.Context(), options(d)); err == nil || r.Observed() {
			t.Errorf("%s: error %v", name, err)
		}
		if n := len(d.log("")); n != 1 || len(d.log("GET")) != 1 {
			t.Errorf("%s: %v", name, d.log(""))
		}
	}
}

func TestLimitsAreRefusedBeforeTheFirstRequest(t *testing.T) {
	d := startDouble(t, &double{})
	for name, change := range map[string]func(*Options){
		"no client":            func(o *Options) { o.Connect = nil },
		"one writer":           func(o *Options) { o.Writers = 1 },
		"too many writers":     func(o *Options) { o.Writers = MaxWriters + 1 },
		"no round":             func(o *Options) { o.Rounds = 0 },
		"too many rounds":      func(o *Options) { o.Rounds = MaxRounds + 1 },
		"fewer than planned":   func(o *Options) { o.Limits.Requests = o.Planned() - 1 },
		"too many requests":    func(o *Options) { o.Limits.Requests = MaxRequests + 1 },
		"no time":              func(o *Options) { o.Limits.Time = 0 },
		"too much time":        func(o *Options) { o.Limits.Time = MaxTime + 1 },
		"no cleanup time":      func(o *Options) { o.Limits.Cleanup = 0 },
		"too much cleanup":     func(o *Options) { o.Limits.Cleanup = MaxTime + 1 },
		"no request time":      func(o *Options) { o.Limits.Request = 0 },
		"request over the run": func(o *Options) { o.Limits.Request = o.Limits.Time + 1 },
	} {
		o := options(d)
		change(&o)
		if _, err := Run(t.Context(), o); !errors.Is(err, ErrOptions) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if n := len(d.log("")); n != 0 {
		t.Fatalf("%d requests", n)
	}
}

// TestPlanIsTheUpperLimit uses a list with the most pages that the check
// accepts, and no early end of a race.
func TestPlanIsTheUpperLimit(t *testing.T) {
	d := startDouble(t, &double{gate: writers, page: func(p *doublePage) {
		if len(p.Contents) == 2 {
			p.Contents = p.Contents[:1]
			p.IsTruncated, p.NextContinuationToken = "true", p.Contents[0].Key
		}
	}})
	o := options(d)
	o.Limits.Requests = o.Planned()
	r := mustRun(t, o)
	if !r.Observed() || r.Requests > o.Planned() || r.Requests < o.Planned()-1 {
		t.Fatalf("%d of %d planned\n%s", r.Requests, o.Planned(), r)
	}
}

// deaf is a client that ignores its deadline and proves nothing.
type deaf struct{ calls *atomic.Int32 }

func (s deaf) Put(context.Context, string, []byte, Condition) Result { s.calls.Add(1); select {} }
func (s deaf) Get(context.Context, string) Result                    { s.calls.Add(1); select {} }
func (s deaf) Delete(context.Context, string) Result                 { s.calls.Add(1); select {} }
func (s deaf) List(context.Context, string, string, int) Result {
	s.calls.Add(1)
	return Result{Outcome: Done}
}

func TestTimeLimitHoldsForAnInjectedClient(t *testing.T) {
	var calls atomic.Int32
	o := options(nil)
	o.Connect = func() (Store, error) { return deaf{&calls}, nil }
	o.Limits.Time, o.Limits.Request, o.Limits.Cleanup = 300*time.Millisecond, 100*time.Millisecond, 300*time.Millisecond
	start := time.Now()
	r := mustRun(t, o)
	if spent := time.Since(start); spent > 10*time.Second {
		t.Errorf("took %v", spent)
	}
	if r.Observed() || r.Cleanup.State == Clean || int(calls.Load()) > o.Limits.Requests || int(calls.Load()) != r.Requests {
		t.Errorf("%d calls\n%s", calls.Load(), r)
	}
	for _, c := range r.Checks {
		if c.Verdict == Pass {
			t.Errorf("%+v", c)
		}
	}
}

func TestInjectedClientCannotConnect(t *testing.T) {
	o := options(nil)
	o.Connect = func() (Store, error) { return nil, errors.New("connect " + testKey) }
	if r, err := Run(t.Context(), o); err == nil || r.Observed() || strings.Contains(err.Error(), testKey) {
		t.Fatalf("%v", err)
	}
}

// TestAssess judges recorded checks without a server.
func TestAssess(t *testing.T) {
	good := func() Report {
		r := Report{Cleanup: Cleanup{State: Clean}}
		for _, name := range required {
			r.Checks = append(r.Checks, Check{Name: name, Verdict: Pass})
		}
		return r
	}
	if !good().Observed() {
		t.Fatal("a complete report is not accepted")
	}
	for name, change := range map[string]func(*Report){
		"empty":            func(r *Report) { *r = Report{} },
		"check missing":    func(r *Report) { r.Checks = r.Checks[1:] },
		"check twice":      func(r *Report) { r.Checks[0] = r.Checks[1] },
		"check added":      func(r *Report) { r.Checks = append(r.Checks, Check{Name: "other", Verdict: Pass}) },
		"not conclusive":   func(r *Report) { r.Checks[2].Verdict = Inconclusive },
		"not supported":    func(r *Report) { r.Checks[2].Verdict = NotSupported },
		"failed":           func(r *Report) { r.Checks[2].Verdict = Fail },
		"cleanup unknown":  func(r *Report) { r.Cleanup.State = CleanupUncertain },
		"cleanup not done": func(r *Report) { r.Cleanup = Cleanup{} },
	} {
		r := good()
		change(&r)
		if r.Observed() {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReportText(t *testing.T) {
	d := startDouble(t, &double{gate: writers, intercept: func(w http.ResponseWriter, r *http.Request, key string, _ func()) bool {
		if strings.HasSuffix(key, "-create") && r.Method == "PUT" {
			refuse(w, 400, testKey+testZone)
			return true
		}
		return false
	}})
	var announced string
	o := options(d)
	o.Started = func(prefix string) {
		announced = prefix
		if len(d.log("PUT")) != 0 {
			t.Error("the prefix came after the first write")
		}
	}
	r := mustRun(t, o)
	if announced == "" || announced != r.Prefix {
		t.Errorf("announced %q, prefix %q", announced, r.Prefix)
	}
	for _, text := range []string{r.String(), fmt.Sprintf("%+v %#v", r, r)} {
		for _, secret := range []string{testKey, testZone, d.url, strings.TrimPrefix(d.url, "http://"), "AWS4"} {
			if strings.Contains(text, secret) {
				t.Errorf("the text contains %q:\n%s", secret, text)
			}
		}
	}
	for _, want := range []string{"not a guarantee", "not a lock", "not a fence", "400"} {
		if !strings.Contains(r.String(), want) {
			t.Errorf("no %q in\n%s", want, r)
		}
	}
	if second := mustRun(t, options(d)); second.Prefix == r.Prefix {
		t.Error("two runs share a prefix")
	}
}

// TestCleanupOfUncertainObjectThatStays: an object that is still there is worse
// than an object that can still arrive.
func TestCleanupOfUncertainObjectThatStays(t *testing.T) {
	d := startDouble(t, &double{gate: writers, intercept: func(w http.ResponseWriter, r *http.Request, key string, commit func()) bool {
		if !strings.HasSuffix(key, "-create") || r.Method == "GET" {
			return false
		}
		if r.Method == "PUT" {
			commit()
		}
		refuse(w, 500, "InternalError")
		return true
	}})
	r := mustRun(t, options(d))
	if r.Cleanup.State != CleanupIncomplete || !slices.Equal(r.Cleanup.Recheck, d.keys()) || len(d.keys()) != 1 {
		t.Fatalf("cleanup %+v, left %v", r.Cleanup, d.keys())
	}
}

func TestCleanupSkipsWritesThatWereNotSent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	d := startDouble(t, &double{})
	o := options(d)
	o.Started = func(string) { cancel() }
	r, err := Run(ctx, o)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(d.log("PUT")) + len(d.log("DELETE")); n != 0 || r.Cleanup.State != Clean || r.Observed() {
		t.Fatalf("%d requests, cleanup %+v", n, r.Cleanup)
	}
}

func TestTimeLimitHoldsForAHangingConnect(t *testing.T) {
	o := options(nil)
	o.Connect = func() (Store, error) { select {} }
	o.Limits.Request = 100 * time.Millisecond
	done := make(chan error, 1)
	go func() {
		_, err := Run(t.Context(), o)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNotEmpty) {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the run hangs")
	}
}
