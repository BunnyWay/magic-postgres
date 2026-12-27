package tls

import (
	"context"
	"crypto/x509"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// The case production-renewal keeps the app of the case production until the image renews the
// certificate of Let's Encrypt. This takes about 4 days, so a dead tool must not end the run:
// the same command continues it. Only a result, or the command cleanup, removes the app.

const (
	// lookMinutes is the time between two looks.
	lookMinutes = 10
	// firstChain is the certificate from before the renewal. chain.pem has the new one.
	firstChain = "evidence/chain-first.pem"
	keptFile   = privateDir + "/run.json"
	passedAll  = "passed"
)

// long is what a new process needs to continue a run. It has no secret.
type long struct {
	Passed []reliability.Step `json:"passed,omitempty"`
	First  lifetime           `json:"first,omitzero"`
	Next   lifetime           `json:"next,omitzero"` // The renewed certificate.
	// Before is the state in the container before the wait, without the list.
	Before  map[string]string `json:"before,omitempty"`
	Renewal waited            `json:"renewal"`
	// Over is the end of the test: passedAll, or the problem. Then only the cleanup is left.
	Over string `json:"over,omitempty"`
}

// lifetime has the public facts of a certificate.
type lifetime struct {
	Print  string    `json:"fingerprint"`
	Starts time.Time `json:"starts"`
	Ends   time.Time `json:"ends"`
}

// waited is the part of the result about the renewal. The two times are those of the certificate
// file on the volume, so they are correct also if no tool ran then.
type waited struct {
	First   time.Time `json:"first_certificate_at,omitzero"`
	Renewed time.Time `json:"renewed_at,omitzero"`
	// Limit is the time when the wait ends without a renewal.
	Limit       time.Time       `json:"limit,omitzero"`
	Requests    []FailedRequest `json:"failed_requests"`
	Looks       int             `json:"looks"`
	FailedLooks int             `json:"failed_looks"`
	// Moved is when the server first saw a different public address of this computer.
	Moved time.Time `json:"address_of_client_changed_at,omitzero"`
}

// FailedRequest is one request of the image that brought no certificate.
type FailedRequest struct {
	At     string `json:"at"`
	Reason string `json:"reason"`
}

// kept has the secrets of the run. It is only in the folder private, until the cleanup.
type kept struct {
	Password string `json:"password"`
	// Allow is the list of the app. The specification of a later start can have a new address.
	Allow string `json:"allow"`
}

// latestRenewal is the limit of the wait. It has the values of the image: renewAt in
// internal/tlsconfig/manager.go, and good, longestPause and requestTime in internal/acmecert.
// The first request comes after half of the life, plus a random part. If it fails, the
// longest pause of the image follows, because the authority can ask for it, and a second request.
func latestRenewal(c lifetime) time.Time {
	life := c.Ends.Sub(c.Starts)
	rest := life / 3
	if life <= 10*24*time.Hour {
		rest = life / 2
	}
	return c.Ends.Add(-rest + min(rest/10, 12*time.Hour) + 48*time.Hour*5/4 + 2*5*time.Minute)
}

// resume finds the open run of this case in the root folder, and takes its lock. It puts the
// address from the start of the run into the specification.
func (d *Driver) resume(root string, s *Spec) (unlock func(), found bool, err error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, false, platform.Plain("the root folder is not readable")
	}
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, stateFile)); !e.IsDir() || os.IsNotExist(err) {
			continue
		}
		if st, err := loadState(dir); err != nil {
			return nil, false, err // It can be the run that must continue.
		} else if st.Long == nil {
			continue
		}
		// A living tool has the lock, so nobody starts a second run next to it.
		if unlock, err = lock(filepath.Join(dir, "lock")); err != nil {
			return nil, false, err
		}
		if found, err = d.load(dir, s); found && err == nil {
			return unlock, true, nil
		}
		if unlock(); err != nil {
			return nil, false, err
		}
	}
	return nil, false, nil
}

