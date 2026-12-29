package tls

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// The checks here are not of this tool: their packages test them. These cases show that the tool
// calls each one, and what it does with the refusal.

// altered changes the answers of the stand-in.
type altered struct {
	base.CLI
	change func(call, out string) string
}

func (a altered) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	r, err := a.CLI.Run(ctx, dir, args)
	r.Out = []byte(a.change(strings.Join(args, " "), string(r.Out)))
	return r, err
}

// TestSharedChecks breaks one answer that a shared check reads. The run must fail, and must send no
// command that comes later than this check.
func TestSharedChecks(t *testing.T) {
	const removal = "apps undeploy, apps delete"
	for _, x := range []struct {
		what, want string
		// change gets the name of the app of the run, and tells with deployed if the deployment started.
		change func(name string, deployed bool, call, out string) string
		// never has the commands that must not start, and stays tells that the app is still there.
		never string
		stays bool
	}{
		{"other version of the CLI", "the CLI does not have the version", func(_ string, _ bool, call, out string) string {
			if call == "--version" {
				return "bunny/9.9.9 linux-x64\n"
			}
			return out
		}, "apps deploy", false},
		{"the name is not free", "the name", func(name string, deployed bool, call, out string) string {
			if strings.HasPrefix(call, "apps list") && !deployed {
				return strings.Replace(out, "production-app", name, 1)
			}
			return out
		}, "apps deploy, " + removal, false},
		{"a second app with this name", "more than one app", func(name string, deployed bool, call, out string) string {
			if strings.HasPrefix(call, "apps list") && deployed {
				return strings.Replace(out, "production-app", name, 1)
			}
			return out
		}, "endpoints add, " + removal, true},
		{"the ID has a different name", "do not belong together", func(name string, deployed bool, call, out string) string {
			if strings.HasPrefix(call, "apps list") && deployed {
				return strings.Replace(out, name, "other", 1)
			}
			return out
		}, "endpoints add, " + removal, true},
		{"a different image", "digest", func(_ string, _ bool, call, out string) string {
			if strings.HasPrefix(call, "apps show") {
				return strings.ReplaceAll(out, strings.Repeat("ab", 32), strings.Repeat("cd", 32))
			}
			return out
		}, "endpoints add", false},
		{"a script without its end", "the command did not end normally", func(_ string, _ bool, call, out string) string {
			return strings.Replace(out, "@tls exit=0", "", 1)
		}, "endpoints add", false},
	} {
		t.Run(x.what, func(t *testing.T) {
			t.Parallel()
			f := newFake()
			d := driver(f)
			looks := 0
			d.CLI = altered{f, func(call, out string) string {
				deployed := strings.Contains(strings.Join(f.Calls, "\n"), "apps deploy")
				if x.what == "the ID has a different name" && deployed && strings.HasPrefix(call, "apps list") {
					if looks++; looks == 1 { // The run must learn the ID first.
						return out
					}
				}
				return x.change(d.Book.App.Name, deployed, call, out)
			}}
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err == nil || !strings.Contains(err.Error(), x.want) || s.Result != Fail {
				t.Fatalf("%+v %v", s, err)
			}
			for _, never := range strings.Split(x.never, ", ") {
				if strings.Contains(strings.Join(f.Calls, "\n"), never) {
					t.Errorf("the run sent %q", never)
				}
			}
			if stays := len(f.inApp) > 0 && f.find(database) != nil; stays != x.stays || x.stays && s.Cleanup != "incomplete" {
				t.Errorf("the app stays: %v, cleanup %q", stays, s.Cleanup)
			}
			safe(t, f, d)
		})
	}
}

