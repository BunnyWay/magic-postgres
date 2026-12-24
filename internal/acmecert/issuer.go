package acmecert

import (
	"bytes"
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// Order is one certificate that the library must get.
type Order struct {
	// Names are the only names to prove. They are also exactly those in the CSR.
	Names tlsconfig.Names
	// CSR is the signed request in DER form. The library never gets the key.
	CSR []byte
	// Profile is the name of a type of certificate at this authority. If it is
	// not empty, and the library cannot ask for it, Obtain must fail.
	Profile string
}

// Authority is a mature ACME library, with its account.
//
// Obtain makes one try, and proves each name with "c" only. It must not use a
// different type of check, or its own server. It returns the chain in PEM form,
// the certificate of the server first. If the authority tells when to come
// back, the error contains a Later.
//
// Nothing here depends on its good behaviour: the Issuer checks the answer, and
// continues without a library that does not stop.
type Authority interface {
	Obtain(ctx context.Context, o Order, c *Challenge) (chain []byte, err error)
}

// Later is a refusal with a time to wait, for example because of a limit.
type Later struct {
	After time.Duration
	Err   error
}

func (l *Later) Error() string { return fmt.Sprintf("the authority wants a pause of %v", l.After) }

func (l *Later) Unwrap() error { return l.Err }

// Config describes the requests to an authority.
type Config struct {
	Authority Authority
	Endpoint  Endpoint
	// Profile goes into each Order.
	Profile string
	// Roots must be the same as in tlsconfig.Config.
	Roots *x509.CertPool
}

const (
	// requestTime is the longest time for one request.
	requestTime = 5 * time.Minute
	// largest is more than any real chain needs.
	largest = 1 << 20
)

// Issuer is the guard between tlsconfig and a library. It implements
// tlsconfig.Issuer, but it works only below a Controller.
type Issuer struct {
	config Config
	listen listenFunc
	// running has one place, for the one request that can run.
	running chan struct{}
}

// NewIssuer checks the configuration. It opens no port, and asks nobody.
func NewIssuer(c Config) (*Issuer, error) {
	if c.Authority == nil {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	if !c.Endpoint.listen.IsValid() {
		return nil, problem(ReasonEndpoint, "", nil)
	}
	return &Issuer{config: c, listen: listenTCP, running: make(chan struct{}, 1)}, nil
}

// attempt connects one Refresh of the manager with the request that it causes.
// Only one goroutine uses it.
type attempt struct {
	// permitted tells that the pace allows a request now.
	permitted bool
	// protect ends the Refresh after a failure. If not, the manager would
	// publish its self-signed certificate after the end of a trusted one. It is
	// nil if no trusted certificate is in use.
	protect context.CancelFunc

	// asked tells that the authority got a request, and obtained that it gave
	// a certificate, which can be wrong.
	asked, obtained bool
	err             error
}

type attemptKey struct{}

func (a *attempt) in(ctx context.Context) context.Context {
	return context.WithValue(ctx, attemptKey{}, a)
}

// Issue implements tlsconfig.Issuer.
func (i *Issuer) Issue(ctx context.Context, r tlsconfig.Request) ([]byte, error) {
	a, _ := ctx.Value(attemptKey{}).(*attempt)
	if a == nil {
		return nil, problem(ReasonPace, "", nil)
	}
	chain, err := i.issue(ctx, a, r)
	if a.err = err; err == nil {
		return chain, nil
	}
	if a.protect != nil {
		a.protect()
	}
	return nil, err
}

func (i *Issuer) issue(ctx context.Context, a *attempt, r tlsconfig.Request) ([]byte, error) {
	if !a.permitted {
		return nil, problem(ReasonPace, "", nil)
	}
	public, err := i.examine(r)
	if err != nil {
		return nil, err
	}
	select {
	case i.running <- struct{}{}:
	default:
		return nil, problem(ReasonRunning, "", nil)
	}
	a.asked = true
	chain, err := i.obtain(ctx, r)
	if err != nil {
		return nil, err
	}
	a.obtained = true
	if err := i.verify(chain, public, time.Now()); err != nil {
		return nil, err
	}
	return chain, nil
}

// examine refuses a request that is not exactly for the names of the endpoint.
func (i *Issuer) examine(r tlsconfig.Request) (crypto.PublicKey, error) {
	ours := i.config.Endpoint.names
	if r.Names.Domain() != ours.Domain() || !slices.Equal(r.Names.Addresses(), ours.Addresses()) {
		return nil, problem(ReasonRequest, "", nil)
	}
	csr, err := x509.ParseCertificateRequest(r.CSR)
	if err == nil {
		err = csr.CheckSignature()
	}
	if err != nil {
		return nil, problem(ReasonRequest, "", err)
	}
	if !only(ours, csr.DNSNames, csr.IPAddresses) || len(csr.EmailAddresses)+len(csr.URIs) != 0 || len(csr.Subject.Names) != 0 {
		return nil, problem(ReasonRequest, "", nil)
	}
	return csr.PublicKey, nil
}

// obtain runs the library, and returns at the latest when the time is over. The
// caller already has the place in "running", and the library gives it back.
func (i *Issuer) obtain(ctx context.Context, r tlsconfig.Request) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTime)
	defer cancel()
	c := newChallenge(i.config.Endpoint, i.listen)
	defer c.close()
	type result struct {
		chain []byte
		err   error
	}
	done := make(chan result, 1)
	go func() {
		var got result
		defer func() {
			// A fault of the library must not stop the database.
			if p := recover(); p != nil {
				got = result{err: fmt.Errorf("panic: %v", p)}
			}
			<-i.running
			done <- got
		}()
		got.chain, got.err = i.config.Authority.Obtain(ctx, Order{r.Names, r.CSR, i.config.Profile}, c)
	}()
	var got result
	select {
	case got = <-done:
	case <-ctx.Done():
		got.err = ctx.Err()
	}
	if got.err == nil {
		return got.chain, nil
	}
	if fault := c.problem(); fault != nil {
		return nil, fault
	}
	var known *tlsconfig.Problem
	if errors.As(got.err, &known) {
		return nil, got.err
	}
	return nil, problem(tlsconfig.ReasonAuthority, "", got.err)
}

