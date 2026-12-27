package tls

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// Driver does one run. All exported fields are necessary.
type Driver struct {
	CLI   host.CLI
	Class string
	Time  host.Timing
	Dial  Dial
	// Case selects a flow of the automatic certificate, in acme.go. Empty is the test of
	// ALLOWED_IPS with an own certificate.
	Case Case
	// Log gets each step and each command, but never an output or a secret.
	Log func(string)

	dir     string
	spec    Spec
	book    *reliability.Ledger
	state   state
	peer    peer
	secrets []string
	result  *Summary
	// ending is true from the start of the cleanup on. removable is the ID of the only
	// endpoint that the cleanup can remove now.
	ending    bool
	removable string
	// planned has the other commands that a flow of the certificate can use now.
	planned [][]string
	// roots replaces the authorities that a client trusts. Only a test sets it.
	roots []byte
	// name is the domain of the app. Without it, a client checks the address.
	name string
	// traced is the last state of the app in the log.
	traced string
	// authority is the second app of the case renewal, and unlock opens its folder.
	authority *Driver
	unlock    func()
	// oneMinute is shorter in a test.
	oneMinute time.Duration
	// kept, away, pause and latest are for the case production-renewal. away tells that this
	// computer has a new address. Only a test sets the other two: the time between two looks,
	// and the end of the wait.
	kept   kept
	away   bool
	pause  time.Duration
	latest func(lifetime) time.Time
}

// Results of a run. Partial means that all steps passed, but that no second computer
// proved the refusal.
const (
	Pass    = "pass"
	Partial = "partial"
	Fail    = "fail"
)

// Summary is the result of a run. It has no secret, no raw output, and no address.
type Summary struct {
	Result string             `json:"result"`
	Class  string             `json:"class"`
	Case   Case               `json:"case,omitzero"`
	Image  string             `json:"image"`
	Passed []reliability.Step `json:"passed_steps"`
	// Denial is the refusal of a second computer by ALLOWED_IPS, and SourceIP is if the
	// server sees the real address of a client.
	Denial   string `json:"denial_from_second_computer"`
	SourceIP string `json:"source_ip_preserved"`
	// Default is only for the case production: everybody with the password can connect to an app
	// without ALLOWED_IPS, and only with TLS.
	Default string `json:"default_access,omitzero"`
	// Change is the change of an own certificate in files, without a stop of Postgres.
	Change string `json:"certificate_change,omitzero"`
	// Renewal is only for the case production-renewal.
	Renewal   *waited             `json:"renewal,omitzero"`
	Missing   []string            `json:"missing_inputs"`
	Logs      LogCounts           `json:"log_counts"`
	NotProven []string            `json:"not_proven"`
	Endpoint  string              `json:"endpoint_end"`
	Cleanup   string              `json:"cleanup"`
	Problems  string              `json:"problems,omitempty"`
	Ledger    *reliability.Ledger `json:"ledger"`
	// Authority is the second app of the case renewal.
	Authority *reliability.Ledger `json:"authority,omitzero"`
	Ended     time.Time           `json:"ended_at"`
}

// fatal is an error that a new look cannot change.
type fatal struct{ error }

func (f fatal) Unwrap() error { return f.error }

func stop(text string) error { return fatal{platform.Plain(text)} }

func isFatal(err error) bool {
	_, ok := errors.AsType[fatal](err)
	return ok
}

func (d *Driver) minute() time.Duration {
	if d.oneMinute > 0 {
		return d.oneMinute
	}
	return time.Minute
}

func (d *Driver) missing(text string) { d.result.Missing = append(d.result.Missing, text) }

