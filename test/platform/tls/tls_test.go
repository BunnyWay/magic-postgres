package tls

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/hex"
	"encoding/json/v2"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const (
	simulated = "simulated"
	// begin is the mark of this tool before the output of each script.
	begin = "@tls begin"
)

func TestMain(m *testing.M) {
	ownFolders, _ = os.MkdirTemp("", "")
	public, err := witness.Key(filepath.Join(ownFolders, "key"))
	if err != nil {
		panic(err)
	}
	witnessKey = public
	code := m.Run()
	os.RemoveAll(ownFolders)
	os.Exit(code)
}

// witnessKey is the public key of the second computer. Its own one is in ownFolders.
var witnessKey string

func write(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The texts of the help are invented.
const (
	addHelp    = "bunny apps endpoints add\n\nOptions:\n --id\n --container\n --type [choices: \"cdn\", \"anycast\"]\n --ssl\n --public-port\n --container-port\n"
	removeHelp = "bunny apps endpoints remove <id>\n\nOptions:\n --id\n -f, --force\n"
)

func canary(s Spec, class string) persistenceRun {
	c := s.config()
	return persistenceRun{Result: "pass", Track: persistence, Class: class, Cleanup: "complete",
		Passed: []base.Step{{Name: "Write rows"}},
		Ledger: &base.Ledger[Config]{Run: "00000001", Class: class, Closed: true, Config: c,
			App: &base.Resource{Kind: platform.App, State: base.Gone, ID: "SIM", Volume: "volume"}}}
}

func spec(t *testing.T) Spec {
	t.Helper()
	s := Spec{Profile: "SIMULATED", Registry: "42", Region: platform.Regions[0].Apps, Minutes: 30, Allowance: 2,
		Image: platform.PublicRepository + ":simulated@sha256:" + strings.Repeat("ab", 32),
		Allow: first, Publish: anycast, Witness: 10, WitnessKey: witnessKey, Help: Help{write(t, addHelp), write(t, removeHelp)},
		Authority: Authority{Image: simulatedGo, Registry: "7", Source: write(t, "source")}}
	return staged(t, proven(t, s, canary(s, simulated)), func(*Summary) {})
}

// staged adds a passed case staging, with one change.
func staged(t *testing.T, s Spec, change func(*Summary)) Spec {
	t.Helper()
	c := Summary{Result: Pass, Class: simulated, Case: Staging, Image: s.Image, Cleanup: "complete", Ledger: canary(s, simulated).Ledger}
	change(&c)
	text, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	s.Staging = write(t, string(text))
	return s
}

func proven(t *testing.T, s Spec, c persistenceRun) Spec {
	t.Helper()
	text, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	s.Canary = write(t, string(text))
	return s
}

func root(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "root")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func driver(f *fake) *Driver {
	fast := base.Normal
	fast.Poll, fast.Late, fast.Ready, fast.Gone = time.Millisecond, 100*time.Millisecond, 400*time.Millisecond, 400*time.Millisecond
	return &Driver{CLI: f, Class: simulated, Time: fast, Dial: f.dial(first), Log: func(string) {}, oneMinute: 50 * time.Millisecond}
}

// helper is the second computer. It reads the request of the run, like a person does.
// change can make its answer wrong.
func helper(t *testing.T, f *fake, d *Driver, source string, change func(*witness.Answer)) {
	d.oneMinute = time.Second
	d.Log = func(s string) {
		if !strings.Contains(s, "WAITING") {
			return
		}
		r, err := witness.Load(filepath.Join(d.Dir, witnessDir, "request.json"))
		if err != nil {
			t.Error(err)
		}
		// Without the key, the program cannot open the password.
		if strings.Contains(s, "./witness -key key -request request.json") != (r.Sealed != "") {
			t.Errorf("wrong command for the second computer: %s", s)
		}
		password, err := r.Open(filepath.Join(ownFolders, "key"))
		if err != nil {
			t.Error(err)
		}
		a, err := witness.Try(context.Background(), f.dial(source), r, password)
		if err != nil {
			t.Error(err)
		}
		if change != nil {
			change(&a)
		}
		if err := a.Save(filepath.Join(d.Dir, witnessDir, "answer.json")); err != nil {
			t.Error(err)
		}
	}
}

// safe proves that no secret and no address of a client is in a command or on the disk,
// and that no command changed a foreign app.
func safe(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	all := strings.Join(f.Calls, "\n")
	filepath.WalkDir(d.Dir, func(path string, e fs.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() {
			text, _ := os.ReadFile(path)
			all += string(text)
		}
		return nil
	})
	for _, s := range append([]string{hunter, first, second, moved, "PRIVATE KEY"}, d.secrets...) {
		if strings.Contains(all, s) {
			t.Error("a secret or an address of a client is in a command or in the folder")
		}
	}
	if m := regexp.MustCompile(`(?m)^apps (undeploy|delete|console|endpoints add|endpoints remove).*foreign.*$`).FindString(all); m != "" {
		t.Errorf("a foreign app is in %q", m)
	}
}

func clean(t *testing.T, f *fake, d *Driver) {
	t.Helper()
	if own, foreign := f.Left(); len(own)+len(foreign) > 0 {
		t.Errorf("still there: %q, and gone: %q", own, foreign)
	}
	if l, err := base.Load[Config](d.Dir); err != nil || !l.Closed {
		t.Errorf("the ledger is open: %v", err)
	}
	if i := slices.IndexFunc(f.Regions, func(r string) bool { return r != d.spec.Region.Code() }); i >= 0 {
		t.Errorf("an app was deployed in %s", f.Regions[i])
	}
	safe(t, f, d)
}

// TestSetting refuses a region that is not in the setting, before the first command.
func TestSetting(t *testing.T) {
	before := platform.Regions
	t.Cleanup(func() { platform.Regions = before })
	s, f, dir := spec(t), newFake(), root(t)
	platform.Regions = []platform.Region{{Apps: "XA", Zone: "XB"}}
	for _, region := range []base.Place{"", "DE", s.Region} {
		s.Region = region
		_, err := driver(f).Run(t.Context(), dir, s)
		if made, _ := os.ReadDir(dir); err == nil || !strings.Contains(err.Error(), "must be one of [XA]") || len(made)+len(f.Calls) > 0 {
			t.Errorf("%q: %v, made %v, commands %q", region, err, made, f.Calls)
		}
	}
	s.Region = "XA"
	d := driver(f)
	helper(t, f, d, second, nil)
	if got, err := d.Run(t.Context(), root(t), s); err != nil || got.Ledger.Config.Region != "XA" {
		t.Fatalf("%+v %v", got, err)
	}
	clean(t, f, d)
}

func TestPass(t *testing.T) {
	f := newFake()
	d := driver(f)
	helper(t, f, d, second, nil)
	s, err := d.Run(t.Context(), root(t), spec(t))
	if err != nil || s.Result != Pass || s.Denial != "proven" || s.Change != "proven" || len(s.Passed) != 13 || s.Endpoint != endRemoved || s.Cleanup != "complete" {
		t.Fatalf("%+v %v", s, err)
	}
	// A simulation never says something about the platform.
	if s.SourceIP != "not-claimed" || s.Class != simulated {
		t.Errorf("source IP %q, class %q", s.SourceIP, s.Class)
	}
	if want := (LogCounts{State: "counted", Open: 1, NoRule: 1, WrongPassword: 1}); s.Logs != want {
		t.Errorf("%+v", s.Logs)
	}
	// Six correct logins, one wrong password, and three looks at a chain that end before the
	// password. All other clients stop earlier.
	if f.logins != 6 || f.passwords != 10 {
		t.Errorf("%d logins, %d starts of a login", f.logins, f.passwords)
	}
	clean(t, f, d)

	// The order: private proofs, one endpoint, then its removal before the app.
	place := func(part string) int {
		return slices.IndexFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, part) })
	}
	order := []int{place("apps deploy"), place("apps console"), place("apps endpoints add"), place("apps endpoints remove"), place("apps undeploy"), place("apps delete")}
	if !slices.IsSorted(order) || order[0] < 0 {
		t.Errorf("order %v", order)
	}
	if n := strings.Count(strings.Join(f.Calls, "\n"), "endpoints add"); n != 1 {
		t.Errorf("%d endpoints", n)
	}
	var back Summary
	text, _ := os.ReadFile(filepath.Join(d.Dir, ResultFile))
	if json.Unmarshal(text, &back) != nil || back.Result != Pass {
		t.Errorf("%s", text)
	}
}

