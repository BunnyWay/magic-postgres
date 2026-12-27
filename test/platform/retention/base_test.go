package retention

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// These tests plant the faults that the common base must find for this tool.

const listZones = "storage zones list "

// newSandbox returns a run with an account in memory, before the creation of its zone.
func newSandbox(t *testing.T) (*account, *Sandbox) {
	dir := t.TempDir()
	for _, name := range []string{base.EmptyDir, base.EvidenceDir} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	a := &account{t: t, dir: dir, zones: map[string]string{"5": "customer-files"}}
	return a, next(a)
}

// next is a new process with only the folder of the run.
func next(a *account) *Sandbox {
	timing := limits
	timing.Work = time.Minute
	return &Sandbox{CLI: a, Time: timing, Shape: base.Recorded, Profile: "default", Region: platform.Regions[0].Apps, Dir: a.dir, Log: func(string) {}}
}

// died is a run that created its zone, and then ended without a cleanup.
func died(t *testing.T) (*account, *Sandbox) {
	a, s := newSandbox(t)
	if _, err := s.Create(t.Context()); err != nil {
		t.Fatal(err)
	}
	s = next(a)
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	a.calls = nil
	return a, s
}

func (a *account) count(prefix string) (n int) {
	for _, line := range a.calls {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

// only wants the zone of the customer, and nothing else.
func (a *account) only() {
	a.t.Helper()
	if !maps.Equal(a.zones, map[string]string{"5": "customer-files"}) {
		a.t.Errorf("zones %v", a.zones)
	}
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), text) {
		t.Errorf("got %v, want %q", err, text)
	}
}

// TestNewZone gives wrong facts about the new zone. The run stops before it writes a file.
func TestNewZone(t *testing.T) {
	const isolated = "the zone has a different region, or there is no proof that it has no pull zone"
	const form = "the answer about the password does not have the known form for this zone"
	file := func(a *account) string { return filepath.Join(a.dir, base.KeyDir, ".env") }
	for _, x := range []struct {
		name, want string
		change     func(a *account)
	}{
		{"pull zone", isolated, func(a *account) {
			a.list = func(s string) string { return strings.ReplaceAll(s, `"PullZones":[]`, `"PullZones":[{"Id":9}]`) }
		}},
		{"no answer about pull zones", isolated, func(a *account) {
			a.list = func(s string) string { return strings.ReplaceAll(s, `,"PullZones":[]`, "") }
		}},
		{"other region", isolated, func(a *account) {
			a.list = func(s string) string {
				return strings.ReplaceAll(s, `"Region":"`+string(platform.Regions[0].Zone)+`"`, `"Region":"XX"`)
			}
		}},
		{"zone vanishes", "the zone is not in the list", func(a *account) {
			a.list = func(s string) string {
				if a.count(listZones) == 3 {
					return "[]"
				}
				return s
			}
		}},
		{"unknown ID", "the ID does not have the known form", func(a *account) {
			a.list = func(s string) string {
				if a.count(listZones) == 2 {
					return strings.ReplaceAll(s, `"Id":77`, `"Id":"zone-77"`)
				}
				return s
			}
		}},
		{"password with one more line", form, func(a *account) {
			a.password = func(s string) string { return s + "AWS_PULL_ZONE=files.example.com\n" }
		}},
		{"password two times", form, func(a *account) {
			a.password = func(s string) string { return "AWS_SECRET_ACCESS_KEY=other-password\n" + s }
		}},
		{"short password", form, func(a *account) {
			a.password = func(s string) string { return strings.Replace(s, "key-of-zone-77", "key", 1) }
		}},
		{"file for others", form, func(a *account) {
			a.before = func(line string) {
				if strings.Contains(line, " credentials ") && os.Chmod(file(a), 0o644) != nil {
					t.Error("no file for the password")
				}
			}
		}},
		{"link to a different file", form, func(a *account) {
			other := filepath.Join(t.TempDir(), "file")
			a.before = func(line string) {
				if strings.Contains(line, " credentials ") && errors.Join(os.WriteFile(other, nil, 0o600), os.Remove(file(a)), os.Symlink(other, file(a))) != nil {
					t.Error("no file for the password")
				}
			}
		}},
	} {
		t.Run(x.name, func(t *testing.T) {
			a, s := newSandbox(t)
			x.change(a)
			key, err := s.Create(t.Context())
			if wantError(t, err, x.want); key != "" || a.zones["77"] == "" {
				t.Errorf("key %q, zones %v", key, a.zones)
			}
			if err := next(a).load(t).Remove(t.Context()); err != nil {
				t.Error(err)
			}
			a.only()
		})
	}
}

