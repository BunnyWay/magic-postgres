package acmecert

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net"
	"net/url"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

func newIssuer(t testing.TB, a *authority, n tlsconfig.Names) *Issuer {
	t.Helper()
	i, err := NewIssuer(Config{Authority: a, Endpoint: endpoint(t, n), Profile: "shortlived", Roots: a.roots()})
	if err != nil {
		t.Fatal(err)
	}
	i.listen = a.doors.listen
	return i
}

func csr(t testing.TB, r *x509.CertificateRequest) []byte {
	t.Helper()
	return signed(t, r, newKey(t))
}

func signed(t testing.TB, r *x509.CertificateRequest, key crypto.Signer) []byte {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, r, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func forIP(ip ...string) *x509.CertificateRequest {
	r := &x509.CertificateRequest{}
	for _, a := range ip {
		r.IPAddresses = append(r.IPAddresses, net.ParseIP(a))
	}
	return r
}

func permitted() *attempt { return &attempt{permitted: true} }

func TestNewIssuer(t *testing.T) {
	a := newAuthority(t)
	_, err := NewIssuer(Config{Authority: a})
	wants(t, err, ReasonEndpoint)
	_, err = NewIssuer(Config{Endpoint: endpoint(t, names(t, "", "9.9.9.9"))})
	wants(t, err, tlsconfig.ReasonSetup)
}

func TestIssue(t *testing.T) {
	for _, n := range []tlsconfig.Names{names(t, "db.bunny.net"), names(t, "", "9.9.9.9", "2620:fe::fe")} {
		a := newAuthority(t)
		i := newIssuer(t, a, n)
		r := &x509.CertificateRequest{}
		if n.Domain() != "" {
			r.DNSNames = []string{n.Domain()}
		}
		for _, ip := range n.Addresses() {
			r.IPAddresses = append(r.IPAddresses, ip.AsSlice())
		}
		p := permitted()
		request := tlsconfig.Request{Names: n, CSR: csr(t, r)}
		chain, err := i.Issue(p.in(t.Context()), request)
		if err != nil || !p.asked || !p.obtained || p.err != nil || bytes.Count(chain, []byte("BEGIN CERTIFICATE")) != 2 {
			t.Errorf("got %v, %+v", err, p)
		}
		if a.last.Profile != "shortlived" || !bytes.Equal(a.last.CSR, request.CSR) {
			t.Error("the order is not complete")
		}
		if opened, open := a.doors.count(); opened != 1 || open != 0 {
			t.Errorf("the port opened %d times, and %d are open", opened, open)
		}
	}
}

// TestPermission shows that only the controller can cause a request. So a
// different caller of Refresh cannot use up the limits of the authority.
func TestPermission(t *testing.T) {
	a := newAuthority(t)
	n := names(t, "", "9.9.9.9")
	i, r := newIssuer(t, a, n), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))}
	_, err := i.Issue(t.Context(), r)
	wants(t, err, ReasonPace)
	p := &attempt{}
	_, err = i.Issue(p.in(t.Context()), r)
	wants(t, err, ReasonPace)
	if len(a.requests()) != 0 || p.asked {
		t.Error("the authority got a request")
	}
}