// verify looks at the answer before the manager does. The manager checks more,
// but after a refusal there, it would use its self-signed certificate.
func (i *Issuer) verify(chain []byte, public crypto.PublicKey, now time.Time) error {
	if len(chain) > largest {
		return problem(tlsconfig.ReasonAuthority, "the answer is too large", nil)
	}
	all, err := parse(chain)
	if err != nil {
		return err
	}
	c, others := all[0], x509.NewCertPool()
	for _, o := range all[1:] {
		others.AddCert(o)
	}
	k, ok := c.PublicKey.(interface{ Equal(crypto.PublicKey) bool })
	switch {
	case !ok || !k.Equal(public):
		return problem(tlsconfig.ReasonMismatch, "", nil)
	case !only(i.config.Endpoint.names, c.DNSNames, c.IPAddresses) || len(c.EmailAddresses)+len(c.URIs) != 0:
		return problem(tlsconfig.ReasonOtherNames, "", nil)
	case now.Before(c.NotBefore):
		return problem(tlsconfig.ReasonNotYetValid, "", nil)
	case now.After(c.NotAfter):
		return problem(tlsconfig.ReasonExpired, "", nil)
	}
	// The default is a certificate for a server.
	if _, err := c.Verify(x509.VerifyOptions{Roots: i.config.Roots, Intermediates: others, CurrentTime: now}); err != nil {
		return problem(tlsconfig.ReasonUntrusted, "", err)
	}
	if c.NotAfter.Sub(now) <= c.NotAfter.Sub(c.NotBefore)/2 {
		return problem(tlsconfig.ReasonAuthority, "the new certificate ends too soon", nil)
	}
	return nil
}

func parse(chain []byte) (all []*x509.Certificate, err error) {
	// The library skips a damaged part without an error, so this counts them.
	begins := bytes.Count(chain, []byte("-----BEGIN "))
	for len(bytes.TrimSpace(chain)) > 0 {
		b, rest := pem.Decode(chain)
		if b == nil || b.Type != "CERTIFICATE" {
			return nil, problem(tlsconfig.ReasonNotPEM, "", nil)
		}
		c, err := x509.ParseCertificate(b.Bytes)
		if err != nil {
			return nil, problem(tlsconfig.ReasonNotPEM, "", err)
		}
		all, chain = append(all, c), rest
	}
	if len(all) == 0 || len(all) != begins {
		return nil, problem(tlsconfig.ReasonNotPEM, "", nil)
	}
	return all, nil
}

// only tells if the lists have exactly the names, and no other.
func only(n tlsconfig.Names, domains []string, ips []net.IP) bool {
	var want []string
	if n.Domain() != "" {
		want = []string{n.Domain()}
	}
	var found []netip.Addr
	for _, ip := range ips {
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			return false
		}
		found = append(found, a.Unmap())
	}
	slices.SortFunc(found, netip.Addr.Compare)
	return slices.EqualFunc(domains, want, strings.EqualFold) && slices.Equal(found, n.Addresses())
}