func (s *Sandbox) load(t *testing.T) *Sandbox {
	t.Helper()
	if err := s.Load(); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestTakenName has a different zone with the name of the run before the creation.
func TestTakenName(t *testing.T) {
	a, s := newSandbox(t)
	a.before = func(line string) {
		if strings.HasPrefix(line, listZones) {
			a.zones["6"] = s.zone.Name
		}
	}
	err := s.Frame(t.Context(), func(ctx context.Context) error { _, err := s.Create(ctx); return err }, func(base.End) any { return nil })
	wantError(t, err, "a resource already has the name mpg-ret-")
	if a.zones["6"] == "" || a.count("storage zones create ")+a.count("storage zones delete ") > 0 {
		t.Errorf("zones %v after %q", a.zones, a.calls)
	}
	if _, err := os.Stat(filepath.Join(a.dir, bookFile)); !os.IsNotExist(err) {
		t.Error("the run saves a zone that it did not create")
	}
}

// TestSecondZone has two zones with the name of the run. Nobody knows which one is from the
// run, so nothing goes.
func TestSecondZone(t *testing.T) {
	const both = "more than one app or zone has this name"
	a, s := newSandbox(t)
	a.before = func(line string) {
		if strings.HasPrefix(line, "storage zones create ") {
			// A kill during the creation needs this file.
			text, err := os.ReadFile(filepath.Join(a.dir, bookFile))
			if err != nil || !strings.Contains(string(text), s.zone.Name) {
				t.Errorf("the name is not on the disk before the creation: %s", text)
			}
			a.zones["78"] = s.zone.Name
		}
	}
	_, err := s.Create(t.Context())
	wantError(t, err, both)
	wantError(t, next(a).load(t).Remove(t.Context()), both)
	if len(a.zones) != 3 || a.count(listZones) != 3 { // One look each, because a new look changes nothing.
		t.Errorf("zones %v after %q", a.zones, a.calls)
	}
	delete(a.zones, "78")
	if err := next(a).load(t).Remove(t.Context()); err != nil {
		t.Error(err)
	}
	a.only()
}

// TestOtherZone has a different zone with a part of the identity. Nothing goes.
func TestOtherZone(t *testing.T) {
	for name, change := range map[string]func(*account){
		"other name for the ID": func(a *account) { a.zones["77"] = "customer" },
		"other ID for the name": func(a *account) { a.zones["78"] = a.zones["77"]; delete(a.zones, "77") },
		"second ID":             func(a *account) { a.zones["78"] = a.zones["77"] },
		"the ID is a name":      func(a *account) { a.zones["78"] = "77" },
	} {
		t.Run(name, func(t *testing.T) {
			a, s := died(t)
			change(a)
			before := maps.Clone(a.zones)
			err := s.Remove(t.Context())
			wantError(t, err, "NOT REMOVED: zone mpg-ret-")
			wantError(t, err, "the name and the ID do not belong together")
			if !maps.Equal(a.zones, before) || a.count("storage zones delete ") > 0 {
				t.Errorf("zones %v after %q", a.zones, a.calls)
			}
		})
	}
}

// TestLateZone has a zone that appears after a creation without an answer.
func TestLateZone(t *testing.T) {
	a, s := newSandbox(t)
	s.Time.Late, a.lost = time.Minute, true
	if _, err := s.Create(t.Context()); err == nil {
		t.Fatal("a creation without an answer counts")
	}
	a.list = func(text string) string {
		if a.count(listZones) < 8 {
			return "[]"
		}
		return text
	}
	s = next(a).load(t)
	s.Time.Late = time.Minute
	if err := s.Remove(t.Context()); err != nil || s.Book.ID != "77" {
		t.Errorf("%v, book %+v", err, s.Book)
	}
	a.only()
}

// TestLooks changes single answers during the cleanup. Only three good looks one after the other
// prove the end.
func TestLooks(t *testing.T) {
	for _, x := range []struct {
		name string
		// wrong has the numbers of the lists with this text.
		wrong          []int
		text           string
		silent, refuse int
		lists, deletes int
	}{
		{name: "no fault", lists: 4, deletes: 1},
		{name: "first list is damaged", wrong: []int{1}, text: "?", lists: 5, deletes: 1},
		{name: "last list is damaged", wrong: []int{4}, text: "?", lists: 7, deletes: 1},
		{name: "zone comes back for one look", wrong: []int{4}, text: "zone", lists: 7, deletes: 1},
		{name: "deletion without an answer", silent: 1, lists: 5, deletes: 1},
		{name: "last deletion without an answer", refuse: 2, silent: 1, lists: 6, deletes: 3},
	} {
		t.Run(x.name, func(t *testing.T) {
			a, s := died(t)
			a.silent, a.refuse = x.silent, x.refuse
			a.list = func(text string) string {
				if slices.Contains(x.wrong, a.count(listZones)) {
					return strings.Replace(x.text, "zone", `[{"Id":77,"Name":"`+a.created+`"}]`, 1)
				}
				return text
			}
			if err := s.Remove(t.Context()); err != nil {
				t.Error(err)
			}
			a.only()
			if got := next(a).load(t).Book; len(got.Absent) != 3 || got.Absent[0].Zones != 1 || got.Absent[2].At.Before(got.Absent[0].At) {
				t.Errorf("book %+v", got)
			}
			if lists, deletes := a.count(listZones), a.count("storage zones delete "); lists != x.lists || deletes != x.deletes {
				t.Errorf("%d lists and %d deletions, want %d and %d", lists, deletes, x.lists, x.deletes)
			}
		})
	}
}

// TestLongCleanup has a zone that stays. The limit of the complete cleanup ends it.
func TestLongCleanup(t *testing.T) {
	a, s := died(t)
	a.idle = true
	s.Time.Gone, s.Time.Cleanup = time.Minute, 100*time.Millisecond
	began := time.Now()
	if err := s.Remove(t.Context()); !errors.Is(err, context.DeadlineExceeded) || time.Since(began) > 30*time.Second {
		t.Errorf("%v after %s", err, time.Since(began))
	}
}

// hanging is a CLI that never answers one command.
type hanging struct {
	*account
	line string
}

func (h hanging) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	if strings.HasPrefix(strings.Join(args, " "), h.line) {
		select {
		case <-ctx.Done():
			return base.Reply{}, ctx.Err()
		case <-time.After(30 * time.Second):
			h.t.Errorf("no time limit for %q", args)
		}
	}
	return h.account.Run(ctx, dir, args)
}