// load reads the run. The answer is false if it is complete.
func (d *Driver) load(dir string, s *Spec) (open bool, err error) {
	st, one := loadState(dir)
	book, two := loadLedger(dir)
	if err := errors.Join(one, two); err != nil {
		return false, err
	}
	_, none := os.Stat(filepath.Join(dir, ACMEResultFile))
	if book.Closed && (st.Long.Over == "" || none == nil) {
		return false, nil
	}
	if s.Region == "" {
		s.Region = book.Config.Region
	}
	if want := s.config(); book.Class != d.Class || book.Config.Image != want.Image || book.Config.Registry != want.Registry || book.Config.Profile != want.Profile || book.Config.Region.Code() != want.Region.Code() {
		return false, platform.Plain("the open run has a different class, image, registry, profile, or region. End it first: tls cleanup -dir " + dir)
	}
	d.dir, d.book, d.state = dir, book, st
	if st.Long.Over != "" || book.App.State == reliability.Planned {
		return true, nil
	}
	os.RemoveAll(filepath.Join(dir, appDir)) // The deploy needed it.
	text, err := readFile(filepath.Join(dir, keptFile))
	if err != nil || json.Unmarshal(text, &d.kept) != nil || d.kept.Password == "" || d.kept.Allow == "" {
		// Only a cleanup deletes this file, so the end of the run began already.
		d.state.Long.Over = "somebody ended the run before the renewal"
		return true, nil
	}
	d.secrets = append(d.secrets, d.kept.Password)
	if s.Allow != d.kept.Allow {
		d.secrets = append(d.secrets, s.Allow)
		s.Allow = d.kept.Allow
		d.move()
	}
	return true, nil
}

// move tells one time that this computer has a new address.
func (d *Driver) move() {
	if !d.away {
		d.away = true
		d.Log("# THE PUBLIC ADDRESS OF THIS COMPUTER CHANGED. " + addressChanged)
	}
	if r := &d.state.Long.Renewal; r.Moved.IsZero() {
		r.Moved = time.Now().UTC()
	}
}

const addressChanged = "The public address of this computer is not the one from the start of the run. ALLOWED_IPS has only that one, and a change of it would start Postgres again. " +
	"So no login works until this computer has the old address again."

// allowed looks if the server refuses this computer because of a new address. The client
// trusts exactly the certificate that the server shows, and sends no password.
func (d *Driver) allowed(ctx context.Context, p peer) error {
	o, seen, _ := p.Knock(ctx, d.Dial, true)
	switch {
	case o == Denied && witness.PublicIPv4(seen) && seen.String() != d.spec.Allow:
		d.move()
		return platform.Plain(addressChanged)
	case o == AsksPassword && d.away:
		d.away = false
		d.Log("# This computer has the address from the start of the run again.")
	}
	return nil
}

// accepted reads the last certificate that accept saved.
func (d *Driver) accepted() (text []byte, c lifetime, err error) {
	if text, err = os.ReadFile(filepath.Join(d.dir, chainFile)); err != nil {
		return nil, c, err
	}
	b, _ := pem.Decode(text)
	if b == nil {
		return nil, c, platform.Plain("the certificate is not readable")
	}
	leaf, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		return nil, c, err
	}
	return text, lifetime{witness.Fingerprint(leaf.Raw), leaf.NotBefore, leaf.NotAfter}, nil
}

// first keeps the certificate from before the renewal.
func (d *Driver) first() error {
	text, c, err := d.accepted()
	if err != nil {
		return err
	}
	d.state.Long.First = c
	return os.WriteFile(filepath.Join(d.dir, firstChain), text, 0o600)
}

// restored is the client for the certificate of a run from before.
func (d *Driver) restored() error {
	last := d.state.Long.Next
	if last.Print == "" {
		last = d.state.Long.First
	}
	roots, err := d.authorities()
	if err == nil && last.Print != "" {
		d.peer = peer{Address: d.postgres(), Name: d.host(), Print: last.Print, Roots: roots}
	}
	return err
}

// lookNow reads the state one time, and changes nothing. renewed tells that the image has a
// new certificate. A fatal error is a proven wrong fact. Each other error is only a failed look.
func (d *Driver) lookNow(ctx context.Context) (renewed bool, err error) {
	l := d.state.Long
	var problems []error
	if o, _, shown, _ := d.sight(ctx); o == Denied || o == AsksPassword {
		problems = append(problems, d.allowed(ctx, d.pin(shown[0])))
	} else {
		problems = append(problems, platform.Plain("the last answer of the address: "+string(o)))
	}
	problems = append(problems, d.failures(ctx))
	got, err := d.look(ctx)
	switch {
	case err != nil:
		return false, errors.Join(append(problems, err)...)
	case got["system_id"] != l.Before["system_id"]:
		return false, stop("this is a different database")
	case got["started"] != l.Before["started"]:
		return false, stop("Postgres started again during the wait")
	case got["fingerprint"] == "none": // From the script, if its client got no certificate.
		problems = append(problems, platform.Plain("Postgres showed no certificate in the container"))
	case got["fingerprint"] != l.First.Print:
		return true, nil
	case got["issued"] != l.Before["issued"]:
		// The image can go back to the certificate from before, and try again later.
		problems = append(problems, platform.Plain("the volume has a new file, but Postgres shows the same certificate as before the wait"))
	}
	return false, errors.Join(problems...)
}