// TestSharedRoot starts nothing next to too many open runs, or next to one that nobody can read.
func TestSharedRoot(t *testing.T) {
	s, full, unknown, open := spec(t), root(t), root(t), root(t)
	for range 3 {
		if _, _, err := base.Reserve(full, s.config(), simulated); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(unknown, "00000001"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o755); err != nil {
		t.Fatal(err)
	}
	for dir, want := range map[string]string{full: "3 runs are open in this folder", unknown: "missing or damaged: 00000001", open: "needs the mode 700"} {
		f := newFake()
		if _, err := driver(f).Run(t.Context(), dir, s); err == nil || !strings.Contains(err.Error(), want) || len(f.Calls) > 0 {
			t.Errorf("%v, commands %q", err, f.Calls)
		}
	}
}

// TestSharedCleanup ends a dead run from only its folder, and refuses a folder that is not from
// such a run. A refusal comes before the first command.
func TestSharedCleanup(t *testing.T) {
	f := newFake()
	d := driver(f)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	parent, dead := root(t), root(t)
	d.Log = func(line string) {
		if !strings.HasPrefix(line, "# Log in with TLS") {
			return
		}
		cancel() // The dead process does nothing more.
		if err := os.CopyFS(dead, os.DirFS(parent)); err != nil {
			t.Error(err)
		}
		dir, sent := filepath.Join(dead, d.Book.Run), len(f.Calls)
		other := driver(f)
		other.Class = "other"
		if err := other.Cleanup(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "must stay apart") {
			t.Errorf("a different class: %v", err)
		}
		if err := driver(f).Cleanup(t.Context(), d.Book.Run); err == nil || !strings.Contains(err.Error(), "absolute path") {
			t.Errorf("no absolute path: %v", err)
		}
		if n := len(f.Calls) - sent; n > 0 {
			t.Errorf("%d commands after a refusal", n)
		}
		next := driver(f)
		if err := next.Cleanup(t.Context(), dir); err != nil {
			t.Fatal(err)
		}
		next.spec = d.spec // clean compares the region.
		clean(t, f, next)
	}
	if _, err := d.Run(ctx, parent, spec(t)); err == nil {
		t.Error("the run did not stop")
	}
}

// TestLeakedEvidence saves no result with the address of this computer.
func TestLeakedEvidence(t *testing.T) {
	f, d := newACME(t, Staging, "")
	f.more = []string{"[magic] - The reason: SIMULATED refusal of " + first}
	s, err := d.Run(t.Context(), root(t), spec(t))
	if err == nil || !strings.Contains(err.Error(), "so nothing is saved") || s.Result != Fail || s.Cleanup != "complete" {
		t.Fatalf("%+v %v", s, err)
	}
	clean(t, f.fake, d) // Also without the address in the folder.
}

// TestChangedLedger refuses a record that no run can have, before the first command. The command
// cleanup could change a foreign app with it.
func TestChangedLedger(t *testing.T) {
	const run = "5b965fd6"
	for what, x := range map[string][2]string{
		"the name of a foreign app":   {`"mpg-rel-` + run + `-persistence"`, `"production-app"`},
		"the name of a second run":    {`"mpg-rel-` + run, `"mpg-rel-00000001`},
		"the app of a different tool": {run + `-persistence"`, run + `-backups"`},
		"an unknown state":            {`"owned"`, `"there"`},
		"an unknown field":            {`"closed"`, `"other": 1, "closed"`},
		"a different track":           {`"track": "persistence"`, `"track": "soak"`},
		"an ID that is an option":     {`"id": "`, `"id": "-`},
	} {
		t.Run(what, func(t *testing.T) {
			parent := root(t)
			dir := filepath.Join(parent, run)
			if err := os.CopyFS(dir, os.DirFS("testdata/old/open")); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, base.LedgerFile)
			text, err := os.ReadFile(path)
			if err != nil || !strings.Contains(string(text), x[0]) {
				t.Fatalf("no %s in the ledger: %v", x[0], err)
			}
			if err := os.WriteFile(path, []byte(strings.Replace(string(text), x[0], x[1], 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			f, s := newFake(), spec(t)
			d := driver(f)
			if err := d.Cleanup(t.Context(), dir); err == nil || !strings.Contains(err.Error(), "missing or damaged: "+run) || len(f.Calls) > 0 {
				t.Errorf("cleanup: %v, commands %q", err, f.Calls)
			}
			d.Case = Long
			if _, err := d.Run(t.Context(), parent, s); err == nil || !strings.Contains(err.Error(), "missing or damaged: "+run) || len(f.Calls) > 0 {
				t.Errorf("production-renewal: %v, commands %q", err, f.Calls)
			}
		})
	}
}

// TestLogHidesClient has a network error with the address of this computer. The base logs each failed
// look, so no error of a look can have the text of the network.
func TestLogHidesClient(t *testing.T) {
	f := newFake()
	d := driver(f)
	dial, failed := d.Dial, 0
	d.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
		if failed++; failed < 3 {
			return nil, errors.New("read tcp4 " + first + ":40000: SIMULATED")
		}
		return dial(ctx, network, address)
	}
	var log strings.Builder
	d.Log = func(line string) { log.WriteString(line + "\n") }
	s := spec(t)
	s.Witness = 0
	if got, err := d.Run(t.Context(), root(t), s); err != nil || got.Result != Partial {
		t.Fatalf("%+v %v", got, err)
	}
	if text := log.String(); strings.Contains(text, first) || !strings.Contains(text, "# the login ended with unknown") {
		t.Errorf("the log: %s", text)
	}
	clean(t, f, d)
}

// TestDamagedAtCleanup has a record that nobody can read at the end of the run. The result must still
// have the record from the memory, and must not call the cleanup complete.
func TestDamagedAtCleanup(t *testing.T) {
	f := newFake()
	d := driver(f)
	d.Log = func(line string) {
		if line == "# Clean up" {
			if err := os.WriteFile(filepath.Join(d.Dir, base.LedgerFile), nil, 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	s := spec(t)
	s.Witness = 0
	got, err := d.Run(t.Context(), root(t), s)
	if err == nil || !strings.Contains(err.Error(), "missing or damaged") || got.Result != Fail || got.Cleanup != "incomplete" || got.Ledger == nil || got.Ledger.App.ID == "" {
		t.Fatalf("%+v %v", got, err)
	}
	if strings.Contains(strings.Join(f.Calls, "\n"), "apps delete") {
		t.Error("the cleanup deleted an app without a record")
	}
	safe(t, f, d)
}
