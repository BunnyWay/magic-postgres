package base

import (
	"context"
	"errors"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// setup is a configuration of a tool with one app and one zone.
type setup struct{}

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
	if _, final := errors.AsType[Fatal](err); !final || !strings.Contains(err.Error(), "more than one") || s.Book.App.ID != "" {
		t.Errorf("%v, ID %q", err, s.Book.App.ID)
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
			s := session(t, func(_ context.Context, dir string, _ []string) (Reply, error) {
				return Reply{}, os.WriteFile(filepath.Join(dir, ".env"), []byte(text), 0o600)
			})
			s.Book.Zone.ID, s.Book.Zone.State = "5001", Owned
			if err := os.MkdirAll(filepath.Join(s.Dir, PrivateDir), 0o700); err != nil {
				t.Fatal(err)
			}
			host, key, err := s.credentials(t.Context())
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
