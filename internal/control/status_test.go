package control

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var (
	now    = time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)
	at     = func(before time.Duration) Moment { return Moment{now.Add(-before)} }
	label  = "20261220-030000F"
	digest = strings.Repeat("AB:", 31) + "AB"
)

// healthy is a status with evidence for everything.
func healthy() Status {
	return Status{
		Taken: at(0), Database: DatabaseRunning, Postgres: "19.1",
		Extensions:  []string{"pg_cron 1.7", "postgis 3.6.1", "vector 0.8.1"},
		Backups:     BackupsOn,
		Encryption:  EncryptionOn,
		History:     HistoryComplete,
		Place:       Place{Zone: "shop-zone", BackupID: "app-1"},
		Storage:     Storage{State: StorageVerified, Looked: at(time.Hour)},
		Last:        Last{State: LastGood, Backup: label + "_20261224-030000I", Ended: at(12 * time.Hour)},
		Job:         Job{State: JobIdle, Next: at(-12 * time.Hour)},
		Changes:     Changes{State: ChangesCurrent},
		Gaps:        Gaps{State: GapsNone},
		Oldest:      Oldest{State: OldestKnown, At: at(108 * time.Hour), Backup: label},
		Owner:       OwnerSelf,
		Gates:       Gates{Restore: GateOn, Deletion: GateOn, Days: 14},
		Certificate: Certificate{State: CertificatePublic, Ends: at(-100 * time.Hour), Fingerprint: digest},
	}
}

func openGap() Gaps {
	return Gaps{State: GapsOpen, List: []Gap{{From: "000000010000000000000010", To: "000000010000000000000012", Found: at(time.Hour), Open: true}}}
}

func TestZeroStatusIsUnknown(t *testing.T) {
	var s Status
	if err := s.settle(); err != nil {
		t.Fatal(err)
	}
	if got := s.Protection(); got != ProtectionUnknown {
		t.Errorf("protection is %q", got)
	}
	content, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if text := string(content); strings.Contains(text, "null") || strings.Contains(text, `""`) || strings.Contains(text, "0001-") {
		t.Errorf("a value that nobody knows must say so: %s", text)
	}
	var fields map[string]any
	json.Unmarshal(content, &fields)
	for _, name := range []string{"last", "job", "changes", "gaps", "oldest", "certificate"} {
		if part, _ := fields[name].(map[string]any); part["state"] != "unknown" {
			t.Errorf("%s: %v", name, fields[name])
		}
	}
	if storage := fields["storage"].(map[string]any); storage["state"] != "unverified" || storage["looked"] != "unknown" {
		t.Errorf("storage: %v", storage)
	}
	if oldest := fields["oldest"].(map[string]any); oldest["at"] != "unknown" || oldest["why"] == nil {
		t.Errorf("oldest: %v", oldest)
	}
}

func TestStatusSurvivesTheWay(t *testing.T) {
	for name, s := range map[string]Status{"healthy": healthy(), "zero": {}} {
		if err := s.settle(); err != nil {
			t.Fatal(err)
		}
		content, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		var got Status
		if err := json.Unmarshal(content, &got); err != nil {
			t.Fatal(err)
		}
		if err := got.settle(); err != nil || !reflect.DeepEqual(got, s) {
			t.Errorf("%s: %v\n%+v\n%+v", name, err, got, s)
		}
	}
}