// TestTemporaryHost shows that the run waits while the host is no address.
func TestTemporaryHost(t *testing.T) {
	f := newFake()
	f.temporary = 3
	d := driver(f)
	helper(t, f, d, second, nil)
	if s, err := d.Run(t.Context(), root(t), spec(t)); err != nil || s.Result != Pass || f.temporary != 0 {
		t.Fatalf("%+v %v", s, err)
	}
	clean(t, f, d)
}

// TestPartial shows that nothing except a real refusal is a proof.
func TestPartial(t *testing.T) {
	for name, x := range map[string]struct {
		change  func(*witness.Answer)
		minutes int
		missing string
	}{
		"no second computer": {nil, 0, "a second computer"},
		"no answer":          {nil, -1, "before the end of the wait"},
		"not reachable":      {func(a *witness.Answer) { a.Encrypted, a.Plain = Unreachable, Unreachable }, 10, "no proof"},
		"different server":   {func(a *witness.Answer) { a.Encrypted = WrongPeer }, 10, "no proof"},
		"private address":    {func(a *witness.Answer) { a.Seen = witness.SeenOther }, 10, "no proof"},
		"other request":      {func(a *witness.Answer) { a.Nonce = "x" }, 10, "not for this request"},
		"old answer":         {func(a *witness.Answer) { a.At = a.At.Add(-time.Hour) }, 10, "not for this request"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			d := driver(f)
			c := spec(t)
			if x.change != nil {
				helper(t, f, d, second, x.change)
			}
			if c.Witness = x.minutes; x.minutes < 0 {
				c.Witness = 1
			}
			s, err := d.Run(t.Context(), root(t), c)
			if err != nil || s.Result != Partial || s.Denial != "not-proven" || s.SourceIP != "not-claimed" || s.Change != "proven" || len(s.Passed) != 12 ||
				!strings.Contains(strings.Join(s.Missing, "\n"), x.missing) {
				t.Fatalf("%+v %v", s, err)
			}
			clean(t, f, d)
		})
	}
}