// Run does the test in a new folder of root, and always the cleanup. The end of ctx
// stops the test, but not the cleanup.
func (d *Driver) Run(ctx context.Context, root string, spec Spec) (s Summary, err error) {
	if err := spec.Check(d.Class); err != nil {
		return s, err
	}
	if d.Case != "" && notProvenACME[d.Case] == nil {
		return s, platform.Plain("the case must be staging, domain, production, no-port-80, renewal, or production-renewal")
	}
	if d.Case == Production || d.Case == Long {
		if err := spec.staged(d.Class); err != nil {
			return s, err
		}
	}
	if d.Case == Production && spec.Witness > 0 && witness.CheckKey(spec.WitnessKey) != nil {
		return s, platform.Plain("witness_key: give the public key of the second computer. The command ./witness -key key shows it there. Without it, the password would be readable")
	}
	if d.Case == Renewal {
		if err := spec.Authority.check(); err != nil {
			return s, err
		}
	}
	var unlock func()
	found := false
	if d.Case == Long {
		if err := safeRoot(root, d.Class); err != nil {
			return s, err
		}
		// Two starts at the same moment would both find no run, and make two.
		only, err := lock(filepath.Join(root, "renewal.lock"))
		if err != nil {
			return s, err
		}
		defer only()
		if unlock, found, err = d.resume(root, &spec); err != nil {
			return s, err
		}
	}
	if found {
		d.Log("# Continue the run in the folder " + d.dir)
	} else {
		if d.dir, d.book, d.state, err = reserve(root, spec, d.Class); err != nil {
			return s, err
		}
		d.Log("# Folder of the run: " + d.dir)
		if unlock, err = lock(filepath.Join(d.dir, "lock")); err != nil {
			return s, err
		}
	}
	d.spec, d.result = spec, &s
	file, test := ResultFile, d.test
	if d.Case != "" {
		file, test = ACMEResultFile, d.testACME
		d.state.ACME = true
		if d.Case == Long && !found {
			d.state.Long = &long{Renewal: waited{Requests: []FailedRequest{}}}
		}
		if err := d.saveState(); err != nil {
			return s, err
		}
	}
	s = Summary{Class: d.Class, Case: d.Case, Image: spec.Image, Denial: "not-proven", SourceIP: "not-claimed", Logs: LogCounts{State: "not read"}, NotProven: NotProven}
	if d.Case != "" {
		s.Denial, s.NotProven = "not-tested", notProvenACME[d.Case]
		if d.Case == Production {
			s.Default = "not-proven"
		}
	} else {
		s.Change = "not-proven"
	}
	l := d.state.Long
	if l != nil {
		s.Passed, s.Renewal = l.Passed, &l.Renewal
	}
	defer func() {
		if l != nil && l.Over == "" { // An interruption, or a panic. The app has no end yet.
			unlock()
			s.Result, err = Fail, errors.Join(err, d.stays())
			return
		}
		// Also after a panic.
		left := errors.Join(d.endAuthority(ctx), d.cleanup(ctx, unlock))
		s.Cleanup, s.Endpoint, s.Ledger, s.Ended = "complete", d.state.Endpoint.End, d.book, time.Now().UTC()
		if left != nil {
			s.Cleanup = "incomplete"
		}
		s.Result = Partial
		if s.Denial == "proven" || d.Case != "" && s.Default != "not-proven" {
			s.Result = Pass
		}
		if err = errors.Join(err, left); err != nil {
			s.Result, s.Problems = Fail, err.Error()
		}
		text, bad := json.Marshal(s)
		if bad == nil && d.leaks(string(text)) {
			bad = platform.Plain("a secret or the address of this computer is in the result, so nothing is saved")
		}
		if bad == nil {
			bad = save(filepath.Join(d.dir, file), s)
		}
		if err = errors.Join(err, bad); err != nil {
			s.Result = Fail
		}
	}()
	if l != nil {
		// Each step has its own limit.
		err = d.runLong(ctx, test)
		return s, err
	}
	work, cancel := context.WithTimeout(ctx, time.Duration(spec.Minutes)*time.Minute)
	defer cancel()
	err = errors.New("the test did not end") // For a panic.
	err = test(work)
	if d.Case == Renewal && err != nil && ctx.Err() == nil { // The cleanup deletes the volume.
		err = errors.Join(err, d.keep(ctx))
	}
	return s, err
}

