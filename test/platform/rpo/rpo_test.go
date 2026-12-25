package rpo

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func judged(t *testing.T, w *world) Verdict {
	t.Helper()
	v, err := Check(w.save(t))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// TestMeasuredLoss has a loss that the fake knows exactly.
func TestMeasuredLoss(t *testing.T) {
	v := judged(t, newWorld(Simulated))
	if v.Result != string(Simulated) || len(v.Problems) > 0 {
		t.Fatalf("%s %q", v.Result, v.Problems)
	}
	// Orders 120 to 130 are lost. The loss counts from the oldest one to the mark.
	if l := v.Loss; l.Missing != 11 || l.Window != 11700*time.Millisecond || l.Uncertain != 7 || l.Confirmed != 128 {
		t.Errorf("%+v", l)
	}
	if v.Failover != "not-tested" || v.Fencing != "not-claimed" {
		t.Errorf("%+v", v)
	}
	if text, err := v.Text(); err != nil || !strings.Contains(string(text), `"window_ns": 11700000000`) {
		t.Errorf("%v %s", err, text)
	}
	if v := judged(t, newWorld(LocalImage)); v.Result != string(LocalImage) || len(v.Problems) > 0 {
		t.Errorf("%s %q", v.Result, v.Problems)
	}
}

// TestPlatformIsBlocked: good evidence from the platform cannot pass while a blocker
// is left, and bad evidence still fails.
func TestPlatformIsBlocked(t *testing.T) {
	before := Blockers
	t.Cleanup(func() { Blockers = before })
	Blockers = []string{"a test"}
	if v := judged(t, newWorld(Platform)); v.Result != Blocked || len(v.Problems) > 0 || len(v.Blockers) == 0 {
		t.Errorf("%s %q", v.Result, v.Problems)
	}
	bad := newWorld(Platform)
	bad.evidence.Interrupt.Method = "undeploy"
	if v := judged(t, bad); v.Result != Fail {
		t.Error(v.Result)
	}
	Blockers = nil
	if v := judged(t, newWorld(Platform)); v.Result != Pass {
		t.Errorf("%s %q", v.Result, v.Problems)
	}
}

// TestRefusals changes one fact each time.
func TestRefusals(t *testing.T) {
	both := func(w *world, change func(*Look)) {
		change(&w.evidence.Interrupt.After)
		change(&w.evidence.Interrupt.Last)
	}
	for name, x := range map[string]struct {
		change func(*world)
		want   string
	}{
		// The crash.
		"undeploy":        {func(w *world) { w.evidence.Interrupt.Method = "undeploy" }, "can be a clean stop"},
		"status only":     {func(w *world) { w.evidence.Interrupt.Method = "app-status" }, "does not say how Postgres ended"},
		"kill only":       {func(w *world) { w.evidence.Interrupt.Method = "kill-only" }, "starts again on the same volume"},
		"unknown end":     {func(w *world) { w.evidence.Interrupt.Method = "other" }, "it is unknown"},
		"clean stop":      {func(w *world) { both(w, func(l *Look) { l.Cluster = "shut_down" }) }, "do not show an abrupt end"},
		"not frozen":      {func(w *world) { both(w, func(l *Look) { l.Supervisor = "S" }) }, "not frozen"},
		"still alive":     {func(w *world) { both(w, func(l *Look) { l.Alive = 1 }) }, "still run"},
		"no S3":           {func(w *world) { both(w, func(l *Look) { l.S3Last = "" }) }, "newest change file in S3 is unknown"},
		"other database":  {func(w *world) { both(w, func(l *Look) { l.SystemID = "8" }) }, "different database"},
		"new start":       {func(w *world) { w.evidence.Interrupt.Last.Boot = "9.9" }, "changed after the crash"},
		"repaired":        {func(w *world) { w.evidence.Interrupt.Last.Checkpoint = "0/2B000028" }, "changed after the crash"},
		"late upload":     {func(w *world) { w.evidence.Interrupt.Last.S3Last = "000000010000000000000043" }, "changed after the crash"},
		"later upload":    {func(w *world) { w.recovery["last_file"] = "000000010000000000000043" }, "newest change file from the moment"},
		"no mark":         {func(w *world) { w.lost = time.Time{} }, "no volume loss is recorded"},
		"early mark":      {func(w *world) { w.lost = w.at(131) }, "directly after the crash"},
		"late mark":       {func(w *world) { w.lost = w.at(137) }, "directly after the crash"},
		"no look at last": {func(w *world) { w.evidence.Interrupt.Last = Look{} }, "no time: last look"},
		// The writes.
		"answer after the crash": {func(w *world) { w.orders[133].Confirmed = w.orders[133].Sent.Add(time.Second) }, "still accepted writes"},
		"writer on the copy":     {func(w *world) { w.orders[134].Sent = w.at(250) }, "during or after the recovery"},
		"writer too early":       {func(w *world) { w.evidence.Source.Live.At = w.at(5) }, "older than the source"},
		"slow answers":           {func(w *world) { w.evidence.Delay = 50 }, "the loss with the delay of the answers is 1m1.7s"},
		"unknown delay":          {func(w *world) { w.evidence.Delay = 0 }, "the delay of the answers is unknown"},
		"loss too large":         {func(w *world) { w.shipped = w.at(60) }, "the limit is 1m0s"},
		"hole":                   {func(w *world) { w.missing[90] = true }, "missing in the middle"},
		"row that nobody sent":   {func(w *world) { w.extra = []int64{999} }, "did not send"},
		"wrong rows":             {func(w *world) { w.wrong = "1 0" }, "wrong content"},
		"half of an order":       {func(w *world) { w.wrong = "0 1" }, "do not fit their orders"},
		"nothing after backup":   {func(w *world) { w.evidence.Backup = w.at(118) }, "no order from after the backup survived"},
		"short test":             {func(w *world) { w.evidence.Backup = w.at(80) }, "More than 1m0s is necessary"},
		"pause": {func(w *world) {
			for i := 100; i < 107; i++ {
				w.orders[i].Confirmed = time.Time{}
			}
		}, "without a pause of 5s"},
		// The recovery.
		"automatic failover": {func(w *world) { w.evidence.Recovery.Mode = "automatic" }, "proves no automatic failover"},
		"failover claim":     {func(w *world) { w.recovery["automatic_failover"] = "pass" }, "automatic_failover=not-tested"},
		"failed recovery":    {func(w *world) { w.recovery["result"] = "fail" }, "result=pass"},
		"stand-in":           {func(w *world) { w.recovery["class"] = "manual-remote-storage" }, "class=local-stand-in"},
		"key can write":      {func(w *world) { delete(w.recovery, "key_upload") }, "key_upload=denied"},
		"source as copy":     {func(w *world) { w.copyLine = "1|" + fakeSystem + "|19.0" }, "not a restored copy"},
		"different copy":     {func(w *world) { w.copyLine = "2|8|19.0" }, "different database"},
		"changed data":       {func(w *world) { w.copyChunk = strings.Replace(fakeChunk, ":2", ":9", 1) }, "chunk 0 of files is different"},
		"old manifest":       {func(w *world) { w.manifestRun = "ffffffff" }, "manifest is from a different run"},
		// The resources.
		"same app": {func(w *world) {
			l := w.evidence.Source.Live
			l.Name, l.At = w.spec.CopyName(), w.evidence.Copy.Live.At
			w.evidence.Copy.Live = l
		}, "its own app, pod, and volume"},
		"same volume":       {func(w *world) { w.evidence.Copy.Live.Volume.ID = "vol-src" }, "its own app, pod, and volume"},
		"foreign app":       {func(w *world) { w.evidence.Source.Live.Name = "customer" }, "not the planned one"},
		"foreign zone":      {func(w *world) { w.evidence.Zone.Name = "customer" }, "the zone is not the planned one"},
		"no volume ID":      {func(w *world) { w.evidence.Source.Live.Volume.ID = "" }, "complete earlier observation"},
		"large volume":      {func(w *world) { w.evidence.Copy.Live.Volume.GB = 100 }, "not the planned one"},
		"source left":       {func(w *world) { w.evidence.Source.Absent = nil }, "source: 3 looks"},
		"copy left":         {func(w *world) { w.evidence.Copy.Absent = w.evidence.Copy.Absent[:2] }, "copy: 3 looks"},
		"zone left":         {func(w *world) { w.evidence.Zone.Absent = nil }, "zone: 3 looks"},
		"one look repeated": {func(w *world) { a := w.evidence.Zone.Absent; a[1], a[2] = a[0], a[0] }, "do not have different times"},
		"two databases":     {func(w *world) { w.evidence.Recovery.Began = w.at(165) }, "begin of the recovery is before source is gone"},
		"too long":          {func(w *world) { w.spec.Minutes = 5 }, "took more than 5m0s"},
		"cleanup too long":  {func(w *world) { w.evidence.Ended = w.at(110 * 60) }, "cleanup took more than"},
		// The specification.
		"too expensive": {func(w *world) { w.spec.Allowance = 6 }, "allowance_usd"},
		"all runs":      {func(w *world) { *w.spec.Outside = 499 }, "all runs together"},
		"unknown cost":  {func(w *world) { w.spec.Outside = nil }, "is unknown"},
		"fast writer":   {func(w *world) { w.spec.PauseMS = 199 }, "pause_ms"},
		"slow writer":   {func(w *world) { w.spec.PauseMS = 3001 }, "pause_ms"},
		"other image":   {func(w *world) { w.spec.Image = "postgres:19" }, "target:"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(Simulated)
			x.change(w)
			v := judged(t, w)
			if got := strings.Join(v.Problems, "\n"); v.Result != Fail || !strings.Contains(got, x.want) {
				t.Errorf("%s: no %q in\n%s", v.Result, x.want, got)
			}
		})
	}
}