// TestFaults breaks one fact at a time. Each one must fail the run, and leave nothing.
// Before the endpoint, a fault must also keep the app private.
func TestFaults(t *testing.T) {
	for _, x := range []struct {
		fault, want string
		private     bool
		end         string
	}{
		{"public at once", "not planned", true, endNever},
		{"open list", "not exactly the planned ones", true, endNever},
		{"more rules", "not exactly the planned ones", true, endNever},
		{"self-signed inside", "certificate of the run", true, endNever},
		{"add fails", "code 1", false, endUnseen},
		{"add has no effect", "no endpoint", false, endUnseen},
		{"two endpoints", "second endpoint", false, ""},
		{"cdn", "not Anycast", false, endRemoved},
		{"type case", `only "anycast" is known`, false, endRemoved},
		{"tls of platform", "the platform ends TLS", false, endRemoved},
		{"ssl is false", "ssl is not null", false, endRemoved},
		{"no ssl field", "ssl is not null", false, endRemoved},
		{"other container", "container db", false, endRemoved},
		{"other port", "exactly the port 5432", false, endRemoved},
		{"two ports", "exactly the port 5432", false, endRemoved},
		{"no public port", "exactly the port 5432", false, endRemoved},
		{"ports are a list", "form of the CLI", false, ""},
		{"new field", "form of the CLI", false, ""},
		{"private address", "not public", false, ""},
		{"no address", "no address yet", false, ""},
		{"null address", "no address yet", false, ""},
		{"host is a name", "but a name", false, ""},
		{"host without port", "an address without a port", false, ""},
		{"host, other port", "an address with a different port", false, ""},
		{"host is IPv6", "an IPv6 address", false, ""},
		// One run shows both unknown values.
		{"unknown type+host", `only "anycast" is known; the host is not one public IPv4 address`, false, ""},
		{"no tls", "no login over the public address", false, endRemoved},
		{"other certificate", "different-server", false, endRemoved},
		{"other database", "different database", false, endRemoved},
		{"hidden address", "hides the address", false, endRemoved},
		{"loopback proxy", "proves nothing about the list", false, endRemoved},
		{"other computer", "different public address", false, endRemoved},
		{"plain works", "asks-password", false, endRemoved},
		{"list has no effect", "THE DOOR IS OPEN", false, endRemoved},
	} {
		t.Run(x.fault, func(t *testing.T) {
			f := newFake()
			f.Fault = x.fault
			d := driver(f)
			helper(t, f, d, second, nil)
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err == nil || !strings.Contains(err.Error(), x.want) || s.Result != Fail || s.Endpoint != x.end || s.Denial == "proven" {
				t.Fatalf("%s %q %v", s.Result, s.Endpoint, err)
			}
			if opened := strings.Contains(strings.Join(f.Calls, "\n"), "endpoints add"); opened == x.private {
				t.Errorf("the run opened the port: %v", opened)
			}
			// Without the correct server, the password must stay here.
			if (x.fault == "no tls" || x.fault == "other certificate") && f.passwords > 0 {
				t.Error("a client started a login with a wrong server")
			}
			clean(t, f, d)
		})
	}
}