// awaits looks until the image has a new certificate.
func (d *Driver) awaits(ctx context.Context, end time.Time) (map[string]string, error) {
	r, missing := &d.state.Long.Renewal, 0
	r.Limit = end.UTC()
	d.Log("# The wait ends at " + r.Limit.Format(time.RFC3339) + " at the latest. To end the run early, stop this tool, and use: tls cleanup -dir " + d.dir)
	for {
		last := time.Now().After(end)
		renewed, err := d.lookNow(ctx)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if r.Looks++; isFatal(err) {
			return nil, err
		}
		if err != nil {
			r.FailedLooks++
			d.Log("# This look failed, and the run continues: " + d.clean(strings.ReplaceAll(err.Error(), "\n", "; ")))
		}
		if err == nil || !d.appMissing(ctx) {
			missing = 0
		} else if missing++; missing >= d.Time.Looks {
			return nil, stop("the app does not exist any more")
		}
		if err := d.saveState(); err != nil {
			d.Log("# The state is not on the disk: " + err.Error())
		}
		if renewed {
			return map[string]string{"looks": strconv.Itoa(r.Looks), "failed_looks": strconv.Itoa(r.FailedLooks)}, nil
		}
		if last {
			return nil, errors.Join(platform.Plain("the image did not renew the certificate before "+r.Limit.Format(time.RFC3339)), err)
		}
		d.rest(ctx, end)
	}
}

// rest is the time between two looks. The last look comes directly after the end.
func (d *Driver) rest(ctx context.Context, end time.Time) {
	pause := d.pause
	if pause == 0 {
		pause = lookMinutes * time.Minute
	}
	select {
	case <-ctx.Done():
	case <-time.After(min(pause, max(time.Until(end), 0)+time.Millisecond)):
	}
}

// selfRenewal has the steps after the first certificate. After the wait, each step can try
// again until the same limit, so a short problem of the network does not end the run. One try
// has a minute, and the next one comes after the normal time between two looks.
func (d *Driver) selfRenewal(ctx context.Context, password *string) []task {
	l := d.state.Long
	latest := d.latest
	if latest == nil {
		latest = latestRenewal
	}
	patient := func(do func() (map[string]string, error)) func() (map[string]string, error) {
		return func() (map[string]string, error) {
			before, end := d.Time.Ready, latest(l.First)
			defer func() { d.Time.Ready = before }()
			if soon := time.Now().Add(before); end.Before(soon) {
				end = soon
			}
			for d.Time.Ready = min(before, d.minute()); ; d.rest(ctx, end) {
				last := time.Now().After(end)
				facts, err := do()
				if err == nil || isFatal(err) || last || ctx.Err() != nil {
					return facts, err
				}
				d.Log("# This try failed, and the run continues: " + d.clean(strings.ReplaceAll(err.Error(), "\n", "; ")))
			}
		}
	}
	return []task{
		{"Wait until the image renews the certificate by itself", func() (map[string]string, error) {
			return d.awaits(ctx, latest(l.First))
		}},
		{"A client with verify-full gets a different certificate with a later start", patient(func() (facts map[string]string, err error) {
			err = d.until(ctx, d.Time.Ready, "new certificate for a client", func() error {
				o, trusted, shown, _ := d.sight(ctx)
				switch {
				case shown == nil:
					return platform.Plain("the last answer of the address: " + string(o))
				case witness.Fingerprint(shown[0].Raw) == l.First.Print:
					return platform.Plain("the server shows the same certificate as before the wait")
				case !trusted:
					return platform.Plain("verify-full refuses the new certificate")
				case !shown[0].NotBefore.After(l.First.Starts):
					return stop("the new certificate does not start later than the first one")
				}
				facts, err = d.accept(shown)
				return err
			})
			if err == nil {
				_, l.Next, err = d.accepted()
			}
			return facts, err
		})},
		{"Postgres did not stop for the renewal, and port 80 is closed again", patient(func() (map[string]string, error) {
			got, err := d.settled(ctx, l.Before["system_id"])
			if err != nil {
				return nil, err
			}
			first, one := moment(l.Before["issued"])
			renewed, two := moment(got["issued"])
			switch {
			case got["started"] != l.Before["started"]:
				return nil, stop("Postgres started again for the renewal")
			case one != nil || two != nil || !renewed.After(first):
				return nil, platform.Plain("the volume does not have the new certificate")
			case renewed.After(latest(l.First)): // A new process can come after the limit.
				return nil, stop("the image renewed the certificate only after the limit of the wait")
			}
			l.Renewal.Renewed = renewed
			return map[string]string{"port_80_inside": got["port80"], "port_80_outside": "closed", "postgres_start": got["started"]}, d.shut80(ctx)
		})},
		{"Log in with verify-full and the password after the renewal", patient(func() (map[string]string, error) {
			if err := d.until(ctx, d.Time.Ready, "way from this computer", func() error { return d.allowed(ctx, d.peer) }); err != nil {
				return nil, err
			}
			got, err := d.enter(ctx, *password, l.Before["system_id"])
			if err != nil {
				return nil, err
			}
			if got["postgres_start"] != l.Before["started"] {
				return nil, stop("Postgres started again for the renewal")
			}
			return got, d.until(ctx, d.Time.Ready, "log with the failed requests", func() error { return d.failures(ctx) })
		})},
	}
}

