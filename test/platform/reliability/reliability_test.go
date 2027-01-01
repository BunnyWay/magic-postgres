package reliability

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
)

// forms has all tracks, and then each case after the name of its track.
var forms = append(slices.Clone(Tracks), Sidecar+" public-port", WrongFolder+" database", WrongFolder+" files",
	Events+" after-restore", Events+" after-interruption", Events+" lost-file")

// config takes a name of forms.
func config(t Track) Config {
	name, more, _ := strings.Cut(string(t), " ")
	t = Track(name)
	c := Config{Track: t, Case: Case(more), Profile: "SIMULATED", Registry: "42", Region: platform.Regions[0].Apps, Minutes: 5, Allowance: 2,
		Image: platform.PublicRepository + ":simulated@sha256:" + strings.Repeat("ab", 32)}
	switch t {
	case Soak:
		c.Load = 1
	case Moves, Events:
		c.PublicRegistry = "4321"
	}
	return c
}

func root(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

// driver has limits that only stop a test that hangs. A test that waits for the end of a
// limit uses short for exactly this one.
func driver(f *fake) *Driver {
	fast := base.Normal
	fast.Poll, fast.Late, fast.Ready, fast.Gone = time.Millisecond, 100*time.Millisecond, 2*time.Minute, 2*time.Minute
	d := &Driver{CLI: f, Class: "simulated", Time: fast, Shape: base.Recorded, Log: func(string) {},
		Repo: "simulated", Connect: f.connect, RemoveDocker: func(string) error { return nil },
		// A batch has 3 orders, and the stand-in needs some milliseconds for it.
		pace: pace{minute: 50 * time.Millisecond, batch: 3 * orderPause, sample: 30 * time.Millisecond, event: 2 * time.Minute, settle: time.Millisecond}}
	d.Test = f.retention(d)
	return d
}

const short = 2 * time.Second

// safe proves that no secret left the private folder, and that no command changed a
// foreign resource.
func safe(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	all := strings.Join(f.Calls, "\n")
	filepath.WalkDir(d.dir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			text, _ := os.ReadFile(path)
			all += string(text)
		}
		return nil
	})
	for _, s := range []string{fakeKey, hunter} {
		if strings.Contains(all, s) {
			t.Error("a secret is in a command or in the folder")
		}
	}
	if d.Leaks(all) {
		t.Error("a secret of the run is in a command or in the folder")
	}
	if m := regexp.MustCompile(`(?m)^(apps|storage zones) (undeploy|delete|console|deploy|create).*(foreign[12]| 11 | 9012 |production).*$`).FindString(all); m != "" {
		t.Errorf("a foreign resource is in %q", m)
	}
}

func clean(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	if f.store != nil {
		f.store.Close()
	}
	if own, gone := f.Left(); len(own)+len(gone) > 0 {
		t.Errorf("left: %q, foreign and gone: %q", own, gone)
	}
	if l, err := loadLedger(d.dir); err != nil || !l.Closed {
		t.Errorf("the ledger is open: %v", err)
	}
	if i := slices.IndexFunc(f.Regions, func(r string) bool { return r != d.Book.Config.Region.Code() }); i >= 0 {
		t.Errorf("an app was deployed in %s", f.Regions[i])
	}
	safe(t, f, d)
}

// results has the refusal, the warning, and the states of TLS that the live list reads.
var results = map[Track]string{
	Sidecar:                   "not-tested  map[disable:no-tls require:server-has-no-tls]",
	Sidecar + " public-port":  "not-tested  map[disable:server-needs-tls require:tls]",
	WrongFolder:               "MP207: a new volume outside the database folder  map[]",
	WrongFolder + " database": "MP207: a volume with a database outside the database folder  map[]",
	WrongFolder + " files":    "not-tested MP206: a volume with other files outside the database folder map[]",
}