func (d *Driver) test(ctx context.Context) error {
	if err := d.version(ctx); err != nil {
		return err
	}
	var password, system string
	var files own
	defer func() { files.close() }()
	plain, wrong := d.refusals(ctx)
	if err := d.follow([]task{
		{"Deploy the private app", func() (_ map[string]string, err error) {
			password, err = d.deploy(ctx)
			return nil, err
		}},
		{"Private proof: the certificate, the list with one address, and no endpoint", func() (_ map[string]string, err error) {
			err = d.until(ctx, d.Time.Ready, "private proof", func() (err error) {
				if err = d.live(ctx, false); err == nil {
					system, err = d.canary(ctx)
				}
				return err
			})
			return map[string]string{"system_id": system, "fingerprint": d.state.Print, "pod": d.book.App.Pod}, err
		}},
		{"Two chains and their keys on the volume, and one certificate with a wrong key. Nothing uses them yet", func() (map[string]string, error) {
			return nil, files.prepare(ctx, d)
		}},
		{"Open port 5432 on one Anycast address", func() (map[string]string, error) {
			err := d.publish(ctx)
			return map[string]string{"endpoint": d.state.Endpoint.ID, "type": anycast, "port": "5432"}, err
		}},
		{"Log in with TLS, the complete check of the server, and the password", func() (map[string]string, error) {
			return d.enter(ctx, password, system)
		}},
		{"The client refuses a different authority and a different name", func() (map[string]string, error) {
			return nil, d.controls(ctx)
		}},
		plain, wrong,
		{"The list refuses the second computer", func() (map[string]string, error) {
			denied, err := d.witness(ctx, "")
			if err != nil {
				return nil, err
			}
			if !denied {
				return nil, errNotProven
			}
			d.result.Denial = "proven"
			return map[string]string{"outcome": string(Denied)}, nil
		}},
		{"Still the same app, volume, endpoint, rules, and server", func() (map[string]string, error) {
			err := d.until(ctx, d.Time.Ready, "same state as before", func() error {
				if err := d.live(ctx, true); err != nil {
					return err
				}
				id, err := d.canary(ctx)
				if err == nil && id != system {
					err = stop("this is a different database")
				}
				return err
			})
			if err != nil {
				return nil, err
			}
			facts, err := d.enter(ctx, password, system)
			facts["pod"] = d.book.App.Pod
			return facts, err
		}},
		{"The certificate comes from files. A client gets the complete chain, and logs in with only the root", func() (map[string]string, error) {
			return files.use(ctx, d, password, system)
		}},
		{"Replace both files. A new client gets the new certificate, and Postgres did not stop", func() (map[string]string, error) {
			return files.change(ctx, d, password, system)
		}},
		{"Replace both files with a wrong pair. The certificate from before stays, and a client logs in", func() (map[string]string, error) {
			facts, err := files.refuse(ctx, d, password, system)
			if err == nil {
				d.result.Change = "proven"
			}
			return facts, err
		}},
	}); err != nil {
		return err
	}
	d.result.Logs = d.logs(ctx)
	// One client alone proves nothing: a proxy could show one address for everybody.
	if d.result.Denial == "proven" && d.Class == reliability.ClassPlatform {
		d.result.SourceIP = "proven for IPv4: the server saw the exact address of the first computer, and refused a second public address"
	}
	return nil
}

var errNotProven = errors.New("not proven")

// task is one step of a run.
type task struct {
	name string
	do   func() (map[string]string, error)
}

func (d *Driver) follow(tasks []task) error {
	for _, step := range tasks {
		if d.state.Long != nil && slices.ContainsFunc(d.result.Passed, func(s reliability.Step) bool { return s.Name == step.name }) {
			d.Log("# Done before: " + step.name)
			continue
		}
		d.Log("# " + step.name)
		at := time.Now()
		facts, err := step.do()
		if err == errNotProven {
			d.Log("# NOT PROVEN. The result is \"partial\" at most.")
			continue
		}
		if err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
		d.result.Passed = append(d.result.Passed, reliability.Step{Name: step.name, Ended: time.Now().UTC(), Seconds: time.Since(at).Seconds(), Facts: facts})
		if d.state.Long != nil {
			d.state.Long.Passed = d.result.Passed
			if err := d.saveState(); err != nil {
				d.Log("# The state is not on the disk: " + err.Error())
			}
		}
	}
	return nil
}