func TestHangingCommand(t *testing.T) {
	for _, line := range []string{"--version", "storage zones create "} {
		a, s := newSandbox(t)
		s.CLI, s.Time.Call, s.Time.Change = hanging{a, line}, 50*time.Millisecond, 50*time.Millisecond
		if _, err := s.Create(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: %v", line, err)
		}
	}
}

// TestOldRuns cleans run folders of the build before the common base.
func TestOldRuns(t *testing.T) {
	folder := func(t *testing.T, name string) (*account, *Sandbox) {
		a, s := newSandbox(t)
		text, err := os.ReadFile(filepath.Join("testdata/old", name, bookFile))
		if err != nil {
			t.Fatal(err)
		}
		// Such a run can have the password on the disk.
		if err := errors.Join(os.WriteFile(filepath.Join(a.dir, bookFile), text, 0o600), os.Mkdir(filepath.Join(a.dir, base.PrivateDir), 0o700),
			os.WriteFile(filepath.Join(a.dir, base.PrivateDir, ".env"), []byte("secret"), 0o600)); err != nil {
			t.Fatal(err)
		}
		s.load(t)
		a.zones["77"], a.created = s.Book.Name, s.Book.Name
		return a, s
	}
	noPassword := func(t *testing.T, a *account) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(a.dir, base.PrivateDir)); !os.IsNotExist(err) {
			t.Error("the password stays")
		}
	}

	t.Run("open", func(t *testing.T) {
		a, s := folder(t, "open")
		containers := []string{}
		s.Local = func(run string) error { containers = append(containers, run); return errors.New("no Docker") }
		wantError(t, s.Remove(t.Context()), "no Docker")
		a.only()
		noPassword(t, a)
		if got := next(a).load(t).Book; got.ID != "77" || len(got.Absent) != 3 || !slices.Equal(containers, []string{got.Name}) {
			t.Errorf("book %+v, containers of %q", got, containers)
		}
	})
	t.Run("closed", func(t *testing.T) {
		a, s := folder(t, "closed")
		before := s.Book
		if err := s.Remove(t.Context()); err != nil {
			t.Error(err)
		}
		// The proof is there, so the zone with this ID can only be a different one.
		if !slices.Equal(a.calls, []string{"--version"}) || len(a.zones) != 2 {
			t.Errorf("commands %q", a.calls)
		}
		if got := next(a).load(t).Book; !slices.Equal(got.Absent, before.Absent) || got.ID != before.ID {
			t.Errorf("book %+v, want %+v", got, before)
		}
	})
	t.Run("other version", func(t *testing.T) {
		a, s := folder(t, "open")
		a.version = platform.HelpVersion + "1"
		wantError(t, s.Remove(t.Context()), "the CLI does not have the version")
		noPassword(t, a)
		if len(a.zones) != 2 || len(a.calls) != 1 {
			t.Errorf("zones %v after %q", a.zones, a.calls)
		}
	})
	t.Run("relative path", func(t *testing.T) {
		a, s := folder(t, "open")
		t.Chdir(filepath.Dir(a.dir))
		s.Dir = filepath.Base(a.dir)
		wantError(t, s.Remove(t.Context()), "needs an absolute path")
		if len(a.calls) > 0 {
			t.Errorf("commands %q", a.calls)
		}
	})
}