func TestTracks(t *testing.T) {
	for _, track := range forms {
		t.Run(string(track), func(t *testing.T) {
			f := newFake()
			d := driver(f)
			s, err := d.Run(t.Context(), root(t), config(track))
			if err != nil || s.Result != "pass" || s.Cleanup != "complete" || s.Class != "simulated" {
				t.Fatalf("%+v %v", s, err)
			}
			clean(t, f, d)
			// The receiver of the soak uses the same function.
			if settings, _, _ := settings(d.Book, platform.Regions[0].Zone.S3Host()); !platform.NameFirst(settings) {
				t.Error("the guard of the test host refuses the order of the fields")
			}
			text, _ := os.ReadFile(filepath.Join(d.dir, evidenceDir, "summary.json"))
			var back Summary
			if json.Unmarshal(text, &back) != nil || back.Fencing != "not-claimed" || !strings.HasPrefix(back.Takeover, "not-implemented") ||
				strings.HasPrefix(back.Refusal, "MP208") != (track == Persistence) {
				t.Errorf("%s", text)
			}
			got := fmt.Sprintln(back.Refusal, back.Warning, back.TLS)
			if want := results[track]; want != "" && got != want+"\n" {
				t.Errorf("the result has %q, want %q", got, want)
			}
		})
	}
}