// A claim without evidence becomes unknown. It never becomes an error, because
// the customer needs the status most when something is wrong.
func TestClaimsNeedEvidence(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Status)
		oldest OldestState
		why    Why
		gaps   GapsState
		last   LastState
	}{
		"all evidence":           {func(*Status) {}, OldestKnown, "", GapsNone, LastGood},
		"nobody looked":          {func(s *Status) { s.Storage = Storage{} }, OldestUnknown, WhyStorage, GapsUnknown, LastGood},
		"S3 is away":             {func(s *Status) { s.Storage.State = StorageUnreadable }, OldestUnknown, WhyStorage, GapsUnknown, LastGood},
		"a look without a time":  {func(s *Status) { s.Storage.Looked = Moment{} }, OldestUnknown, WhyStorage, GapsUnknown, LastGood},
		"a look in the future":   {func(s *Status) { s.Storage.Looked = at(-time.Hour) }, OldestUnknown, WhyStorage, GapsUnknown, LastGood},
		"an old look":            {func(s *Status) { s.Storage.Looked = at(lookLasts + time.Second) }, OldestUnknown, WhyStorage, GapsUnknown, LastGood},
		"the oldest good look":   {func(s *Status) { s.Storage.Looked = at(lookLasts) }, OldestKnown, "", GapsNone, LastGood},
		"nobody looked for gaps": {func(s *Status) { s.Gaps = Gaps{} }, OldestUnknown, WhyGaps, GapsUnknown, LastGood},
		"only a date":            {func(s *Status) { s.Oldest.Backup = "" }, OldestUnknown, WhyEvidence, GapsNone, LastGood},
		"only a backup":          {func(s *Status) { s.Oldest.At = Moment{} }, OldestUnknown, WhyEvidence, GapsNone, LastGood},
		"a moment in the future": {func(s *Status) { s.Oldest.At = at(-time.Hour) }, OldestUnknown, WhyEvidence, GapsNone, LastGood},
		"the source is not sure": {func(s *Status) { s.Oldest = Oldest{} }, OldestUnknown, WhyEvidence, GapsNone, LastGood},
		"none, and S3 is away": {func(s *Status) {
			s.Storage = Storage{}
			s.Oldest = Oldest{State: OldestNone}
			s.Last = Last{State: LastNone}
		}, OldestUnknown, WhyStorage, GapsUnknown, LastUnknown},
		"none, and S3 proves it":  {func(s *Status) { s.Oldest = Oldest{State: OldestNone}; s.Last = Last{State: LastNone} }, OldestNone, "", GapsNone, LastNone},
		"last without a name":     {func(s *Status) { s.Last.Backup = "" }, OldestKnown, "", GapsNone, LastUnknown},
		"an open gap stays":       {func(s *Status) { s.Storage = Storage{}; s.Gaps = openGap() }, OldestUnknown, WhyStorage, GapsOpen, LastGood},
		"a restore before a gap":  {func(s *Status) { s.Gaps = openGap() }, OldestKnown, "", GapsOpen, LastGood},
		"none, but there is one":  {func(s *Status) { s.Gaps = openGap(); s.Gaps.State = GapsNone }, OldestKnown, "", GapsOpen, LastGood},
		"unknown, but one is old": {func(s *Status) { s.Gaps = openGap(); s.Gaps.List[0].Open = false; s.Gaps.State = GapsNone }, OldestKnown, "", GapsClosed, LastGood},
		"backups are off":         {func(s *Status) { s.Backups = BackupsOff }, OldestUnknown, WhyOff, GapsUnknown, LastUnknown},
		"backups are not known":   {func(s *Status) { s.Backups = "" }, OldestUnknown, WhyEvidence, GapsNone, LastGood},
	} {
		t.Run(name, func(t *testing.T) {
			s := healthy()
			c.change(&s)
			if err := s.settle(); err != nil {
				t.Fatal(err)
			}
			if s.Oldest.State != c.oldest || s.Oldest.Why != c.why || s.Gaps.State != c.gaps || s.Last.State != c.last {
				t.Errorf("oldest %q (%q), gaps %q, last %q", s.Oldest.State, s.Oldest.Why, s.Gaps.State, s.Last.State)
			}
			if (s.Encryption == EncryptionUnknown) != (s.Backups == BackupsOff) {
				t.Errorf("%s: the encryption is %q", name, s.Encryption)
			}
			if (s.Place == Place{}) != (s.Backups == BackupsOff) {
				t.Errorf("the place is %+v", s.Place)
			}
			if s.Oldest.State != OldestKnown && (!s.Oldest.At.IsZero() || s.Oldest.Backup != "") {
				t.Errorf("a moment stays without evidence: %+v", s.Oldest)
			}
		})
	}
}

