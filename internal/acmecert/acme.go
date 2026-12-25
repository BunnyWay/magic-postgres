package acmecert

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
	"github.com/mholt/acmez/v3"
	"github.com/mholt/acmez/v3/acme"
)

// ACMEConfig describes the account at one authority. The zero value permits
// nothing, and no value has a default authority.
type ACMEConfig struct {
	// Directory is the HTTPS address of the authority.
	Directory string
	// AcceptTerms tells that the customer accepts the terms of the authority.
	// Never set it without a decision of the customer.
	AcceptTerms bool
	Account     *Account
	// Roots are for the connection to the authority, and not for its
	// certificates. Nil means those of the system.
	Roots *x509.CertPool
}

// ACME connects the acmez library to an Authority. The library does the
// protocol and its signatures.
type ACME struct {
	config ACMEConfig
	host   string
	// dial opens the connections. Only the tests replace it.
	dial func(ctx context.Context, network, address string) (net.Conn, error)
}

var _ Authority = (*ACME)(nil)

// NewACME checks the configuration. It connects to nobody, and creates no key.
func NewACME(c ACMEConfig) (*ACME, error) {
	if !c.AcceptTerms {
		return nil, problem(ReasonTerms, "", nil)
	}
	if c.Account == nil {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	host, err := directoryHost(c.Directory)
	if err != nil {
		return nil, err
	}
	return &ACME{config: c, host: host, dial: (&net.Dialer{Timeout: 10 * time.Second}).DialContext}, nil
}

// CheckDirectory tells if the address of an authority can work. It connects to
// nobody.
func CheckDirectory(directory string) error {
	_, err := directoryHost(directory)
	return err
}

func directoryHost(directory string) (string, error) {
	// The cause would contain the address.
	u, err := url.Parse(directory)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || strings.ContainsAny(directory, "?#") {
		return "", problem(ReasonDirectory, "", nil)
	}
	return u.Host, nil
}

// Obtain implements Authority. It makes one order.
func (a *ACME) Obtain(ctx context.Context, o Order, c *Challenge) ([]byte, error) {
	csr, err := x509.ParseCertificateRequest(o.CSR)
	if err != nil || !only(o.Names, csr.DNSNames, csr.IPAddresses) {
		return nil, problem(ReasonRequest, "", nil)
	}
	// The library also finds types of names that x509 does not show.
	params, err := acmez.OrderParametersFromCSR(acme.Account{}, csr)
	if err != nil || len(params.Identifiers) != len(csr.DNSNames)+len(csr.IPAddresses) {
		return nil, problem(ReasonRequest, "", nil)
	}
	params.Profile = o.Profile
	// The key is on the volume before the authority knows it.
	key, err := a.config.Account.key(a.config.Directory)
	if err != nil {
		return nil, err
	}

	inner, stop := context.WithTimeout(ctx, requestTime)
	defer stop()
	transport := a.transport()
	defer transport.CloseIdleConnections()
	w := &wire{next: transport, directory: a.config.Directory, host: a.host, stop: stop}
	w.deadline, _ = inner.Deadline()
	s := &solver{challenge: c}
	client := acmez.Client{
		Client: &acme.Client{Directory: a.config.Directory, HTTPClient: &http.Client{Transport: w,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}},
		ChallengeSolvers: map[string]acmez.Solver{acme.ChallengeTypeHTTP01: s},
	}

	chain, err := obtain(inner, client, params, acme.Account{PrivateKey: key, TermsOfServiceAgreed: true})
	switch {
	case err == nil:
		return chain, nil
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case s.fault != nil:
		return nil, s.fault
	}
	return nil, w.explain(err)
}

var (
	errAccount = errors.New("the account is not in use")
	errProfile = errors.New("the authority does not have the profile")
	errChain   = errors.New("there is no chain")
)

func obtain(ctx context.Context, client acmez.Client, params acmez.OrderParameters, account acme.Account) ([]byte, error) {
	// The library checks this too, but only after it creates an account, and
	// its error is only a text.
	d, err := client.GetDirectory(ctx)
	if err != nil {
		return nil, err
	}
	if params.Profile != "" {
		if d.Meta == nil {
			return nil, errProfile
		}
		if _, ok := d.Meta.Profiles[params.Profile]; !ok {
			return nil, errProfile
		}
	}
	// With a known key, the authority returns the same account.
	if params.Account, err = client.NewAccount(ctx, account); err != nil {
		return nil, err
	}
	if params.Account.Status != acme.StatusValid {
		return nil, errAccount
	}
	chains, err := client.ObtainCertificate(ctx, params)
	if err != nil {
		return nil, err
	}
	if len(chains) == 0 {
		return nil, errChain
	}
	// The first one is the choice of the authority. The Issuer checks it.
	return chains[0].ChainPEM, nil
}

func (a *ACME) transport() *http.Transport {
	return &http.Transport{
		// There is no proxy, so the environment cannot change the way.
		DialContext:         a.dial,
		TLSClientConfig:     &tls.Config{RootCAs: a.config.Roots, MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		// The library asks for renewal information after it has the
		// certificate, up to 9 times. With this limit, the certificate is not
		// lost if there is no answer.
		ResponseHeaderTimeout: 20 * time.Second,
	}
}

// solver connects the library to the Challenge. One goroutine uses it.
type solver struct {
	challenge *Challenge
	// fault is the last problem here, because the library adds its own text.
	fault error
}

func (s *solver) Present(ctx context.Context, ch acme.Challenge) error {
	kind := "dns"
	if _, err := netip.ParseAddr(ch.Identifier.Value); err == nil {
		kind = "ip"
	}
	if ch.Type != acme.ChallengeTypeHTTP01 || ch.Identifier.Type != kind || ch.Wildcard {
		s.fault = problem(ReasonChallenge, "it is for a different name", nil)
	} else {
		s.fault = s.challenge.Present(ctx, ch.Identifier.Value, ch.Token, ch.KeyAuthorization)
	}
	return s.fault
}

func (s *solver) CleanUp(_ context.Context, ch acme.Challenge) error {
	s.challenge.CleanUp(ch.Token)
	return nil
}

// wire is the way to one authority, for one order. It keeps the Retry-After
// that the library drops, and limits what the authority can do.
type wire struct {
	next            http.RoundTripper
	directory, host string
	deadline        time.Time
	// stop ends the order, because the library would try again too soon.
	stop context.CancelFunc

	mu sync.Mutex
	// wait is the last pause that the authority asked for.
	wait time.Duration
	// foreign tells that the authority sent us to a different computer, and
	// broken that the last request got no answer.
	foreign, broken bool
}

var errForeign = errors.New("the address belongs to a different computer")

// RoundTrip implements http.RoundTripper.
func (w *wire) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Scheme != "https" || r.URL.Host != w.host {
		if r.Body != nil {
			r.Body.Close()
		}
		w.note(func() { w.foreign = true })
		return nil, errForeign
	}
	got, err := w.next.RoundTrip(r)
	w.note(func() { w.broken = err != nil })
	if err != nil {
		return nil, err
	}
	got.Body = http.MaxBytesReader(nil, got.Body, largest)
	// The other GET is for the renewal information. It is optional, and its
	// Retry-After is not for the order.
	if r.Method == http.MethodGet && r.URL.String() != w.directory {
		return got, nil
	}
	wait := retryAfter(got.Header, time.Now())
	refused := got.StatusCode >= 400
	if wait <= 0 || !refused && time.Now().Add(wait).Before(w.deadline) {
		return got, nil
	}
	w.note(func() { w.wait = wait })
	// After a different refusal, the library stops on its own, and its error
	// has the reason.
	if !refused || got.StatusCode >= 500 {
		w.stop()
	}
	return got, nil
}

func (w *wire) note(change func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	change()
}

// retryAfter returns zero if there is no useful time.
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := h.Get("Retry-After")
	if v == "" {
		return 0
	}
	if v[0] >= '0' && v[0] <= '9' {
		// A number that is too large is a long time. The pace has a limit.
		seconds, _ := strconv.ParseUint(v, 10, 64)
		return time.Duration(min(seconds, 10*365*24*3600)) * time.Second
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0
	}
	return max(at.Sub(now), 0)
}