// TestOneProcess starts the cleanup of a run that still works. It touches nothing, also not the
// containers. The cleanup of the run itself does not remove the zone, so its end is a failure.
func TestOneProcess(t *testing.T) {
	a, s := newSandbox(t)
	var end base.End
	err := s.Frame(t.Context(), func(ctx context.Context) error {
		if _, err := s.Create(ctx); err != nil {
			return err
		}
		n, other := len(a.calls), next(a).load(t)
		other.Local = func(string) error { t.Error("the cleanup removes the containers"); return nil }
		wantError(t, other.Remove(ctx), "a different process uses this run")
		if len(a.calls) != n {
			t.Errorf("commands %q", a.calls[n:])
		}
		a.refuse = 1e9
		return nil
	}, func(e base.End) any { end = e; return e })
	wantError(t, err, "NOT REMOVED: zone "+a.created+", ID \"77\"")
	if end.Result != "fail" || end.Cleanup != "incomplete" || !strings.Contains(end.Problems, "NOT REMOVED") {
		t.Errorf("%+v", end)
	}
	a.refuse = 0
	if err := next(a).load(t).Remove(t.Context()); err != nil {
		t.Error(err)
	}
	a.only()
}

// TestPermitted sends commands that the tool never sends at this moment. None of them starts.
func TestPermitted(t *testing.T) {
	a, s := newSandbox(t)
	key, err := s.Create(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	const tail = " --profile default --output json"
	n := len(a.calls)
	for _, x := range []struct{ dir, line, want string }{
		{base.EmptyDir, "storage zones delete 77 --force" + tail, "not permitted"}, // Only the cleanup.
		{base.EmptyDir, "storage zones create " + a.created + " --region DE --tier ssd --s3 --no-link --force" + tail, "not permitted"},
		{base.EmptyDir, "storage zones credentials 77 --connection s3 --save-env" + tail, "not permitted"},
		{base.KeyDir, "storage zones credentials 5 --connection s3 --save-env" + tail, "not permitted"},
		{base.PrivateDir, "storage zones list" + tail, "not permitted"},
		{base.EmptyDir, "storage zones list --profile customer --output json", "not permitted"},
		{base.EmptyDir, "apps list" + tail, "not permitted"},
		{base.EmptyDir, "storage zones list " + key + tail, "a secret must not be in a command"},
	} {
		wantError(t, s.session().Change(t.Context(), x.dir, time.Second, strings.Fields(x.line)), x.want)
	}
	s.session().Closing = true
	wantError(t, s.session().Change(t.Context(), base.EmptyDir, time.Second, strings.Fields("storage zones delete 5 --force"+tail)), "not permitted")
	// After a stop, no command starts, also not a permitted one.
	dead, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.session().Change(dead, base.EmptyDir, time.Second, strings.Fields("storage zones delete 77 --force"+tail)); !errors.Is(err, context.Canceled) {
		t.Errorf("a deletion after a stop gives %v", err)
	}
	if err := s.session().Version(dead); !errors.Is(err, context.Canceled) {
		t.Errorf("a command after a stop gives %v", err)
	}
	if len(a.calls) != n {
		t.Errorf("commands %q", a.calls[n:])
	}
}

// TestPanic ends the test in the middle. The result is a failure, and the zone goes.
func TestPanic(t *testing.T) {
	a, s := newSandbox(t)
	var end base.End
	func() {
		defer func() {
			if got := recover(); got != "planted" {
				t.Errorf("the run hides the panic: %v", got)
			}
		}()
		s.Frame(t.Context(), func(ctx context.Context) error {
			if _, err := s.Create(ctx); err != nil {
				return err
			}
			panic("planted")
		}, func(e base.End) any { end = e; return e })
	}()
	if a.only(); end.Result != "fail" || end.Cleanup != "complete" {
		t.Errorf("%+v", end)
	}
}

// TestOnlyReads uses a zone without the right of the tool to write.
func TestOnlyReads(t *testing.T) {
	server, _ := sandbox(t)
	server.Write("customer/file", []byte("x"))
	z, err := files.Local(fmt.Sprintf("127.0.0.1:%d", server.Port), testZone, testKey, s3.Region, server.CA)
	if err != nil {
		t.Fatal(err)
	}
	if found, err := z.List(t.Context()); err != nil || len(found) == 0 {
		t.Errorf("%v %v", found, err)
	}
	wantError(t, z.Clear(t.Context(), func(string, int64) bool { return true }), "does not permit a change")
	if _, there := server.Read("customer/file"); !there {
		t.Error("the file is gone")
	}
}