// TestFaults breaks one fact at a time. Each one must fail the run, and leave nothing.
func TestFaults(t *testing.T) {
	for _, x := range []struct {
		track       Track
		fault, want string
	}{
		{Persistence, "public", "no endpoint"},
		{Persistence, "no restart", "no new start"},
		{Persistence, "attached", "still attached"},
		{Persistence, "no link", "BLOCKED"},
		{Persistence, "second app", "second app"},
		{Persistence, "lost rows", "ROWS ARE LOST"},
		{Persistence, "no refusal", "MP208"},
		{S3Outage, "pull zone", "pull zone"},
		{S3Outage, "hosts", "S3 is open"},
		{S3Outage, "zone elsewhere", "the zone has a different region"},
		{S3Outage, "first volume elsewhere", "in the region of the target"},
		{S3Outage, "no archive", "in S3"},
		{S3Outage, "gap", "normal status"},
		{Sidecar, "open login", "not denied"},
		{Sidecar, "open address", "address of the pod"},
		{Sidecar, "policy of the other case", "sslmode=require: the state is tls, and not server-has-no-tls"},
		{Sidecar, "policy of the other case", "sslmode=disable: the state is server-needs-tls, and not no-tls"},
		{Sidecar, "no state", "sslmode=require: the state is missing"},
		{Sidecar, "unknown state", "sslmode=disable: the state is unknown"},
		{Sidecar + " public-port", "policy of the other case", "sslmode=require: the state is server-has-no-tls, and not tls"},
		{Sidecar + " public-port", "always without TLS", "sslmode=disable: the state is no-tls, and not server-needs-tls"},
		{Sidecar + " public-port", "no state", "sslmode=disable: the state is missing"},
		{Sidecar + " public-port", "one more port", "only port 5432 is public"},
		{Soak, "no webhook", "test of the webhook"},
		{Soak, "secret in an event", "has a secret"},
		{Soak, "no arrival", "changes_arrive"},
		{Soak, "lost order", "ORDERS ARE LOST"},
		{Soak, "error in the log", "1 lines with ERROR without a known reason"},
		{Soak, "secret in the log", "a secret must not be in the evidence"},
		{NoVolume, "no warning", "does not show MP206"},
		{NoVolume, "no start", "does not show MP201"},
		{NoVolume, "warning with a volume", "the app with a volume shows MP206"},
		{NoVolume, "volume not clear", "the app with a volume shows MP223"},
		{WrongFolder, "start in spite of the folder", "only at /data shows MP201"},
		{WrongFolder, "database before the refusal", "only at /data shows MP202"},
		{WrongFolder, "warning before the refusal", "only at /data shows MP206"},
		{WrongFolder, "different folder", "names a different folder than /data"},
		{WrongFolder, "no folder", "does not name the folder /data"},
		{WrongFolder, "ready after the refusal", "only at /data is active"},
		{WrongFolder, "late database", "Both apps are still the planned ones: the app with a volume only at /data shows MP202"},
		{WrongFolder, "late start", "Both apps are still the planned ones: the app with a volume only at /data shows MP201"},
		{WrongFolder, "two volumes refused", "the app is not active"},
		{WrongFolder, "warning with a volume", "with two volumes shows MP206"},
		{WrongFolder, "no second volume", "other-data is not there as planned"},
		{WrongFolder + " database", "no refusal", "does not show MP207"},
		{WrongFolder + " database", "volume not filled", "does not show VolumeHasDatabase"},
		{WrongFolder + " database", "start in spite of the folder", "only at /data shows MP201"},
		{WrongFolder + " database", "ready after the refusal", "only at /data is active"},
		{WrongFolder + " files", "files refused", "shows MP207"},
		{WrongFolder + " files", "no warning", "does not show MP206"},
		{WrongFolder + " files", "volume not filled", "does not show VolumeHasFiles"},
		{WrongFolder + " files", "no start", "does not show MP201"},
		{WrongFolder + " files", "different folder", "names a different folder than /data"},
		{WrongFolder + " files", "no folder", "does not name the folder /data"},
		{WrongFolder + " files", "not ready", "is not ready"},
		{Events, "slow interval", "BACKUP_INTERVAL"},
		{Events, "open order", "different sort order"},
		{Events, "wrong answer", "the extension vector"},
		{Events, "no gap_closed", "gap_closed MP315"},
		{Events, "no restore_failed", "restore_failed MP408"},
		{Events, "open password", "generated password"},
		{Events + " after-restore", "kept file changed", "has a different content"},
		{Events + " after-restore", "kept file gone", "is gone, but it must stay"},
		{Events + " after-restore", "old file stays", "1 old files are still there"},
		{Events + " after-restore", "old backup returns", "nobody knows the file"},
		{Events + " after-restore", "refusal", "with the old backups shows MP318"},
		{Events + " after-restore", "one message missing", "the log shows 1 of 2 deletions"},
		{Events + " after-restore", "event of a deletion", "the receiver got deletion_wrong"},
		{Events + " after-restore", "moment missing", "nobody restored the moment: oldest"},
		{Events + " after-restore", "volume cut", "fill the volume: the command failed"},
		{Events + " after-interruption", "no MP318", "does not show MP318"},
		{Events + " after-interruption", "no backups_kept", "did not arrive yet: backups_kept MP318"},
		{Events + " after-interruption", "other reason", "backups_kept has a different reason"},
		{Events + " after-interruption", "deletion in spite of the refusal", "is gone, but it must stay"},
		{Events + " after-interruption", "catalog changed", "backup.info has a different content"},
		{Events + " after-interruption", "copy of the catalog changed", "backup.info.copy has a different content"},
		{Events + " after-interruption", "kept file changed", "has a different content"},
		{Events + " after-interruption", "kept file gone", "is gone, but it must stay"},
		{Events + " lost-file", "no MP319", "does not show MP319"},
		{Events + " lost-file", "no deletion_wrong", "did not arrive yet: deletion_wrong MP319"},
		{Events + " lost-file", "other reason", "deletion_wrong has a different reason"},
		{Events + " lost-file", "file not lost", "does not show KeptFileIsGone"},
		{Events + " lost-file", "deletion goes on", "is gone, but it must stay"},
		{Events + " lost-file", "second backup cut", "bundle/1 is gone, but it must stay"},
		{Events + " lost-file", "change file of the second backup gone", "is gone, but it must stay"},
		{Events + " lost-file", "old file stays", "1 old files are still there"},
		{Events + " lost-file", "catalog not changed", "does not have exactly the backups after the first deletion"},
		{Events + " lost-file", "kept file changed", "has a different content"},
		{NoVolume, "runs elsewhere", "runs in a different region than "},
		{NoVolume, "allowed elsewhere", "can run in a different region than "},
		{Events, "runs elsewhere", "runs in a different region than "},
		{WrongFolder, "runs elsewhere", "runs in a different region than "},
		{WrongFolder, "volume elsewhere", "a volume is in a different region than "},
		{WrongFolder, "second volume elsewhere", "a volume is in a different region than "},
		{Moves, "new files", "change files of the official image"},
		{Moves, "different copy", "COPY OF THE DATABASE"},
		{Moves, "two warnings", "more than 1 time"},
	} {
		t.Run(x.fault, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.plant(x.fault)
			d := driver(f)
			switch x.fault { // Only the end of the limit proves these.
			case "no restart", "attached", "no archive", "gap", "no webhook", "no warning", "no start", "no gap_closed", "no restore_failed",
				"no refusal", "ready after the refusal", "volume not filled", "not ready", "no folder", "two volumes refused", "no second volume", "first volume elsewhere",
				"one message missing", "no MP318", "no backups_kept", "no MP319", "no deletion_wrong", "file not lost":
				d.Time.Ready = short
			case "no arrival":
				d.pace.event = 5 * time.Second
			}
			s, err := d.Run(t.Context(), root(t), config(x.track))
			if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), x.want) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f, d)
		})
	}
}