func TestRequestNames(t *testing.T) {
	uri, _ := url.Parse("https://bunny.net")
	ours := names(t, "", "9.9.9.9")
	good := csr(t, forIP("9.9.9.9"))
	broken := bytes.Clone(good)
	broken[len(broken)-1] ^= 1
	for name, r := range map[string]tlsconfig.Request{
		"other names":     {Names: names(t, "", "8.8.8.8"), CSR: good},
		"more names":      {Names: names(t, "", "8.8.8.8", "9.9.9.9"), CSR: good},
		"other CSR":       {Names: ours, CSR: csr(t, forIP("8.8.8.8"))},
		"more in CSR":     {Names: ours, CSR: csr(t, forIP("9.9.9.9", "8.8.8.8"))},
		"domain in CSR":   {Names: ours, CSR: csr(t, &x509.CertificateRequest{IPAddresses: forIP("9.9.9.9").IPAddresses, DNSNames: []string{"bunny.net"}})},
		"subject in CSR":  {Names: ours, CSR: csr(t, &x509.CertificateRequest{IPAddresses: forIP("9.9.9.9").IPAddresses, Subject: pkix.Name{CommonName: "bunny.net"}})},
		"URI in CSR":      {Names: ours, CSR: csr(t, &x509.CertificateRequest{IPAddresses: forIP("9.9.9.9").IPAddresses, URIs: []*url.URL{uri}})},
		"e-mail in CSR":   {Names: ours, CSR: csr(t, &x509.CertificateRequest{IPAddresses: forIP("9.9.9.9").IPAddresses, EmailAddresses: []string{"a@bunny.net"}})},
		"wrong signature": {Names: ours, CSR: broken},
		"no CSR":          {Names: ours},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAuthority(t)
			p := permitted()
			_, err := newIssuer(t, a, ours).Issue(p.in(t.Context()), r)
			wants(t, err, ReasonRequest)
			if len(a.requests()) != 0 || p.asked {
				t.Error("the authority got the request")
			}
		})
	}
}

// TestAnswer shows that nothing of the authority is trusted.
func TestAnswer(t *testing.T) {
	stranger := newAuthority(t)
	for name, c := range map[string]struct {
		spoil func(*authority)
		want  tlsconfig.Reason
	}{
		"other key": {func(a *authority) { a.signFor = newKey(t).Public() }, tlsconfig.ReasonMismatch},
		"other name": {func(a *authority) {
			a.change = func(c *x509.Certificate) { c.IPAddresses = forIP("8.8.8.8").IPAddresses }
		}, tlsconfig.ReasonOtherNames},
		"more names":   {func(a *authority) { a.change = func(c *x509.Certificate) { c.DNSNames = []string{"bunny.net"} } }, tlsconfig.ReasonOtherNames},
		"unknown root": {func(a *authority) { a.root, a.mid, a.key = stranger.root, stranger.mid, stranger.key }, tlsconfig.ReasonUntrusted},
		"for clients": {func(a *authority) {
			a.change = func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }
		}, tlsconfig.ReasonUntrusted},
		"expired": {func(a *authority) {
			a.change = func(c *x509.Certificate) { c.NotAfter = time.Now().Add(-time.Minute) }
		}, tlsconfig.ReasonExpired},
		"not yet valid": {func(a *authority) {
			a.change = func(c *x509.Certificate) { c.NotBefore = time.Now().Add(time.Hour) }
		}, tlsconfig.ReasonNotYetValid},
		"half used": {func(a *authority) {
			a.change = func(c *x509.Certificate) { c.NotBefore = time.Now().Add(-life) }
		}, tlsconfig.ReasonAuthority},
		"empty": {func(a *authority) {
			a.instead = func(context.Context, Order, *Challenge) ([]byte, error) { return nil, nil }
		}, tlsconfig.ReasonNotPEM},
		"text": {func(a *authority) {
			a.instead = func(_ context.Context, o Order, _ *Challenge) ([]byte, error) {
				chain, err := a.sign(o.CSR)
				return append(chain, "more"...), err
			}
		}, tlsconfig.ReasonNotPEM},
		"private key": {func(a *authority) {
			a.instead = func(_ context.Context, o Order, _ *Challenge) ([]byte, error) {
				chain, err := a.sign(o.CSR)
				return append(chain, "-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n"...), err
			}
		}, tlsconfig.ReasonNotPEM},
		"damaged part": {func(a *authority) {
			a.instead = func(_ context.Context, o Order, _ *Challenge) ([]byte, error) {
				chain, err := a.sign(o.CSR)
				return append([]byte("-----BEGIN CERTIFICATE-----\n!\n-----END CERTIFICATE-----\n"), chain...), err
			}
		}, tlsconfig.ReasonNotPEM},
		"too large": {func(a *authority) {
			a.instead = func(_ context.Context, o Order, _ *Challenge) ([]byte, error) {
				chain, err := a.sign(o.CSR)
				return append(chain, strings.Repeat("\n", 1<<20)...), err
			}
		}, tlsconfig.ReasonAuthority},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAuthority(t)
			n := names(t, "", "9.9.9.9")
			i := newIssuer(t, a, n)
			c.spoil(a)
			p := permitted()
			chain, err := i.Issue(p.in(t.Context()), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))})
			wants(t, err, c.want)
			if chain != nil || !p.obtained || p.err != err {
				t.Errorf("got %d bytes, %+v", len(chain), p)
			}
		})
	}
}