var ipv4 = regexp.MustCompile(`\b[0-9]{1,3}(?:\.[0-9]{1,3}){3}\b`)

// strangers removes each public address except the one of the app. Postgres logs the address of
// a refused client, and this computer can have a new one that the run never saw.
func (d *Driver) strangers(text string) string {
	return ipv4.ReplaceAllStringFunc(text, func(s string) string {
		if a, err := netip.ParseAddr(s); err != nil || !witness.PublicIPv4(a) || s == d.state.Endpoint.Address {
			return s
		}
		return "ADDRESS"
	})
}

// moment reads a time from the container.
func moment(text string) (time.Time, error) {
	seconds, err := strconv.ParseFloat(text, 64)
	return time.UnixMilli(int64(seconds * 1000)).UTC(), err
}

// failures adds the failed requests in the log to the known ones. The log can lose old lines,
// so each look reads it.
func (d *Driver) failures(ctx context.Context) error {
	const mark = "[magic] - The reason: "
	args := d.logArgs("reason")
	d.planned = [][]string{args}
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	var page struct {
		Items *[]struct {
			At      string `json:"timestamp"`
			Message any    `json:"message"`
		} `json:"items"`
	}
	if err != nil || reply.Code != 0 || json.Unmarshal(reply.Out, &page) != nil || page.Items == nil {
		return errors.Join(err, platform.Plain("the log has no answer in the known form"))
	}
	r := &d.state.Long.Renewal
	for _, item := range *page.Items {
		for _, line := range linesWith(item.Message, mark) {
			_, why, _ := strings.Cut(line, mark)
			if strings.HasPrefix(why, string(tlsconfig.ReasonStorage)) || strings.HasPrefix(why, string(tlsconfig.ReasonFile)) {
				continue // The reason of MP613: the authority gave the certificate, but the volume has a problem.
			}
			if x := (FailedRequest{item.At, d.clean(why)}); !slices.Contains(r.Requests, x) {
				r.Requests = append(r.Requests, x)
			}
		}
	}
	slices.SortStableFunc(r.Requests, func(a, b FailedRequest) int { return strings.Compare(a.At, b.At) })
	return nil
}

// runLong does the test, or only its end if this began in a process from before. If Over stays
// empty, the run stays open.
func (d *Driver) runLong(ctx context.Context, test func(context.Context) error) error {
	switch over := d.state.Long.Over; over {
	case "":
	case passedAll:
		return nil
	default:
		return platform.Plain(over)
	}
	// A CLI that does not work now is no reason to remove the app.
	if err := d.version(ctx); err != nil {
		return err
	}
	err := test(ctx)
	if err != nil && ctx.Err() == nil { // The cleanup deletes the volume.
		err = errors.Join(err, d.keep(ctx))
	}
	if err == nil || ctx.Err() == nil {
		d.over(err)
	}
	return err
}

// over marks the end of the test before the cleanup. A new process then only cleans up.
func (d *Driver) over(err error) {
	d.state.Long.Over = passedAll
	if err != nil {
		d.state.Long.Over = d.clean(err.Error())
	}
	if err := d.saveState(); err != nil {
		d.Log("# The state is not on the disk: " + err.Error())
	}
}

// stays tells the two ways out of a run that stays.
func (d *Driver) stays() error {
	if d.book.App.State == reliability.Planned {
		return platform.Plain("The run has no app yet. The same command continues it")
	}
	return platform.Plain(fmt.Sprintf("THE RUN IS NOT OVER, AND ITS APP STAYS. The same command continues it. To end it: tls cleanup -dir %s", d.dir))
}