// TestOwnFaults breaks the change of the certificate in files. Each fault must fail the run,
// and leave nothing.
func TestOwnFaults(t *testing.T) {
	for fault, want := range map[string]string{
		"chain is cut":      "the chain is not complete: the server shows 1 certificates",
		"certificate stays": "does not show the expected certificate",
		"no MP608":          "the log does not have: [magic] INFO MP608:",
		"Postgres stops":    "the connection from before the change ended",
		"Postgres stops, but a connection continues": "Postgres started again",
		"no MP607":                    "the log does not have: [magic] WARNING MP607:",
		"wrong pair ends the old one": "does not show the expected certificate",
	} {
		t.Run(fault, func(t *testing.T) {
			f := newFake()
			f.Fault = fault
			d := driver(f)
			helper(t, f, d, second, nil)
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err == nil || !strings.Contains(err.Error(), want) || s.Result != Fail || s.Change != "not-proven" || s.Endpoint != endRemoved || s.Cleanup != "complete" {
				t.Fatalf("%+v %v", s, err)
			}
			clean(t, f, d)
		})
	}
}

func TestCleanupFaults(t *testing.T) {
	t.Run("endpoint goes with the app", func(t *testing.T) {
		f := newFake()
		f.Fault = "endpoint stays"
		d := driver(f)
		helper(t, f, d, second, nil)
		s, err := d.Run(t.Context(), root(t), spec(t))
		if err != nil || s.Result != Pass || s.Endpoint != endWithApp {
			t.Fatalf("%+v %v", s, err)
		}
		clean(t, f, d)
	})
	t.Run("app vanishes", func(t *testing.T) {
		f := newFake()
		f.Fault = "app vanishes"
		d := driver(f)
		helper(t, f, d, second, nil)
		s, err := d.Run(t.Context(), root(t), spec(t))
		if err != nil || s.Result != Pass || s.Endpoint != endWithApp || s.Cleanup != "complete" {
			t.Fatalf("%+v %v", s, err)
		}
		// The 404 ends the wait after one failed list.
		after := f.Calls[slices.IndexFunc(f.Calls, func(c string) bool { return strings.HasPrefix(c, "apps endpoints remove") }):]
		if n := strings.Count(strings.Join(after, "\n"), "endpoints list"); n != 1 {
			t.Errorf("%d lists", n)
		}
		clean(t, f, d)
	})
	t.Run("app vanishes, other 404", func(t *testing.T) {
		f := newFake()
		f.Fault = "app vanishes, other 404"
		d := driver(f)
		helper(t, f, d, second, nil)
		s, err := d.Run(t.Context(), root(t), spec(t))
		if err == nil || s.Result != Fail || s.Endpoint != "" || s.Cleanup != "incomplete" {
			t.Fatalf("%+v %v", s, err)
		}
		safe(t, f, d)
	})
	t.Run("old simulated form", func(t *testing.T) {
		f := newFake()
		f.Fault = "old simulated form"
		d := driver(f)
		s, err := d.Run(t.Context(), root(t), spec(t))
		// Without an ID nobody removes the endpoint, so it goes with the app.
		if err == nil || !strings.Contains(err.Error(), "form of the CLI") || s.Result != Fail || s.Cleanup != "incomplete" ||
			strings.Contains(strings.Join(f.Calls, "\n"), "endpoints remove") {
			t.Fatalf("%+v %v", s, err)
		}
		clean(t, f, d)
	})
	t.Run("other volume", func(t *testing.T) {
		f := newFake()
		f.Fault = "other volume"
		d := driver(f)
		helper(t, f, d, second, nil)
		s, err := d.Run(t.Context(), root(t), spec(t))
		// The endpoint goes, but nobody deletes a volume that the run does not know.
		if err == nil || !strings.Contains(err.Error(), "not planned, so nothing is changed") || s.Cleanup != "incomplete" ||
			s.Endpoint != endRemoved || len(f.find(database).Endpoints) > 0 {
			t.Fatalf("%+v %v", s, err)
		}
		safe(t, f, d)
	})
	for fault, want := range map[string]string{"address stays": "public address is closed", "network is down": "public address is closed", "app stays": "NOT REMOVED"} {
		t.Run(fault, func(t *testing.T) {
			f := newFake()
			f.Fault = fault
			d := driver(f)
			helper(t, f, d, second, nil)
			s, err := d.Run(t.Context(), root(t), spec(t))
			if err == nil || !strings.Contains(err.Error(), want) || s.Result != Fail || s.Cleanup != "incomplete" {
				t.Fatalf("%+v %v", s, err)
			}
			// A new process ends it after the problem is gone.
			f.Fault = ""
			again := driver(f)
			if err := again.Cleanup(t.Context(), d.Dir); err != nil {
				t.Fatal(err)
			}
			if again.state.Endpoint.End == "" {
				t.Error("nobody proved the end of the endpoint")
			}
			clean(t, f, d)
		})
	}
}