// TestFailureProtects shows that each failure ends the Refresh around it, if a
// trusted certificate is in use.
func TestFailureProtects(t *testing.T) {
	a := newAuthority(t)
	cause := errors.New("secret text")
	a.fail = func() error { return &Later{After: time.Hour, Err: cause} }
	n := names(t, "", "9.9.9.9")
	ctx, stop := context.WithCancel(t.Context())
	p := permitted()
	p.protect = stop
	_, err := newIssuer(t, a, n).Issue(p.in(ctx), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))})
	wants(t, err, tlsconfig.ReasonAuthority)
	var later *Later
	if ctx.Err() == nil || !errors.Is(err, cause) || !errors.As(err, &later) {
		t.Errorf("got %v, and the context has %v", err, ctx.Err())
	}
	if err != nil && strings.Contains(err.Error(), "secret") {
		t.Error("the text of the authority is in the problem")
	}
}

func TestPortProblemIsVisible(t *testing.T) {
	a := newAuthority(t)
	a.doors.fail = errors.New("in use")
	a.instead = func(ctx context.Context, _ Order, c *Challenge) ([]byte, error) {
		_ = c.Present(ctx, "9.9.9.9", token, answer)
		return nil, errors.New("a library hides the cause")
	}
	n := names(t, "", "9.9.9.9")
	_, err := newIssuer(t, a, n).Issue(permitted().in(t.Context()), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))})
	wants(t, err, ReasonBusyPort)
}

func TestPanic(t *testing.T) {
	a := newAuthority(t)
	a.instead = func(context.Context, Order, *Challenge) ([]byte, error) { panic("library") }
	n := names(t, "", "9.9.9.9")
	_, err := newIssuer(t, a, n).Issue(permitted().in(t.Context()), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))})
	wants(t, err, tlsconfig.ReasonAuthority)
}

// TestLibraryHangs shows that a library without an end cannot block the
// database, open the port later, or run two times.
func TestLibraryHangs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAuthority(t)
		release, late := make(chan struct{}), make(chan error, 1)
		a.instead = func(ctx context.Context, _ Order, c *Challenge) ([]byte, error) {
			if err := c.Present(ctx, "9.9.9.9", token, answer); err != nil {
				return nil, err
			}
			<-release
			late <- c.Present(context.Background(), "9.9.9.9", token, answer)
			return nil, nil
		}
		n := names(t, "", "9.9.9.9")
		i, r := newIssuer(t, a, n), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))}
		start := time.Now()
		_, err := i.Issue(permitted().in(t.Context()), r)
		wants(t, err, tlsconfig.ReasonAuthority)
		if took := time.Since(start); took != requestTime {
			t.Errorf("it took %v", took)
		}
		if _, open := a.doors.count(); open != 0 {
			t.Error("the port stays open")
		}
		_, err = i.Issue(permitted().in(t.Context()), r)
		wants(t, err, ReasonRunning)
		if len(a.requests()) != 1 {
			t.Error("two requests run at the same time")
		}
		close(release)
		wants(t, <-late, ReasonChallenge)
		synctest.Wait()
		a.set(func() { a.instead = nil })
		if _, err = i.Issue(permitted().in(t.Context()), r); err != nil {
			t.Errorf("after the end of the library: %v", err)
		}
	})
}

func TestStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := newAuthority(t)
		a.instead = func(ctx context.Context, _ Order, _ *Challenge) ([]byte, error) { <-ctx.Done(); return nil, ctx.Err() }
		n := names(t, "", "9.9.9.9")
		ctx, stop := context.WithTimeout(t.Context(), time.Second)
		defer stop()
		_, err := newIssuer(t, a, n).Issue(permitted().in(ctx), tlsconfig.Request{Names: n, CSR: csr(t, forIP("9.9.9.9"))})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
	})
}