// TestRefusedApp has correct refusals in the forms that the test of the recovery guard also has.
func TestRefusedApp(t *testing.T) {
	for _, form := range []string{"no instance", "deploy error", "active between two starts"} {
		t.Run(form, func(t *testing.T) {
			f := newFake()
			f.plant(form)
			switch form {
			case "deploy error":
				f.Lose = "apps deploy" // The first app exists, but the CLI has no good answer.
			case "active between two starts":
				shows := 0
				f.Hook = func(call string) {
					if strings.HasPrefix(call, "apps show --id SIM1 ") {
						shows++
						i := slices.IndexFunc(f.Apps, func(a *standin.App) bool { return a.ID == "SIM1" })
						f.Apps[i].Status = cmp.Or(map[int]string{2: "active", 4: "active"}[shows], "progressing")
					}
				}
			}
			d := driver(f)
			if s, err := d.Run(t.Context(), root(t), config(WrongFolder)); err != nil || s.Result != "pass" {
				t.Fatalf("%s %v", s.Result, err)
			}
			clean(t, f, d)
		})
	}
}

// TestNotProvenCleanup shows that a resource that perhaps exists keeps the run open.
func TestNotProvenCleanup(t *testing.T) {
	for fault, track := range map[string]Track{"app stays": Persistence, "other 404": Sidecar, "zone stays": S3Outage, "new volume": Persistence} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.plant(fault)
			d := driver(f)
			d.Time.Gone = short
			s, err := d.Run(t.Context(), root(t), config(track))
			if err == nil || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), "NOT REMOVED") {
				t.Fatalf("%s %v", s.Cleanup, err)
			}
			if l, err := loadLedger(d.dir); err != nil || l.Closed {
				t.Errorf("the ledger is closed: %v", err)
			}
			safe(t, f, d)
		})
	}
}

// TestLostAnswers has changes that work, but whose answer is lost. No creation and no
// restart may repeat.
func TestLostAnswers(t *testing.T) {
	for lose, track := range map[string]Track{"storage zones create": S3Outage, "storage zones delete": S3Outage, "apps deploy": Persistence,
		"apps undeploy": Persistence, "apps delete": Sidecar, "generate_series(501": Persistence} {
		t.Run(lose, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			f.Lose = lose
			d := driver(f)
			_, err := d.Run(t.Context(), root(t), config(track))
			if passes := lose == "generate_series(501" || lose == "apps undeploy" || strings.HasSuffix(lose, "delete"); passes != (err == nil) {
				t.Errorf("%v", err)
			}
			clean(t, f, d)
			for _, once := range []string{"storage zones create", "kill -TERM 1"} {
				if n := strings.Count(strings.Join(f.Calls, "\n"), once); n > 1 {
					t.Errorf("%s: %d times", once, n)
				}
			}
		})
	}
}

