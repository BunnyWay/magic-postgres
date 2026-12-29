package base

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// setup is a configuration of a tool with one app and one zone.
type setup struct {
	Word string `json:"word"`
}

func (setup) Check() error    { return nil }
func (setup) Account() string { return "SIMULATED" }
func (setup) Parts() Parts {
	return Parts{App: "app", Zone: true, Volume: "data", Region: platform.Regions[0].Apps}
}

// session is a run that permits everything. The tests here have only what the stand-ins of the
// tools do not have.
func session(t *testing.T, cli program) *Session[setup] {
	t.Helper()
	s := &Session[setup]{Book: NewLedger(setup{}, "0123abcd", "simulated"), Class: "simulated", Time: Normal, Shape: Recorded}
	s.Runner = Runner{CLI: cli, Dir: t.TempDir(), Log: func(string) {}, Permit: func(string, []string) error { return nil }}
	return s
}

func TestSafeRoot(t *testing.T) {
	top := t.TempDir()
	inside, link := filepath.Join(top, "repository", "deep", "runs"), filepath.Join(top, "link")
	if err := errors.Join(os.MkdirAll(inside, 0o700), os.Mkdir(filepath.Join(top, "repository", ".git"), 0o700),
		os.Symlink(filepath.Dir(inside), link)); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct{ name, root, class, want string }{
		{"in a repository", inside, ClassPlatform, "has .git"},
		{"behind a link", filepath.Join(link, "runs"), ClassPlatform, "has .git"},
		{"a link", link, "simulated", "absolute path"},
		{"stand-in", filepath.Join(link, "runs"), "simulated", ""},
	} {
		if err := SafeRoot(x.root, x.class); (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.name, err)
		}
	}
}

// TestTwoResources has two apps with the name of the run after one creation.
func TestTwoResources(t *testing.T) {
	s := session(t, func(context.Context, string, []string) (Reply, error) {
		return Reply{Out: []byte(`[{"id": "one", "name": "mpg-rel-0123abcd-app", "status": "active"}, {"id": "two", "name": "mpg-rel-0123abcd-app", "status": "active"}]`)}, nil
	})
	s.Book.App.State = Creating
	_, err := s.Find(t.Context(), s.Book.App)
	if _, final := errors.AsType[Fatal](err); !final || !errors.Is(err, ErrTwice) || !strings.Contains(err.Error(), "more than one") || s.Book.App.ID != "" {
		t.Errorf("%v, ID %q", err, s.Book.App.ID)
	}
	s.Book.App.State, s.Book.App.ID = Owned, "one"
	_, err = s.Find(t.Context(), s.Book.App)
	if _, final := errors.AsType[Fatal](err); !final || !errors.Is(err, ErrOther) {
		t.Errorf("a second app next to the known one: %v", err)
	}
}

// TestBeginAfterEnd ends the run during the look for the name. Nothing was created, so the ledger
// must not say that the app can exist: the cleanup would wait for it.
func TestBeginAfterEnd(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	s := session(t, func(context.Context, string, []string) (Reply, error) {
		cancel()
		return Reply{Out: []byte("[]")}, nil
	})
	if err := s.Begin(ctx, s.Book.App); !errors.Is(err, context.Canceled) || s.Book.App.State != Planned {
		t.Errorf("%v, state %s", err, s.Book.App.State)
	}
}

// TestPrivate has a secret that not each reader of .env reads as the same text.
func TestPrivate(t *testing.T) {
	for value, ok := range map[string]bool{"": true, "SIMULATED-password": true, "https://[fd00::1]:8443/SIMULATED": true, "two\nLINES=lines": false, "with a space": false, "$(id)-password": false} {
		s := session(t, nil)
		err := s.Private("app", []byte("{}"), []string{"SECRET_X"}, map[string]string{"SECRET_X": value})
		text, _ := os.ReadFile(filepath.Join(s.Dir, "app", ".env"))
		if (err == nil) != ok || strings.HasPrefix(string(text), "SECRET_X=") != ok {
			t.Errorf("%q: %v, %q", value, err, text)
		}
	}
}