// TestLostAnswers shows that no command to create something is sent again.
func TestLostAnswers(t *testing.T) {
	for _, lose := range []string{"apps deploy", "endpoints add", "endpoints remove", "apps undeploy", "apps delete"} {
		creates := lose == "apps deploy" || lose == "endpoints add"
		t.Run(lose, func(t *testing.T) {
			f := newFake()
			f.Lose = lose
			d := driver(f)
			helper(t, f, d, second, nil)
			_, err := d.Run(t.Context(), root(t), spec(t))
			if (err == nil) == creates {
				t.Fatal(err)
			}
			if creates && strings.Count(strings.Join(f.Calls, "\n"), lose) != 1 {
				t.Error("the command was sent again")
			}
			clean(t, f, d)
		})
	}
}

// TestStop ends the run at different moments. The cleanup must always finish.
func TestStop(t *testing.T) {
	for _, at := range []string{"apps deploy", "apps console", "endpoints add", "genpkey", "echo put=1", "apps env push", "echo put=2", "/logs?search=MP608", "echo put=3", "/logs?search=MP605"} {
		t.Run(at, func(t *testing.T) {
			f := newFake()
			ctx, cancel := context.WithCancel(t.Context())
			f.Hook = func(call string) {
				if strings.Contains(call, at) {
					cancel()
				}
			}
			d := driver(f)
			helper(t, f, d, second, nil)
			s, _ := d.Run(ctx, root(t), spec(t))
			if s.Cleanup != "complete" || (s.Result == Pass) != (at == "/logs?search=MP605") {
				t.Fatalf("%+v", s)
			}
			clean(t, f, d)
		})
	}
}