// TestFiles: a missing or damaged file is never a verdict.
func TestFiles(t *testing.T) {
	for _, name := range []string{SpecFile, EvidenceFile, JournalFile, ManifestFile, SourceFile, CopyFile, RecoveryFile} {
		dir := newWorld(Simulated).save(t)
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("hunter2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if v, err := Check(dir); err == nil || v.Result != "" {
			t.Errorf("damaged %s: %+v", name, v)
		}
		os.Remove(path)
		if v, err := Check(dir); err == nil || v.Result != "" {
			t.Errorf("missing %s: %+v", name, v)
		}
	}
}

func TestScripts(t *testing.T) {
	for _, id := range []string{"", "0", "1 ]]; reboot", "7500000000000000001\n"} {
		if _, err := CrashScript(id); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	const good = "cluster=in_production\r\nsystem_id=7\r\ncheckpoint=0/2A000028\r\ns3_last=" + fakeFile + "\r\nboot=1.2\r\nsupervisor=T\r\nalive=0\r\ncomplete=yes\r\n"
	at := time.Now()
	l, err := ParseLook(good, at)
	if err != nil || l != (Look{at, "in_production", "7", "0/2A000028", fakeFile, "1.2", "T", 0}) || l.Crashed() != nil {
		t.Errorf("%+v %v", l, err)
	}
	for name, text := range map[string]string{
		"empty":    "",
		"no end":   strings.Replace(good, "complete=yes\r\n", "", 1),
		"no S3":    strings.Replace(good, "s3_last="+fakeFile, "s3_last=", 1),
		"twice":    good + "alive=0\n",
		"unknown":  good + "password=hunter2\n",
		"negative": strings.Replace(good, "alive=0", "alive=-1", 1),
	} {
		if _, err := ParseLook(text, at); err == nil || strings.Contains(err.Error(), "hunter2") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestHelpHasNoAbruptEnd reads the recorded help of the CLI. If a new version has a
// command for an abrupt end, this test fails, and it can replace CrashScript.
func TestHelpHasNoAbruptEnd(t *testing.T) {
	files, err := filepath.Glob("../testdata/help/*.txt")
	if err != nil || len(files) < 10 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	abrupt := regexp.MustCompile(`(?i)\b(kill|signal|crash|grace|abrupt|restart)`)
	for _, name := range files {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if found := abrupt.FindString(string(text)); found != "" {
			t.Errorf("%s has the word %q", filepath.Base(name), found)
		}
	}
}