// enter logs in from the computer on the list, and compares the database and the
// address that the server sees. The run never makes the list wider.
func (d *Driver) enter(ctx context.Context, password, system string) (map[string]string, error) {
	var s session
	err := d.until(ctx, d.Time.Ready, "login over the public address", func() error {
		var o Outcome
		var seen netip.Addr
		var err error
		s, o, seen, err = login(ctx, d.peer, d.Dial, password)
		switch {
		case o == Denied && witness.PublicIPv4(seen):
			return stop("the server sees a different public address for this computer. Correct allow, and start a new run")
		case o == Denied:
			return stop("the platform hides the address of the client, so ALLOWED_IPS cannot work")
		case o == NeedsTLS || o == WrongPassword:
			return stop("the correct client is refused: " + string(o))
		case err != nil:
			return err
		case s.system != system:
			return stop("this is a different database")
		case s.client.String() != d.spec.Allow:
			return stop("the server does not see the address of this computer, so the login proves nothing about the list")
		}
		return nil
	})
	seen := "exactly the one on the list"
	if d.allow() == everybody {
		seen = "exactly the one of this computer"
	}
	return map[string]string{"system_id": s.system, "tls": s.tls, "address_seen_by_server": seen, "postgres_start": s.started}, err
}

// refusals are the same with a list and with the default of the image.
func (d *Driver) refusals(ctx context.Context) (plain, wrong task) {
	return task{"The server refuses a connection without TLS", func() (map[string]string, error) {
		return nil, d.expect(ctx, NeedsTLS, func() (Outcome, error) {
			o, _, err := d.peer.Knock(ctx, d.Dial, false)
			return o, err
		})
	}}, task{"The server refuses a wrong password with TLS", func() (map[string]string, error) {
		return nil, d.expect(ctx, WrongPassword, func() (Outcome, error) {
			_, o, _, err := login(ctx, d.peer, d.Dial, randomHex(24))
			return o, err
		})
	}}
}

// controls show that the check of the server can fail. They send no password.
func (d *Driver) controls(ctx context.Context) error {
	other, err := newPair(d.peer.Name, time.Now())
	if err != nil {
		return err
	}
	authority, err := witness.NewPeer(d.peer.Address, d.peer.Name, d.peer.Print, other.ca)
	if err != nil {
		return err
	}
	name := d.peer
	name.Name = "other-" + name.Name
	for _, x := range []struct {
		peer peer
		is   func(error) bool
	}{
		{authority, func(err error) bool { _, ok := errors.AsType[x509.UnknownAuthorityError](err); return ok }},
		{name, func(err error) bool { _, ok := errors.AsType[x509.HostnameError](err); return ok }},
	} {
		if err := d.expect(ctx, WrongPeer, func() (Outcome, error) {
			o, _, err := x.peer.Knock(ctx, d.Dial, true)
			if o == WrongPeer && !x.is(err) {
				return Unknown, nil
			}
			return o, err
		}); err != nil {
			return err
		}
	}
	return nil
}

// expect repeats only after a problem of the network. Each other outcome is final.
func (d *Driver) expect(ctx context.Context, want Outcome, try func() (Outcome, error)) error {
	return d.until(ctx, d.Time.Ready, "outcome "+string(want), func() error {
		o, _ := try()
		switch o {
		case want:
			return nil
		case Unreachable:
			return platform.Plain("the server is not reachable")
		}
		return stop("the outcome is " + string(o) + ", and not " + string(want))
	})
}

// The commands ----------------------------------------------------------------

// permitted has every command of this package. The deletion of the app is in the
// package reliability, which has its own list.
func (d *Driver) permitted(dir string, args []string) bool {
	a, e, profile := d.book.App, d.state.Endpoint, d.book.Config.Profile
	is := func(words ...string) bool {
		return slices.Equal(args, append(words, "--profile", profile, "--output", "json"))
	}
	if dir == appDir {
		return !d.ending && a.State == reliability.Creating && slices.Equal(args, d.deployArgs())
	}
	if dir != emptyDir {
		return false
	}
	if slices.Equal(args, []string{"--version"}) || is("apps", "list") {
		return true
	}
	if a.State != reliability.Owned || a.ID == "" {
		return false
	}
	if is("apps", "endpoints", "list", "--id", a.ID) {
		return true
	}
	if d.ending {
		return is("api", "GET", "/mc/apps/"+a.ID) || d.removable != "" && slices.Equal(args, d.removeArgs(d.removable))
	}
	return is("apps", "show", "--id", a.ID) || is("apps", "volumes", "list", "--id", a.ID) || is("api", "GET", "/mc/apps/"+a.ID) ||
		d.spec.Publish == anycast && e.State == reliability.Creating && !e.Seen && slices.Equal(args, addArgs(a.ID, profile)) ||
		a.Pod != "" && slices.Equal(args, d.execArgs(factsScript)) ||
		slices.ContainsFunc(needles[:], func(n [2]string) bool { return slices.Equal(args, d.logArgs(n[0])) }) ||
		slices.ContainsFunc(d.planned, func(p []string) bool { return slices.Equal(args, p) })
}