// TestFailedScript has the correct value in the output of a script that failed, or that perhaps
// still runs. The value must not count.
func TestFailedScript(t *testing.T) {
	const good = "@reliability begin\nready=42\n"
	for name, x := range map[string]struct {
		out, lose, want string
		code            int
		odd             int64
	}{
		"good":      {out: good + "@reliability exit=0\n"},
		"failed":    {out: good + "@reliability exit=1\n", code: 1, want: "failed with the code 1"},
		"no end":    {out: good, want: "did not end normally", odd: 1},
		"no answer": {out: good + "@reliability exit=0\n", lose: "apps console", want: "no answer", odd: 1},
	} {
		f := newFake()
		f.add(&standin.App{ID: "SIM1", Pods: 1})
		f.exec = func(*fakeApp, string, string) (string, int) { return x.out, x.code }
		f.Lose = x.lose
		d := driver(f)
		d.odd = &atomic.Int64{}
		d.open(t.TempDir(), newLedger(config(Persistence), "0123abcd", "simulated"))
		d.Book.App.State, d.Book.App.ID, d.Book.App.Pod = Owned, "SIM1", "pod-SIM1-1"
		got, err := d.ask(t.Context(), database, "ready", readyScript)
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) || (got["ready"] == "42") != (x.want == "") || d.odd.Load() != x.odd {
			t.Errorf("%s: %v %v, %d commands without a normal end", name, got, err, d.odd.Load())
		}
	}
}

// The soak writes orders beside the other commands.
// The sidecar checks a wrong password and a missing password in either order.
// Count these commands separately so a different order does not skip an interruption.
func outOfOrder(track Track, call string) bool {
	return track == Soak && encoded.MatchString(call) || strings.Contains(call, "PGPASSWORD=wrong")
}

// interruption runs the same commands with and without a stop. A zero position records the commands.
func interruption(t *testing.T, track Track, unordered bool, at int) []string {
	c := config(track)
	f := newFake()
	run := func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var n atomic.Int64
		f.Hook = func(call string) {
			if c.deletes() && strings.Contains(call, "magic-postgres test webhook") {
				// The log search excludes the current millisecond. Let the deletion messages become visible.
				time.Sleep(time.Millisecond)
			}
			if outOfOrder(track, call) == unordered && n.Add(1) == int64(at) {
				cancel()
			}
		}
		d := driver(f)
		// End the load as soon as both events of the outage arrive.
		d.pace.minute = time.Millisecond
		_, err := d.Run(ctx, root(t), c)
		if at > 0 && ctx.Err() == nil {
			t.Errorf("the run did not reach command %d", at)
		}
		clean(t, f, d)
		if at == 0 && err != nil {
			t.Fatal(err)
		}
	}
	if c.deletes() {
		run(t) // The S3 server uses real network connections.
	} else {
		synctest.Test(t, run) // Fix the number of batches and log searches.
	}
	return f.Calls
}

// TestInterrupted stops the run at each selected command. The cleanup still removes everything.
func TestInterrupted(t *testing.T) {
	const limit = 150 // Interruptions per track. Fail instead of dropping the last commands.
	for _, track := range forms {
		t.Run(string(track), func(t *testing.T) {
			t.Parallel()
			counts := map[bool]int{}
			tests := 0
			for i, call := range interruption(t, track, false, 0) {
				unordered := outOfOrder(track, call)
				counts[unordered]++
				if track == Events && i > 40 && i%10 > 0 {
					continue // These calls own the same resources, and the cleanup is the one of the soak.
				}
				if (track == Events+" after-interruption" || track == Events+" lost-file") && i%10 > 0 {
					continue // These own the same resources as after-restore, with the same commands.
				}
				tests++
				if tests > limit {
					t.Fatalf("more than %d interruptions", limit)
				}
				at := counts[unordered]
				t.Run("", func(t *testing.T) {
					t.Parallel()
					interruption(t, track, unordered, at)
				})
			}
		})
	}
}