func TestProtection(t *testing.T) {
	for name, c := range map[string]struct {
		change func(*Status)
		want   Protection
	}{
		"healthy":                   {func(*Status) {}, Protected},
		"an old gap":                {func(s *Status) { s.Gaps = openGap(); s.Gaps.State = GapsClosed; s.Gaps.List[0].Open = false }, Protected},
		"off":                       {func(s *Status) { s.Backups = BackupsOff }, ProtectionOff},
		"an open gap":               {func(s *Status) { s.Gaps = openGap() }, AtRisk},
		"an open gap, S3 away":      {func(s *Status) { s.Storage = Storage{}; s.Gaps = openGap() }, AtRisk},
		"no backup":                 {func(s *Status) { s.Last = Last{State: LastNone} }, AtRisk},
		"no timeline history":       {func(s *Status) { s.History = HistoryWrong }, AtRisk},
		"history not known":         {func(s *Status) { s.History = HistoryUnknown }, Protected},
		"changes wait":              {func(s *Status) { s.Changes.State = ChangesLate }, AtRisk},
		"the last backup failed":    {func(s *Status) { s.Job.State = JobFailed }, AtRisk},
		"a new try after a failure": {func(s *Status) { s.Job = Job{State: JobRunning, Failed: true} }, AtRisk},
		"an old look":               {func(s *Status) { s.Storage.Looked = at(lookLasts + time.Second) }, ProtectionUnknown},
		"S3 is not verified":        {func(s *Status) { s.Storage = Storage{} }, ProtectionUnknown},
		"gaps not known":            {func(s *Status) { s.Gaps = Gaps{} }, ProtectionUnknown},
		"oldest not known":          {func(s *Status) { s.Oldest = Oldest{} }, ProtectionUnknown},
		"changes not known":         {func(s *Status) { s.Changes = Changes{} }, ProtectionUnknown},
		"job not known":             {func(s *Status) { s.Job = Job{} }, ProtectionUnknown},
	} {
		s := healthy()
		c.change(&s)
		if err := s.settle(); err != nil {
			t.Fatal(name, err)
		}
		if got := s.Protection(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Each text field takes only its own form. A new field without a check fails
// here too.
func TestNoFieldTakesASecret(t *testing.T) {
	for _, secret := range []string{"https://user:SECRET@example.com/hook?token=SECRET", "SECRETSECRETSECRETSECRET", "line\nSECRET"} {
		s := healthy()
		s.Gaps = openGap()
		s.Replication = &Replication{Connected: new(true), Behind: new(int64(0)), Retained: new(int64(0))}
		s.Following = &Following{Connected: new(true), Behind: new(int64(0))}
		fields := 0
		var walk func(path string, v reflect.Value)
		walk = func(path string, v reflect.Value) {
			switch v.Kind() {
			case reflect.String:
				fields++
				before := v.String()
				if strings.HasPrefix(path, "Status.Place.") && !strings.ContainsAny(secret, ":\n") {
					// These two are names that the customer or the platform selects,
					// so a secret can have the same form.
					return
				}
				v.SetString(secret)
				copied := s
				if err := copied.settle(); err == nil {
					t.Errorf("%s takes %q", path, secret)
				} else if strings.Contains(err.Error(), "SECRET") {
					t.Errorf("%s: the error has the secret: %v", path, err)
				}
				v.SetString(before)
			case reflect.Pointer:
				walk(path, v.Elem())
			case reflect.Slice:
				for i := range v.Len() {
					walk(path+"[]", v.Index(i))
				}
			case reflect.Struct:
				if v.Type() == reflect.TypeFor[Moment]() {
					return
				}
				for i := range v.NumField() {
					walk(path+"."+v.Type().Field(i).Name, v.Field(i))
				}
			case reflect.Bool, reflect.Int, reflect.Int64:
			default:
				t.Errorf("%s has the type %s, and nothing checks it", path, v.Type())
			}
		}
		walk("Status", reflect.ValueOf(&s).Elem())
		if fields < 18 {
			t.Errorf("the test found only %d text fields", fields)
		}
	}
}

func TestStatusIsBounded(t *testing.T) {
	s := healthy()
	s.Gaps = openGap()
	for range 1000 {
		s.Gaps.List = append(s.Gaps.List, Gap{From: "000000010000000000000020", To: "000000010000000000000022"})
	}
	if err := s.settle(); err != nil {
		t.Fatal(err)
	}
	if len(s.Gaps.List) != maxGaps || s.Gaps.More != 1001-maxGaps || s.Gaps.State != GapsOpen {
		t.Errorf("%d gaps, and %d more, %s", len(s.Gaps.List), s.Gaps.More, s.Gaps.State)
	}
	for len(s.Extensions) <= maxExtensions {
		s.Extensions = append(s.Extensions, "vector 0.8.1")
	}
	if s.settle() == nil {
		t.Error("the number of extensions has no limit")
	}
	s = healthy()
	s.Changes.Files = -1
	if s.settle() == nil {
		t.Error("a negative number is correct")
	}
	s = healthy()
	s.Gates.Days = -1
	if s.settle() == nil {
		t.Error("a negative number of days is correct")
	}
}

func TestWebhookAnswer(t *testing.T) {
	for _, c := range []struct {
		in Webhook
		ok bool
	}{
		{Webhook{State: WebhookOff}, true},
		{Webhook{State: WebhookDelivered, Status: 204}, true},
		{Webhook{State: WebhookFailed, Cause: CauseRefused, Status: 403}, true},
		{Webhook{State: WebhookFailed, Cause: CauseConnect}, true},
		{Webhook{}, false},
		{Webhook{State: WebhookFailed}, false},
		{Webhook{State: WebhookDelivered}, false},
		{Webhook{State: WebhookDelivered, Status: 500}, false},
		{Webhook{State: WebhookDelivered, Status: 200, Cause: CauseSlow}, false},
		{Webhook{State: WebhookOff, Status: 200}, false},
		{Webhook{State: WebhookFailed, Cause: "https://SECRET"}, false},
		{Webhook{State: WebhookFailed, Cause: CauseRefused, Status: 7}, false},
	} {
		if err := c.in.check(); (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.in, err)
		}
	}
}

// An old look stays visible with its time, but it proves nothing now.
func TestOldLook(t *testing.T) {
	s := healthy()
	s.Storage.Looked = at(48 * time.Hour)
	if err := s.settle(); err != nil {
		t.Fatal(err)
	}
	if s.Storage.State != StorageStale || !s.Storage.Looked.Equal(now.Add(-48*time.Hour)) {
		t.Errorf("%+v", s.Storage)
	}
	// The client reads it again.
	if err := s.settle(); err != nil || s.Storage.State != StorageStale || s.Protection() != ProtectionUnknown {
		t.Errorf("%+v, %v, %s", s.Storage, err, s.Protection())
	}
}

// A request that the schedule accepted is not a backup.
func TestRequestNeedsEvidence(t *testing.T) {
	done := Request{State: RequestDone, Ran: true, Asked: at(time.Hour), Ended: at(time.Minute), Backup: label}
	change := func(f func(*Request)) Request { r := done; f(&r); return r }
	for name, c := range map[string]struct {
		in   Request
		want RequestState
	}{
		"done":              {done, RequestDone},
		"no name":           {change(func(r *Request) { r.Backup = "" }), RequestUnknown},
		"never ran":         {change(func(r *Request) { r.Ran = false }), RequestUnknown},
		"no end":            {change(func(r *Request) { r.Ended = Moment{} }), RequestUnknown},
		"end in the future": {change(func(r *Request) { r.Ended = at(-time.Hour) }), RequestUnknown},
		"failed":            {change(func(r *Request) { r.State = RequestFailed }), RequestFailed},
		"nothing":           {Request{}, RequestUnknown},
	} {
		s := healthy()
		s.Request = c.in
		if err := s.settle(); err != nil {
			t.Fatal(name, err)
		}
		if s.Request.State != c.want || (s.Request.Backup != "") != (c.want == RequestDone) {
			t.Errorf("%s: %+v", name, s.Request)
		}
	}
	s := healthy()
	s.Backups, s.Request = BackupsOff, done
	if err := s.settle(); err != nil || s.Request != (Request{State: RequestUnknown}) {
		t.Errorf("backups are off: %+v, %v", s.Request, err)
	}
}

func TestReplicaEvidence(t *testing.T) {
	s := healthy()
	r := Replication{Sampled: at(0), Connected: new(true), Behind: new(int64(0)), Retained: new(int64(110)), Limit: 100}
	s.Replication = &r
	if err := s.settle(); err != nil || s.Replication.Connected != nil || s.Replication.Behind != nil || s.Replication.Retained != nil {
		t.Fatalf("no confirmation and contradictory retention: %+v %v", s.Replication, err)
	}
	r.Sampled, r.Confirmed, r.Retained = at(time.Minute), at(time.Minute), new(int64(10))
	s.Replication = &r
	if err := s.settle(); err != nil || s.Replication.Connected != nil || s.Replication.Behind != nil || s.Replication.Retained != nil || s.Replication.Confirmed != r.Confirmed {
		t.Errorf("stale sample: %+v %v", s.Replication, err)
	}
}

// TestFollowingEvidence: a replica claims only what a new sample proves.
func TestFollowingEvidence(t *testing.T) {
	good := Following{Sampled: at(0), Connected: new(true), Behind: new(int64(0)), Replayed: at(time.Hour)}
	for name, c := range map[string]struct {
		change            func(*Status, *Following)
		connected, behind string
		replayed          bool
	}{
		"good":        {func(*Status, *Following) {}, "true", "0", true},
		"no sample":   {func(_ *Status, f *Following) { *f = Following{} }, "", "", false},
		"old sample":  {func(_ *Status, f *Following) { f.Sampled = at(20 * time.Second) }, "", "", false},
		"not running": {func(s *Status, _ *Following) { s.Database = DatabaseStopping }, "", "", false},
		"negative":    {func(_ *Status, f *Following) { f.Behind = new(int64(-1)) }, "true", "", true},
		"outdated":    {func(_ *Status, f *Following) { f.Outdated = true }, "false", "0", true},
	} {
		s, f := healthy(), good
		s.Following = &f
		c.change(&s, &f)
		if err := s.settle(); err != nil {
			t.Fatal(name, err)
		}
		text := func(v any) string {
			content, _ := json.Marshal(v)
			return strings.TrimSuffix(string(content), "null")
		}
		got := s.Following
		if text(got.Connected) != c.connected || text(got.Behind) != c.behind || got.Replayed.IsZero() == c.replayed {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