// TestVersion has answers of a CLI that nobody recorded. The commands of a tool are only for the
// known version.
func TestVersion(t *testing.T) {
	const good = platform.HelpVersion + " linux-x64\n"
	for name, x := range map[string]struct {
		reply Reply
		err   error
	}{
		"good":            {reply: Reply{Out: []byte(good)}},
		"older":           {reply: Reply{Out: []byte("0.0.1 linux-x64\n")}},
		"longer number":   {reply: Reply{Out: []byte(platform.HelpVersion + "0 linux-x64\n")}},
		"no number":       {reply: Reply{Out: []byte("linux-x64\n")}},
		"a notice before": {reply: Reply{Out: []byte("new version\n" + good)}},
		"nothing":         {},
		"failed":          {reply: Reply{Out: []byte(good), Code: 1}},
		"no answer":       {reply: Reply{Out: []byte(good)}, err: errors.New("no answer")},
	} {
		s := session(t, func(_ context.Context, _ string, args []string) (Reply, error) {
			if !slices.Equal(args, []string{"--version"}) {
				t.Errorf("%s: the command %q", name, args)
			}
			return x.reply, x.err
		})
		if err := s.Version(t.Context()); (err == nil) != (name == "good") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestCredentials has files .env with a different form or a different value.
func TestCredentials(t *testing.T) {
	good := "AWS_ENDPOINT_URL=https://" + platform.Regions[0].Zone.S3Host() + "\nAWS_ACCESS_KEY_ID=mpg-rel-0123abcd-s3\nAWS_SECRET_ACCESS_KEY=SIMULATED-password\nAWS_REGION=" + platform.Regions[0].Zone.S3Region() + "\n"
	for name, text := range map[string]string{
		"good":            good,
		"quotes":          strings.Replace(good, "SIMULATED-password", `"SIMULATED-password"`, 1),
		"two passwords":   "AWS_SECRET_ACCESS_KEY=SIMULATED-other\n" + good,
		"a command":       strings.Replace(good, "SIMULATED-password", "$(id)-password", 1),
		"a fifth line":    good + "PULL_ZONE=https://zone.example\n",
		"short password":  strings.Replace(good, "SIMULATED-password", "s3", 1),
		"different zone":  strings.Replace(good, "0123abcd", "0123abce", 1),
		"different place": strings.Replace(good, "AWS_REGION=", "AWS_REGION=x", 1),
		"no TLS":          strings.Replace(good, "https://", "", 1),
		"different host":  strings.Replace(good, platform.Regions[0].Zone.S3Host(), "s3.example", 1),
	} {
		t.Run(name, func(t *testing.T) {
			s := session(t, func(_ context.Context, dir string, args []string) (Reply, error) {
				if got := strings.Join(args, " "); got != "storage zones credentials 5001 --connection s3 --read-only --save-env --profile SIMULATED --output json" {
					t.Errorf("the command %q", got)
				}
				return Reply{}, os.WriteFile(filepath.Join(dir, ".env"), []byte(text), 0o600)
			})
			s.Book.Zone.ID, s.Book.Zone.State = "5001", Owned
			if err := os.MkdirAll(filepath.Join(s.Dir, PrivateDir), 0o700); err != nil {
				t.Fatal(err)
			}
			host, key, err := s.Credentials(t.Context(), KeyDir, "--read-only")
			if ok := name == "good" || name == "quotes"; ok != (err == nil) || ok && (host != platform.Regions[0].Zone.S3Host() || key != "SIMULATED-password" || !s.Leaks(key)) {
				t.Errorf("%q %v", host, err)
			}
			if s.Leaks("storage zones delete --profile s3") {
				t.Error("a short password would stop the cleanup")
			}
			if _, err := os.Stat(filepath.Join(s.Dir, KeyDir)); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the file with the password stays: %v", err)
			}
		})
	}
}

// TestStartWithoutLink has folders where the field id of the CLI does not name the app. A
// deployment could create a second app, or change a different one.
func TestStartWithoutLink(t *testing.T) {
	for name, text := range map[string]string{
		"different file":      `{"id": "SIM2"}`, // old.json has the correct ID.
		"different field":     `{"id": "SIM2", "last": "SIM1"}`,
		"ID of a container":   `{"containers": {"db": {"id": "SIM1"}}}`,
		"field in a new form": `{"ID": "SIM1"}`,
		"two IDs":             `{"id": "SIM2", "id": "SIM1"}`,
		"half a file":         `{"id": "SIM1"`,
	} {
		t.Run(name, func(t *testing.T) {
			s := session(t, func(_ context.Context, _ string, args []string) (Reply, error) {
				if args[1] == "deploy" {
					t.Error("a deployment started")
				}
				return Reply{Out: []byte(`[{"id": "SIM1", "name": "mpg-rel-0123abcd-app", "status": "active"}]`)}, nil
			})
			s.Time.Ready, s.Time.Poll = time.Second, time.Millisecond
			s.Book.App.State, s.Book.App.ID = Owned, "SIM1"
			link := filepath.Join(s.Dir, LinkFile)
			if err := errors.Join(os.MkdirAll(filepath.Dir(link), 0o700), os.WriteFile(link, []byte(text), 0o600),
				os.WriteFile(filepath.Join(filepath.Dir(link), "old.json"), []byte(`{"id": "SIM1"}`), 0o600)); err != nil {
				t.Fatal(err)
			}
			nothing := func() error { return nil }
			err := s.StartApp(t.Context(), []string{"apps", "deploy"}, nothing, nothing)
			if err == nil || !strings.Contains(err.Error(), "BLOCKED") || !s.Book.StartAsked.IsZero() {
				t.Errorf("%v", err)
			}
		})
	}
}

// TestReserveAll has a root folder with other folders, and a test with several apps. All of them get
// a place, or none.
func TestReserveAll(t *testing.T) {
	root := t.TempDir()
	if err := errors.Join(os.Chmod(root, 0o700), os.Mkdir(filepath.Join(root, "group"), 0o700)); err != nil {
		t.Fatal(err)
	}
	reserve := func(n int, others ...string) ([]*Ledger[setup], error) {
		return ReserveAll(root, "simulated", others, make([]setup, n)...)
	}
	if _, err := reserve(1); err == nil {
		t.Error("an unknown folder can be an open run")
	}
	if _, err := reserve(4, "group"); err == nil || !strings.Contains(err.Error(), "needs 4 of 3 places") {
		t.Errorf("too many apps: %v", err)
	}
	list, err := reserve(2, "group")
	if err != nil || len(list) != 2 || list[0].Run == list[1].Run {
		t.Fatalf("%v %v", list, err)
	}
	if _, err := reserve(2, "group"); err == nil || !strings.Contains(err.Error(), "2 runs are open") {
		t.Errorf("a place too many: %v", err)
	}
	if runs, err := Runs[setup](root, []string{"group"}); err != nil || len(runs) != 2 {
		t.Errorf("a refused test left a folder: %v %v", runs, err)
	}
	// One damaged ledger does not hide the other runs from a cleanup.
	first, second := filepath.Join(root, list[0].Run), filepath.Join(root, list[1].Run)
	if err := os.WriteFile(filepath.Join(first, LedgerFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runs, err := Runs[setup](root, []string{"group"}); err == nil || len(runs) != 1 || runs[second] == nil {
		t.Errorf("%v %v", runs, err)
	}
	if _, err := reserve(1, "group"); err == nil {
		t.Error("a damaged run can be open")
	}
}

// TestRedeploy has a deployment without a good answer. The app can still start, so the ledger must
// not say that it started, and nobody sends it again.
func TestRedeploy(t *testing.T) {
	for name, x := range map[string]struct {
		code          int
		change        error
		started, sent bool
	}{
		"good":            {0, nil, true, true},
		"no good answer":  {1, nil, false, true},
		"no new settings": {0, errors.New("no settings"), false, false},
	} {
		calls := 0
		var s *Session[setup]
		s = session(t, func(context.Context, string, []string) (Reply, error) {
			calls++
			if l, err := read[setup](s.Dir); err != nil || l.StartAsked.IsZero() || l.Started {
				t.Errorf("%s: the ledger does not have the start before the command: %v", name, err)
			}
			return Reply{Code: x.code}, nil
		})
		s.Book.App.State, s.Book.App.ID, s.Book.Started = Owned, "SIM1", true
		link := filepath.Join(s.Dir, LinkFile)
		if err := errors.Join(os.MkdirAll(filepath.Dir(link), 0o700), os.WriteFile(link, []byte(`{"id": "SIM1"}`), 0o600)); err != nil {
			t.Fatal(err)
		}
		sent, err := s.Redeploy(t.Context(), []string{"apps", "deploy"}, func() error { return x.change })
		if err != x.change || (sent != nil) != (x.code != 0) || (calls == 1) != x.sent || s.Book.Started != x.started || s.Book.StartAsked.IsZero() {
			t.Errorf("%s: %d commands, started=%t: %v, %v", name, calls, s.Book.Started, sent, err)
		}
	}
}

// TestSeveral shows that a failed look makes the looks before it worthless, and that a Fatal ends them.
func TestSeveral(t *testing.T) {
	bad, final := errors.New("bad"), Stop("final")
	for _, x := range []struct {
		looks []error
		want  int // How many looks there are.
		err   string
	}{
		{[]error{nil, nil, nil}, 3, ""},
		{[]error{nil, nil, bad, nil, nil, nil}, 6, ""},
		{[]error{nil, nil, final, nil}, 3, "final"},
	} {
		s, n := session(t, nil), 0
		s.Time.Poll, s.Time.Looks = time.Millisecond, 3
		err := s.Several(t.Context(), time.Minute, "proof", func() error {
			n++
			return x.looks[n-1]
		})
		if n != x.want || (err == nil) != (x.err == "") || err != nil && err.Error() != x.err {
			t.Errorf("%v: %d looks, %v", x.looks, n, err)
		}
	}
}

// TestLockFile has one lock for each file, and none of them is the lock of the folder.
func TestLockFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "other.lock")
	unlock, err := LockFile(path, "busy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := LockFile(path, "busy"); err == nil || err.Error() != "busy" {
		t.Errorf("a second process: %v", err)
	}
	folder, err := Lock(dir, "busy")
	if err != nil {
		t.Fatalf("the folder has its own lock: %v", err)
	}
	folder()
	unlock()
	if unlock, err = LockFile(path, "busy"); err != nil {
		t.Fatalf("after the end of the first process: %v", err)
	}
	unlock()
}