// TestKilled leaves a run in the middle, like SIGKILL, and uses only its folder.
func TestKilled(t *testing.T) {
	for at, track := range map[string]Track{"apps deploy": S3Outage, "apps undeploy": Persistence, "apps console": Sidecar,
		// Both apps exist.
		"api GET /mc/apps/SIM2/logs": NoVolume,
		// One app refuses, and the other one has two volumes.
		"apps console --id SIM2": WrongFolder,
		// The port is public.
		"apps volumes list": Sidecar + " public-port",
		// The database of the soak, in the first sample.
		"api GET /mc/apps/SIM3/logs": Soak,
		// The database of the events, and the one with the new image.
		"apps console --id SIM3": Events, "api GET /mc/apps/SIM1/logs": Moves} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			saved := filepath.Join(t.TempDir(), "saved")
			var over atomic.Bool // A batch of the soak can still run after the end.
			d := driver(f)
			f.Hook = func(call string) {
				if !over.Load() && strings.HasPrefix(call, at) && !strings.Contains(call, "SECOND") {
					if _, err := os.Stat(saved); err != nil {
						os.CopyFS(saved, os.DirFS(d.dir))
					}
					panic("killed")
				}
			}
			func() {
				defer func() { recover() }()
				// The deferred cleanup of Run cannot happen after SIGKILL, so call the test alone.
				dir, book, err := reserve(root(t), config(track), d.Class)
				if err != nil {
					t.Error(err)
				}
				d.open(dir, book)
				d.test(t.Context())
			}()
			over.Store(true)
			again := driver(f)
			if err := again.Cleanup(t.Context(), saved); err != nil {
				t.Fatal(err)
			}
			clean(t, f, again)
			if _, err := os.Stat(filepath.Join(saved, privateDir)); !os.IsNotExist(err) {
				t.Error("the folder with the secrets still exists")
			}
			again.Class = ClassPlatform
			if again.Cleanup(t.Context(), saved) == nil {
				t.Error("a simulation used the real CLI")
			}
		})
	}
}