func (d *Driver) deployArgs() []string {
	return []string{"apps", "deploy", "--container", d.container(), "--profile", d.book.Config.Profile, "--output", "json"}
}

func (d *Driver) call(ctx context.Context, dir string, limit time.Duration, args []string, shown string) (host.Reply, error) {
	if d.leaks(strings.Join(args, "\x00")) {
		return host.Reply{}, stop("a secret must not be in a command")
	}
	if !d.permitted(dir, args) {
		return host.Reply{}, stop("the command is not permitted at this moment of the run")
	}
	if err := ctx.Err(); err != nil {
		return host.Reply{}, err
	}
	d.Log("bunny " + shown)
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return d.CLI.Run(ctx, filepath.Join(d.dir, dir), args)
}

func (d *Driver) read(ctx context.Context, op platform.Op) ([]byte, error) {
	c, err := platform.Spec{Profile: d.book.Config.Profile}.Command(op, platform.Resource{ID: d.book.App.ID, App: d.book.App.ID})
	if err != nil {
		return nil, fatal{err}
	}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, c.Args(), strings.Join(c.Args(), " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", op, reply.Code))
	}
	return reply.Out, err
}

// change drops the output, because it can have secrets and proves nothing. The end of
// ctx does not cut a change that started.
func (d *Driver) change(ctx context.Context, dir string, args []string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reply, err := d.call(context.WithoutCancel(ctx), dir, d.Time.Change, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d. Its text is not shown", strings.Join(args[:3], " "), reply.Code))
	}
	return err
}

// leaks also finds the address of this computer, but not inside a longer one.
func (d *Driver) leaks(text string) bool {
	return slices.ContainsFunc(d.secrets, func(s string) bool { return strings.Contains(text, s) }) ||
		d.spec.Allow != "" && regexp.MustCompile(`(^|[^0-9.])`+regexp.QuoteMeta(d.spec.Allow)+`($|[^0-9])`).MatchString(text)
}

func (d *Driver) save() error { return save(filepath.Join(d.dir, ledgerFile), d.book) }

func (d *Driver) saveState() error { return save(filepath.Join(d.dir, stateFile), d.state) }