func TestLogsNeverDecide(t *testing.T) {
	for fault, want := range map[string]string{"log form": "unknown form", "log error": "no answer", "log silent": "unclear"} {
		f := newFake()
		f.Fault = fault
		d := driver(f)
		helper(t, f, d, second, nil)
		s, err := d.Run(t.Context(), root(t), spec(t))
		if err != nil || s.Result != Pass || s.Logs.State != want {
			t.Errorf("%s: %s %+v %v", fault, s.Result, s.Logs, err)
		}
		clean(t, f, d)
	}
}

// TestCheck starts nothing with an incomplete specification.
func TestCheck(t *testing.T) {
	good := spec(t)
	if err := good.Check(simulated); err != nil {
		t.Fatal(err)
	}
	other := func(change func(*persistenceRun)) func(*Spec) {
		return func(s *Spec) {
			c := canary(*s, simulated)
			change(&c)
			*s = proven(t, *s, c)
		}
	}
	for name, x := range map[string]struct {
		change func(*Spec)
		want   string
	}{
		"no choice":          {func(s *Spec) { s.Publish = "" }, "publish"},
		"cdn":                {func(s *Spec) { s.Publish = "cdn" }, "publish"},
		"no address":         {func(s *Spec) { s.Allow = "" }, "allow"},
		"everybody":          {func(s *Spec) { s.Allow = "0.0.0.0/0" }, "allow"},
		"range":              {func(s *Spec) { s.Allow = "9.9.9.0/24" }, "allow"},
		"two addresses":      {func(s *Spec) { s.Allow = "9.9.9.9,8.8.8.8" }, "allow"},
		"private address":    {func(s *Spec) { s.Allow = "192.168.1.2" }, "allow"},
		"loopback":           {func(s *Spec) { s.Allow = "127.0.0.1" }, "allow"},
		"IPv6":               {func(s *Spec) { s.Allow = "2606:4700::1" }, "allow"},
		"no help":            {func(s *Spec) { s.Help = Help{} }, "help"},
		"other help":         {func(s *Spec) { s.Help.Add = write(t, strings.ReplaceAll(addHelp, "--public-port", "--port")) }, "--public-port"},
		"long wait":          {func(s *Spec) { s.Witness = 20 }, "witness_minutes"},
		"no canary":          {func(s *Spec) { s.Canary = "" }, "canary"},
		"canary class":       {other(func(c *persistenceRun) { c.Class = base.ClassPlatform }), "stay apart"},
		"failed canary":      {other(func(c *persistenceRun) { c.Result = "fail" }), "did not pass"},
		"open canary":        {other(func(c *persistenceRun) { c.Ledger.Closed = false }), "complete cleanup"},
		"canary of an image": {func(s *Spec) { s.Image = strings.ReplaceAll(s.Image, "ab", "cd") }, "different image"},
		"no digest":          {func(s *Spec) { s.Image = platform.PublicRepository + ":latest" }, "image"},
	} {
		s := good
		x.change(&s)
		f := newFake()
		if _, err := driver(f).Run(t.Context(), root(t), s); err == nil || !strings.Contains(err.Error(), x.want) || len(f.Calls) > 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := good.Plan(); err == nil {
		t.Error("a simulation is a proof for a real run")
	}
	real := proven(t, good, canary(good, base.ClassPlatform))
	plan, err := real.Plan()
	if err != nil || strings.Contains(plan, first) || !strings.Contains(plan, `"endpoints": []`) || !strings.Contains(plan, "endpoints add --id APP_ID") || !strings.Contains(plan, "--no-ssl") {
		t.Errorf("%s %v", plan, err)
	}
}

// TestPermitted tries commands at the wrong moment, and for a foreign app.
func TestPermitted(t *testing.T) {
	c := spec(t)
	d := &Driver{spec: c, Session: &base.Session[Config]{Book: &base.Ledger[Config]{Config: c.config(), App: &base.Resource{ID: "SIM1", Pod: "pod", State: base.Owned}}}}
	of := func(app string, words ...string) []string {
		return append(append(words, "--id", app), "--force", "--profile", c.Profile, "--output", "json")
	}
	add := addArgs("SIM1", c.Profile)
	for _, x := range []struct {
		what   string
		change func()
		args   []string
		want   bool
	}{
		{"add before the private proof", func() { d.state.Endpoint.State = base.Planned }, add, false},
		{"add", func() { d.state.Endpoint.State = base.Creating }, add, true},
		{"add to a foreign app", func() {}, addArgs("foreign1", c.Profile), false},
		{"add with a different port", func() {}, append(slices.Clone(add[:10]), append([]string{"22"}, add[11:]...)...), false},
		{"add without a choice", func() { d.spec.Publish = "" }, add, false},
		{"add a second time", func() { d.spec.Publish, d.state.Endpoint.Seen = anycast, true }, add, false},
		{"remove before the cleanup", func() { d.removable = "e1" }, d.removeArgs("e1"), false},
		{"remove", func() { d.Closing = true }, d.removeArgs("e1"), true},
		{"remove a different endpoint", func() {}, d.removeArgs("e2"), false},
		{"add during the cleanup", func() { d.state.Endpoint.Seen = false }, add, false},
		{"read the app during the cleanup", func() {}, []string{"api", "GET", "/mc/apps/SIM1", "--profile", c.Profile, "--output", "json"}, true},
		{"read a foreign app during the cleanup", func() {}, []string{"api", "GET", "/mc/apps/foreign1", "--profile", c.Profile, "--output", "json"}, false},
		{"stop the app during the cleanup", func() {}, of("SIM1", "apps", "undeploy"), true},
		{"delete the app during the cleanup", func() {}, of("SIM1", "apps", "delete"), true},
		{"delete a foreign app during the cleanup", func() {}, of("foreign1", "apps", "delete"), false},
		{"delete the app before the cleanup", func() { d.Closing = false }, of("SIM1", "apps", "delete"), false},
		{"stop the app before the cleanup", func() {}, of("SIM1", "apps", "undeploy"), false},
		{"a different script", func() {}, d.execArgs("id"), false},
		{"the environment", func() {}, []string{"apps", "env", "list", "--id", "SIM1", "--profile", c.Profile, "--output", "json"}, false},
	} {
		x.change()
		if got := d.permitted(base.EmptyDir, x.args); got != x.want {
			t.Errorf("%s: %v", x.what, got)
		}
	}
	list := []string{"apps", "list", "--profile", c.Profile, "--output", "json"}
	if err := d.permit(base.EmptyDir, list); err != nil {
		t.Error(err)
	}
	c.Profile = first // The tool knows this command, but it has the address of this computer.
	d.spec, d.Book.Config, list[3] = c, c.config(), first
	if err := d.permit(base.EmptyDir, list); err == nil || !strings.Contains(err.Error(), "a secret must not be in a command") {
		t.Errorf("the address of this computer in a command: %v", err)
	}
}

// TestWitnessRefuses shows that the second computer connects only to a complete and
// fresh request.
func TestWitnessRefuses(t *testing.T) {
	p, err := newPair(witness.ServerName("00000001"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	good := witness.Request{Run: "00000001", Address: public + ":5432", Name: witness.ServerName("00000001"), CA: p.ca, Print: p.print, Ends: time.Now().Add(time.Minute)}
	dials := 0
	dial := func(ctx context.Context, network, address string) (net.Conn, error) {
		dials++
		return newFake().dial(second)(ctx, network, address)
	}
	if a, err := witness.Try(t.Context(), dial, good, ""); err != nil || a.Encrypted != Unreachable || dials != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	dials = 0
	for name, change := range map[string]func(*witness.Request){
		"old":             func(r *witness.Request) { r.Ends = time.Now().Add(-time.Second) },
		"private address": func(r *witness.Request) { r.Address = "10.0.0.1:5432" },
		"other port":      func(r *witness.Request) { r.Address = public + ":22" },
		"other name":      func(r *witness.Request) { r.Name = "example.com" },
		"no authority":    func(r *witness.Request) { r.CA = "" },
		"no fingerprint":  func(r *witness.Request) { r.Print = "" },
	} {
		r := good
		change(&r)
		if _, err := witness.Try(t.Context(), dial, r, ""); err == nil || dials > 0 {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestWitnessAnswer breaks one fact that only the second computer can see. The list refuses each
// client, so all other checks pass.
func TestWitnessAnswer(t *testing.T) {
	name := witness.ServerName("00000001")
	p, err := newPair(name, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for what, x := range map[string]struct {
		source, print string
		encrypted     Outcome
		seen          string
	}{
		"good":                              {second, p.print, Denied, witness.SeenPublic},
		"the server sees a private address": {"10.0.0.1", p.print, Denied, witness.SeenOther},
		"same authority, other fingerprint": {second, witness.Fingerprint([]byte("other")), WrongPeer, "unknown"},
	} {
		t.Run(what, func(t *testing.T) {
			f := newFake()
			f.add(&fakeApp{App: &standin.App{ID: "SIM1", Containers: map[string]standin.Container{database: {}}, Endpoints: []object{{"id": "endpoint-1"}}},
				allow: first, certificate: p.certificate, key: p.key})
			a, err := witness.Try(t.Context(), f.dial(x.source), witness.Request{Run: "00000001", Address: public + ":5432", Name: name, CA: p.ca, Print: x.print, Ends: time.Now().Add(time.Minute)}, "")
			if err != nil || a.Encrypted != x.encrypted || a.Plain != NeedsTLS || a.Seen != x.seen {
				t.Errorf("%+v %v", a, err)
			}
		})
	}
}

// TestSealed shows that only the key of the second computer opens the password, and only for the
// same server.
func TestSealed(t *testing.T) {
	path := filepath.Join(ownFolders, "key")
	if again, err := witness.Key(path); err != nil || again != witnessKey {
		t.Errorf("a second call makes a different key: %v", err)
	}
	r := witness.Request{Run: "00000001", Nonce: "n", Address: public + ":5432", Name: public, Print: "p"}
	if err := r.Seal(witnessKey, hunter); err != nil || strings.Contains(r.Sealed, hex.EncodeToString([]byte(hunter))) {
		t.Fatal(err)
	}
	if got, err := r.Open(path); err != nil || got != hunter {
		t.Errorf("%q %v", got, err)
	}
	other := filepath.Join(t.TempDir(), "key")
	if _, err := witness.Key(other); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Open(other); err == nil {
		t.Error("a different key opens the password")
	}
	r.Print = "q"
	if _, err := r.Open(path); err == nil {
		t.Error("the password opens for a different server")
	}
}

// TestCertificate shows that the image accepts the pair and the chain, and that its authority can
// sign nothing else.
func TestCertificate(t *testing.T) {
	name := witness.ServerName("00000001")
	p, err := newPair(name, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m, err := tlsconfig.Parse([]byte(p.certificate), []byte(p.key), time.Now())
	if err != nil || m.Fingerprint() != p.print || m.Trust(nil, time.Now()) == tlsconfig.TrustPublic {
		t.Fatalf("%v", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	_, chains, err := newChains(name, time.Now(), []*ecdsa.PublicKey{&key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	if m, err := tlsconfig.Parse([]byte(chains[0].text), []byte(block("PRIVATE KEY", private)), time.Now()); err != nil || m.Fingerprint() != chains[0].leaf {
		t.Errorf("the image refuses the chain: %v", err)
	}
	if strings.Contains(p.ca+p.certificate, "PRIVATE") || strings.ContainsAny(p.certificate+p.key, "\"\\#") {
		t.Error("the certificate has a key, or a character that .env does not keep")
	}
}

// TestNoWeakClient finds each way to turn off the check of the server.
func TestNoWeakClient(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) < 8 {
		t.Fatal(files, err)
	}
	second, err := filepath.Glob("witness/*.go")
	if err != nil || len(second) < 2 {
		t.Fatal(second, err)
	}
	shared, err := filepath.Glob("../base/*.go") // It has the session, the runner, and the record.
	if err != nil || len(shared) < 8 {
		t.Fatal(shared, err)
	}
	for _, name := range slices.Concat(files, second, shared, []string{"cmd/tls/main.go", "cmd/witness/main.go"}) {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, weak := range []string{"Insecure" + "SkipVerify", "sslmode=" + "require", "sslmode=" + "prefer", "sslmode=" + "disable"} {
			if strings.Contains(string(text), weak) {
				t.Errorf("%s has %s", name, weak)
			}
		}
	}
}