func TestOpenRuns(t *testing.T) {
	dir := root(t)
	for range 3 {
		if _, _, err := reserve(dir, config(Persistence), "simulated"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := reserve(dir, config(Sidecar), "simulated"); err == nil || !strings.Contains(err.Error(), "open") {
		t.Errorf("a run too many: %v", err)
	}
	// The cost of closed runs never stops a new one.
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if l, err := loadLedger(filepath.Join(dir, e.Name())); err == nil {
			l.Closed = true
			l.Save(filepath.Join(dir, e.Name()))
			// Older tools wrote one more field.
			path := filepath.Join(dir, e.Name(), ledgerFile)
			text, _ := os.ReadFile(path)
			os.WriteFile(path, bytes.Replace(text, []byte(`"allowance_usd"`), []byte(`"outside_usd": 400, "allowance_usd"`), 1), 0o600)
		}
	}
	if _, _, err := reserve(dir, config(Sidecar), "simulated"); err != nil {
		t.Errorf("after closed runs: %v", err)
	}
	os.WriteFile(filepath.Join(dir, entries[0].Name(), ledgerFile), []byte("{}"), 0o600)
	if _, _, err := reserve(dir, config(Sidecar), "simulated"); err == nil {
		t.Error("an unknown run")
	}
}

// TestOneProcess starts a cleanup next to a living run, and two new runs at once.
func TestOneProcess(t *testing.T) {
	f, dir := newFake(), root(t)
	d := driver(f)
	var second error
	var began atomic.Bool // Without a lock, the cleanup sends commands too, and must not wait for itself.
	f.Hook = func(string) {
		if !began.Swap(true) {
			second = driver(f).Cleanup(t.Context(), d.dir)
		}
	}
	if _, err := d.Run(t.Context(), dir, config(Persistence)); err != nil {
		t.Error(err)
	}
	if second == nil || !strings.Contains(second.Error(), "a different process") {
		t.Errorf("a cleanup next to the run: %v", second)
	}
	other, err := os.Create(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	if _, _, err := reserve(dir, config(Persistence), "simulated"); err == nil || !strings.Contains(err.Error(), "a different run starts now") {
		t.Errorf("a new run next to a different one: %v", err)
	}
}

func TestRefusedConfig(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"track":                         func(c *Config) { c.Track = "failover" },
		"case":                          func(c *Config) { c.Case = "failover" },
		"case of a different track":     func(c *Config) { c.Case = PublicPort },
		"deletion of a different track": func(c *Config) { c.Case = AfterRestore },
		"minutes":                       func(c *Config) { c.Minutes = 61 },
		"region":                        func(c *Config) { c.Region = "a region" },
		"load":                          func(c *Config) { c.Load = 1 },
		"no load":                       func(c *Config) { c.Track = Soak },
		"long load":                     func(c *Config) { c.Track, c.Load, c.Minutes = Soak, 1441, 1500 },
		"no time":                       func(c *Config) { c.Track, c.Load, c.Minutes = Soak, 1440, 1440 },
		"allowance":                     func(c *Config) { c.Allowance = 0 },
		"tag only":                      func(c *Config) { c.Image = platform.PublicRepository + ":latest" },
		"image":                         func(c *Config) { c.Image = "ghcr.io/other/image:1@sha256:" + strings.Repeat("ab", 32) },
		"no public registry":            func(c *Config) { c.Track = Moves },
		"public registry":               func(c *Config) { c.PublicRegistry = "4321" },
		"profile":                       func(c *Config) { c.Profile = "--api-key" },
	} {
		c := config(Persistence)
		if change(&c); c.Check() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	dir := root(t)
	os.WriteFile(filepath.Join(filepath.Dir(dir), ".env"), nil, 0o600)
	if _, _, err := reserve(dir, config(Persistence), ClassPlatform); err == nil {
		t.Error("a folder below .env")
	}
	t.Chdir(dir)
	if _, _, err := reserve(".", config(Persistence), "simulated"); err == nil {
		t.Error("a relative folder")
	}
	os.Chmod(dir, 0o750)
	if _, _, err := reserve(dir, config(Persistence), "simulated"); err == nil {
		t.Error("a folder that others can read")
	}
}

// TestPermitted has commands that the driver never sends.
func TestPermitted(t *testing.T) {
	f := newFake()
	d := driver(f)
	d.open(t.TempDir(), newLedger(config(S3Outage), "0123abcd", "simulated"))
	d.Book.App.State, d.Book.App.ID, d.Book.App.Pod = Owned, "SIM1", "pod-1"
	d.Book.Zone.State, d.Book.Zone.ID = Owned, "5001"
	for _, call := range []string{"apps undeploy --id foreign1 --force", "apps delete --id SIM1 --force", "storage zones delete 5001 --force",
		"storage zones delete 11 --force", "apps deploy --container db", "apps endpoints add --id SIM1", "apps env list --id SIM1", "api DELETE /mc/apps/SIM1"} {
		if d.permitted(emptyDir, append(strings.Fields(call), "--profile", "SIMULATED", "--output", "json")) {
			t.Errorf("permitted: %s", call)
		}
	}
	soak := driver(f)
	soak.open(t.TempDir(), newLedger(config(Soak), "0123abcd", "simulated"))
	soak.Book.App.State, soak.Book.App.ID, soak.Book.App.Pod = Owned, "SIM1", "pod-1"
	soak.Book.Hook.State, soak.Book.Hook.ID, soak.Book.Hook.Pod = Owned, "SIM2", "pod-2"
	const window = "/logs?search=ERROR&limit=1000&from=2026-12-25T10:00:00.000Z&to=2026-12-25T10:10:00.000Z"
	for call, want := range map[string]bool{"api GET /mc/apps/SIM1" + window: true, "api GET /mc/apps/foreign1" + window: false, "api GET /mc/apps/SIM1" + window + "&x=1": false,
		"apps deploy --container hook": false, "apps endpoints add --id SIM2": false} {
		if soak.permitted(emptyDir, append(strings.Fields(call), "--profile", "SIMULATED", "--output", "json")) != want {
			t.Errorf("%s: not %v", call, want)
		}
	}
	wrong := append(soak.head(receiver), "true")
	if !soak.permitted(emptyDir, wrong) {
		t.Error("the receiver is not readable")
	}
	wrong[slices.Index(wrong, "SIM2")] = "SIM1"
	if soak.permitted(emptyDir, wrong) {
		t.Error("the container of the receiver with the ID of the database")
	}
	d.Closing = true
	if d.permitted(emptyDir, append(d.head(database), "true")) || d.permitted(emptyDir, []string{"apps", "delete", "--id", "foreign1", "--force", "--profile", "SIMULATED", "--output", "json"}) {
		t.Error("the cleanup can do too much")
	}
}