// details explain the refusals that the customer can change.
var details = map[string]string{
	acme.ProblemTypeRateLimited:             "it got too many requests",
	acme.ProblemTypeUserActionRequired:      "its terms are new, and somebody must accept them",
	acme.ProblemTypeExternalAccountRequired: "it needs an account that the image cannot create",
	acme.ProblemTypeCAA:                     "a CAA record of the domain does not permit it",
	acme.ProblemTypeDNS:                     "it cannot find the address of the domain",
	acme.ProblemTypeConnection:              "it cannot connect to port 80 of the app",
	acme.ProblemTypeIncorrectResponse:       "a different server answers on port 80 of the app",
	acme.ProblemTypeRejectedIdentifier:      "it does not accept the name of the app",
	acme.ProblemTypeUnsupportedIdentifier:   "it does not accept the name of the app",
}

var kindPattern = regexp.MustCompile(`^urn:ietf:params:acme:error:[A-Za-z]{1,40}\z`)

// explain makes a problem without a text of the authority or of the library,
// because such a text can have anything.
func (w *wire) explain(err error) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	var detail string
	var cause error
	var refusal acme.Problem
	switch {
	case errors.Is(err, errProfile):
		detail = "it does not have the profile of the order"
	case errors.Is(err, errAccount):
		detail = "the account is not in use any more"
	case errors.As(err, &refusal):
		detail = details[refusal.Type]
		if _, checked := refusal.Resource.(acme.Authorization); checked && refusal.Type == acme.ProblemTypeUnauthorized {
			detail = details[acme.ProblemTypeIncorrectResponse]
		}
		if kindPattern.MatchString(refusal.Type) {
			cause = fmt.Errorf("%s, status %d", refusal.Type, refusal.Status)
		}
	case w.foreign:
		detail = "it uses an address of a different computer"
	case w.wait > 0:
		detail = "it is not ready"
	case w.broken:
		detail = "there is no safe connection to it"
	}
	if w.wait > 0 {
		cause = &Later{After: w.wait, Err: cause}
	}
	return problem(tlsconfig.ReasonAuthority, detail, cause)
}