// until looks again until the step is done. The error is the one of the last look.
func (d *Driver) until(ctx context.Context, limit time.Duration, what string, look func() error) error {
	for end := time.Now().Add(limit); ; {
		err := look()
		if f, ok := errors.AsType[fatal](err); ok {
			return f
		}
		if ctx.Err() != nil {
			return errors.Join(platform.Plain("no "+what+" before the time limit or a stop"), ctx.Err())
		}
		if err == nil {
			return nil
		}
		if time.Now().After(end) {
			return errors.Join(platform.Plain("no "+what+" in "+limit.String()), err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(d.Time.Poll):
		}
	}
}

func (d *Driver) version(ctx context.Context) error {
	reply, err := d.call(ctx, emptyDir, d.Time.Call, []string{"--version"}, "--version")
	if err != nil {
		return err
	}
	line, _, _ := bytes.Cut(reply.Out, []byte("\n"))
	if words := strings.Fields(string(line)); reply.Code != 0 || len(words) != 2 || words[0] != platform.HelpVersion {
		return platform.Plain("the CLI does not have the version " + platform.HelpVersion)
	}
	return nil
}

// The app ---------------------------------------------------------------------

// find looks in the complete account for exactly this app, and learns its ID.
func (d *Driver) find(ctx context.Context) (there bool, err error) {
	out, err := d.read(ctx, platform.ListApps)
	if err != nil {
		return false, err
	}
	list, err := platform.ParseList(platform.ListApps, out)
	if err != nil {
		return false, err
	}
	a := d.book.App
	var found []string
	for _, x := range list {
		if x.Name == a.Name {
			found = append(found, x.ID)
		} else if a.ID != "" && (x.ID == a.ID || x.Name == a.ID) {
			return false, stop("the ID and the name of the app do not belong together")
		}
	}
	switch {
	case len(found) == 0:
		return false, nil
	case len(found) > 1:
		return false, stop("more than one app has the name of this run")
	case !identity.MatchString(found[0]):
		return false, stop("the ID of the app does not have the known form")
	case a.State == reliability.Creating:
		a.ID, a.State = found[0], reliability.Owned
		return true, d.save()
	case a.ID != "" && a.ID != found[0]:
		return false, stop("a different app has the name of this run")
	}
	return true, nil
}

// live proves the exact app: ID, name, digest, registry, one pod, and one attached
// volume with the known ID. If it is not public, the list of the endpoints must be
// empty. If it is, inspect must know the only one.
func (d *Driver) live(ctx context.Context, public bool) error {
	if there, err := d.find(ctx); err != nil || !there {
		return errors.Join(err, platform.Plain("the app is not in the list"))
	}
	if public {
		if err := d.inspect(ctx); err != nil {
			return err
		}
	} else if list, err := d.endpoints(ctx); err != nil {
		return err
	} else if len(list) > 0 {
		return stop("the app has an endpoint that is not planned")
	}
	return d.exact(ctx)
}

// exact proves all of live except the list and the endpoints.
func (d *Driver) exact(ctx context.Context) error {
	a := d.book.App
	// Compare knows only private apps, so it gets the list after our own check.
	got := platform.Answers{Endpoints: []byte("[]")}
	for _, x := range []struct {
		op   platform.Op
		into *[]byte
	}{{platform.ShowApp, &got.Show}, {platform.GetApp, &got.Get}, {platform.ListVolumes, &got.Volumes}} {
		out, err := d.read(ctx, x.op)
		if err != nil {
			return err
		}
		*x.into = out
	}
	found, err := platform.Target{Profile: d.spec.Profile, App: a.ID, Name: a.Name, Region: d.spec.Region.Code(),
		Containers: []platform.TargetContainer{{Name: database, Image: d.spec.Image, Registry: d.spec.Registry}},
		Volume:     platform.TargetVolume{ID: a.Volume, Name: volumeName, GB: volumeGB}}.Compare(got)
	if err != nil {
		return err
	}
	// A change of the endpoints can give a new pod.
	a.Volume, a.Pod = found.Volume.ID, found.Pod
	return d.save()
}

// deploy creates the private app. The password and the key are only in .env, and never
// an argument.
func (d *Driver) deploy(ctx context.Context) (password string, err error) {
	password = randomHex(24)
	if d.Case != "" {
		settings, err := d.spec.file(d.book.App.Name, d.endpoint(), d.settings())
		if err != nil {
			return "", err
		}
		d.secrets = append(d.secrets, password)
		if d.Case == Long {
			if err := save(filepath.Join(d.dir, keptFile), kept{password, d.spec.Allow}); err != nil {
				return "", err
			}
		}
		d.state.Endpoint.State, d.state.Endpoint.Began = reliability.Creating, time.Now().UTC()
		return password, d.start(ctx, settings, "SECRET_POSTGRES_PASSWORD="+password+"\n")
	}
	p, err := newPair(d.state.Name, time.Now())
	if err != nil {
		return "", err
	}
	d.secrets = append(d.secrets, password)
	for line := range strings.Lines(p.key) {
		if line = strings.TrimSpace(line); !strings.HasPrefix(line, "-----") {
			d.secrets = append(d.secrets, line)
		}
	}
	d.state.CA, d.state.Print = p.ca, p.print
	settings, err := d.spec.settings(d.book.App.Name, d.spec.Allow)
	if err != nil {
		return "", err
	}
	// The CLI accepts a value with several lines only between quotes.
	env := fmt.Sprintf("SECRET_POSTGRES_PASSWORD=%s\nSECRET_TLS_CERTIFICATE=\"%s\"\nSECRET_TLS_KEY=\"%s\"\n", password, p.certificate, p.key)
	return password, d.start(ctx, settings, env)
}

func (d *Driver) start(ctx context.Context, settings []byte, env string) error {
	path := filepath.Join(d.dir, appDir)
	if err := errors.Join(d.saveState(), os.WriteFile(filepath.Join(path, "bunny.jsonc"), settings, 0o600),
		os.WriteFile(filepath.Join(path, ".env"), []byte(env), 0o600)); err != nil {
		return err
	}
	if there, err := d.find(ctx); err != nil {
		return err
	} else if there {
		return stop("the name of the app is not free")
	}
	d.book.App.State, d.book.App.Began = reliability.Creating, time.Now().UTC()
	if err := d.save(); err != nil {
		return err
	}
	err := d.change(ctx, appDir, d.deployArgs())
	os.RemoveAll(path) // It has the secrets, and nothing needs it now.
	if err != nil {
		return err
	}
	if d.Case != "" {
		return d.until(ctx, d.Time.Ready, "live app", func() error { return d.same(ctx) })
	}
	return d.until(ctx, d.Time.Ready, "live private app", func() error { return d.live(ctx, false) })
}

// The cleanup -----------------------------------------------------------------

// Cleanup continues the cleanup of a run that did not end. It creates nothing.
func (d *Driver) Cleanup(ctx context.Context, dir string) error {
	if !filepath.IsAbs(dir) {
		return platform.Plain("the folder of the run needs an absolute path")
	}
	dir = filepath.Clean(dir)
	unlock, err := lock(filepath.Join(dir, "lock"))
	if err != nil {
		return err
	}
	defer unlock()
	if d.book, err = loadLedger(dir); err != nil {
		return err
	}
	if d.dir = dir; d.book.Class != d.Class {
		return platform.Plain("a simulation and a real run must stay apart")
	}
	if d.state, err = loadState(dir); err != nil {
		return errors.Join(err, platform.Plain("use reliability cleanup, and look at the public address yourself"))
	}
	return d.cleanup(ctx, unlock)
}

// How an endpoint ended.
const (
	endNever   = "never-created"
	endRemoved = "removed"
	endWithApp = "gone-with-app"
	endUnseen  = "never-seen" // The command had no answer, and no list had an endpoint.
)

// cleanup closes the public address first. Then the package reliability removes the app
// and its volume, also if the first part failed. The end of ctx does not stop it.
func (d *Driver) cleanup(ctx context.Context, unlock func()) error {
	ctx = context.WithoutCancel(ctx)
	d.Log("# Clean up")
	d.ending = true
	var problems []error
	if os.RemoveAll(filepath.Join(d.dir, privateDir)) != nil {
		problems = append(problems, platform.Plain("delete the folder private yourself: it has secrets"))
	}
	e := &d.state.Endpoint
	removed := false
	if e.State != reliability.Planned && e.End == "" && d.book.App.State == reliability.Owned {
		if err := d.unpublish(ctx); err != nil {
			d.Log("# No list proved the end of the endpoint. The deletion of the app must. " + err.Error())
		} else {
			removed = true
		}
	}

	// The cleanup of the app takes the lock, and asks for the version only one time.
	unlock()
	if err := d.until(ctx, d.Time.Gone, "answer of the CLI", func() error { return d.version(ctx) }); err != nil {
		problems = append(problems, err)
	}
	cleaner := reliability.Driver{CLI: d.CLI, Class: d.Class, Time: d.Time, Shape: host.Recorded, Log: d.Log}
	if err := cleaner.Cleanup(ctx, d.dir); err != nil {
		problems = append(problems, err)
	}
	book, err := loadLedger(d.dir)
	if err != nil {
		return errors.Join(append(problems, err)...)
	}
	if d.book = book; !book.Closed {
		problems = append(problems, platform.Plain("the cleanup has no proof. Use tls cleanup -dir "+d.dir))
	}

	switch {
	case e.End != "":
	case e.State == reliability.Planned:
		e.End = endNever
	case !removed && !book.Closed:
		problems = append(problems, platform.Plain("THE PUBLIC ADDRESS CAN STILL BE OPEN. Remove the endpoint in the dashboard"))
	case e.Seen && e.Address == "":
		problems = append(problems, platform.Plain("the run never read the public address, so nobody proved that it is closed"))
	default:
		if e.Address != "" {
			if err := d.silent(ctx); err != nil {
				problems = append(problems, err)
				break
			}
		}
		e.State, e.End = reliability.Gone, endWithApp
		if !e.Seen {
			e.End = endUnseen
		} else if removed {
			e.End = endRemoved
		}
	}
	return errors.Join(append(problems, d.saveState())...)
}
