package alerts

import (
	"context"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// These tests use a server on this machine. The lookup is always a double, and
// connect leads each public address to that server.

type web struct {
	*httptest.Server
	hits atomic.Int32
}

func serve(t *testing.T, start func(*httptest.Server), answer http.HandlerFunc) *web {
	w := new(web)
	w.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.hits.Add(1)
		answer(rw, r)
	}))
	// The server complains when the image refuses it.
	w.Config.ErrorLog = log.New(io.Discard, "", 0)
	start(w.Server)
	t.Cleanup(w.Close)
	return w
}

func (w *web) address() netip.AddrPort { return netip.MustParseAddrPort(w.Listener.Addr().String()) }

func found(all ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) (out []netip.Addr, err error) {
		for _, a := range all {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

// outside is a dispatcher whose public addresses all lead to one server.
func outside(t *testing.T, url string, w *web, trusted bool) (d *Dispatcher, connected *[]string) {
	t.Helper()
	d, err := New(Config{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	connected = new([]string)
	d.network.lookup = found("8.8.8.8")
	d.network.connect = func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
		*connected = append(*connected, to.String())
		return new(net.Dialer).DialContext(ctx, "tcp", w.address().String())
	}
	if trusted {
		roots := x509.NewCertPool()
		roots.AddCert(w.Certificate())
		d.client.Transport.(*http.Transport).TLSClientConfig.RootCAs = roots
	}
	return d, connected
}

func ok(http.ResponseWriter, *http.Request) {}

func TestCall(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, func(rw http.ResponseWriter, r *http.Request) {
		if r.Host != "example.com:8443" || r.URL.RequestURI() != "/hook?key=1" || r.TLS.ServerName != "example.com" {
			t.Errorf("got %s %s %s", r.Host, r.URL, r.TLS.ServerName)
		}
	})
	d, connected := outside(t, "https://example.com:8443/hook?key=1", w, true)
	for range 2 {
		if f := d.try(t.Context(), []byte("{}")); f.Reason != "" {
			t.Fatalf("got %+v", f)
		}
	}
	// Each call looks for the address again, and keeps no connection open.
	if want := []string{"8.8.8.8:8443", "8.8.8.8:8443"}; w.hits.Load() != 2 || !slices.Equal(*connected, want) {
		t.Errorf("got %d calls to %v", w.hits.Load(), *connected)
	}
}

// TestPrivateAddress has names that lead to a private address. One such address
// is enough to refuse. Nothing may connect.
func TestPrivateAddress(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, ok)
	for _, addresses := range [][]string{
		{"127.0.0.1"}, {"169.254.169.254"}, {"10.0.0.1"}, {"::1"}, {"fd00:ec2::254"}, {"fe80::1%eth0"},
		{"::ffff:127.0.0.1"}, {"64:ff9b::7f00:1"}, {"0.0.0.0"},
		{"8.8.8.8", "127.0.0.1"}, {"2606:4700::1111", "::ffff:10.0.0.1", "8.8.8.8"},
	} {
		d, connected := outside(t, "https://example.com/", w, true)
		d.network.lookup = found(addresses...)
		if f := d.try(t.Context(), nil); f.Reason != ReasonPrivate || f.again || len(*connected) > 0 {
			t.Errorf("%v: got %+v, and connected to %v", addresses, f, *connected)
		}
	}
	// The same with the real connect, and with the port of a real server.
	d, err := New(Config{URL: "https://example.com:" + strings.Split(w.address().String(), ":")[1]})
	if err != nil {
		t.Fatal(err)
	}
	d.network.lookup = found("127.0.0.1")
	if f := d.try(t.Context(), nil); f.Reason != ReasonPrivate || w.hits.Load() != 0 {
		t.Errorf("got %+v and %d calls", f, w.hits.Load())
	}
}

// TestNameChanges has a name that is public only for the first question. The
// image must connect to the address that it checked, and not ask again.
func TestNameChanges(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, ok)
	d, connected := outside(t, "https://example.com/", w, true)
	asked := 0
	d.network.lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
		if asked++; asked > 1 {
			return found("169.254.169.254")(ctx, host)
		}
		return found("8.8.8.8")(ctx, host)
	}
	if f := d.try(t.Context(), nil); f.Reason != "" || asked != 1 || !slices.Equal(*connected, []string{"8.8.8.8:443"}) {
		t.Errorf("got %+v after %d questions, connected to %v", f, asked, *connected)
	}
	if f := d.try(t.Context(), nil); f.Reason != ReasonPrivate || len(*connected) != 1 {
		t.Errorf("got %+v, connected to %v", f, *connected)
	}
}

func TestLookup(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, ok)
	for name, lookup := range map[string]func(context.Context, string) ([]netip.Addr, error){
		"no address": found(),
		"no name": func(context.Context, string) ([]netip.Addr, error) {
			return nil, &net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true}
		},
		"zero address": func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{{}}, nil },
	} {
		d, connected := outside(t, "https://example.com/", w, true)
		d.network.lookup = lookup
		want := ReasonName
		if name == "zero address" {
			want = ReasonPrivate
		}
		if f := d.try(t.Context(), nil); f.Reason != want || f.again != (want == ReasonName) || len(*connected) > 0 {
			t.Errorf("%s: got %+v", name, f)
		}
	}
	// An address in the URL needs no question.
	d, connected := outside(t, "https://[2606:4700::1111]/", w, true)
	d.network.lookup = nil
	d.try(t.Context(), nil)
	if !slices.Equal(*connected, []string{"[2606:4700::1111]:443"}) {
		t.Errorf("connected to %v", *connected)
	}
}

// TestNextAddress uses the next address if one does not answer, up to a limit.
func TestNextAddress(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, ok)
	d, connected := outside(t, "https://example.com/", w, true)
	d.network.lookup = found("2606:4700::1111", "::ffff:8.8.8.8")
	good := d.network.connect
	d.network.connect = func(ctx context.Context, to netip.AddrPort) (net.Conn, error) {
		if to.Addr().Is6() {
			return nil, errors.New("no route")
		}
		return good(ctx, to)
	}
	if f := d.try(t.Context(), nil); f.Reason != "" || !slices.Equal(*connected, []string{"8.8.8.8:443"}) {
		t.Errorf("got %+v, connected to %v", f, *connected)
	}
	tries := 0
	d.network.lookup = found(slices.Repeat([]string{"8.8.8.8"}, 100)...)
	d.network.connect = func(context.Context, netip.AddrPort) (net.Conn, error) { tries++; return nil, errors.New("no route") }
	if f := d.try(t.Context(), nil); f.Reason != ReasonConnect || !f.again || tries != mostAddresses {
		t.Errorf("got %+v after %d addresses", f, tries)
	}
}

// TestRedirect proves that no redirect leads to a second call, not even to the
// same host.
func TestRedirect(t *testing.T) {
	other := serve(t, (*httptest.Server).StartTLS, ok)
	for _, code := range []int{301, 302, 303, 307, 308} {
		for _, to := range []string{other.URL, "/other", "http://169.254.169.254/latest/meta-data/"} {
			w := serve(t, (*httptest.Server).StartTLS, func(rw http.ResponseWriter, r *http.Request) { http.Redirect(rw, r, to, code) })
			d, connected := outside(t, "https://example.com/", w, true)
			if f := d.try(t.Context(), []byte("{}")); f.Reason != ReasonRedirect || f.Status != code || f.again {
				t.Errorf("%d to %s: got %+v", code, to, f)
			}
			if w.hits.Load() != 1 || other.hits.Load() != 0 || len(*connected) != 1 {
				t.Errorf("%d to %s: %d and %d calls", code, to, w.hits.Load(), other.hits.Load())
			}
		}
	}
}

func TestCertificate(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, ok)
	for url, trusted := range map[string]bool{"https://example.com/": false, "https://other.example.org/": true} {
		d, _ := outside(t, url, w, trusted)
		if f := d.try(t.Context(), nil); f.Reason != ReasonCertificate || !f.again || w.hits.Load() != 0 {
			t.Errorf("%s: got %+v and %d calls", url, f, w.hits.Load())
		}
	}
}

// TestNoTLS has a server without TLS. The image must not send it the event.
func TestNoTLS(t *testing.T) {
	w := serve(t, (*httptest.Server).Start, ok)
	d, _ := outside(t, "https://example.com/", w, false)
	if f := d.try(t.Context(), nil); f.Reason != ReasonConnect || w.hits.Load() != 0 {
		t.Errorf("got %+v and %d calls", f, w.hits.Load())
	}
}

// TestProxy proves that a variable of the container cannot select a proxy. A
// proxy would connect for us, without the check of the address.
func TestProxy(t *testing.T) {
	d, err := New(Config{URL: "https://example.com/"})
	if err != nil {
		t.Fatal(err)
	}
	tr := d.client.Transport.(*http.Transport)
	if tr.Proxy != nil || d.client.Jar != nil || !tr.DisableKeepAlives || tr.TLSClientConfig.InsecureSkipVerify {
		t.Errorf("the transport is not safe")
	}
}

// TestLargeAnswer does not read an answer without an end.
func TestLargeAnswer(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, func(rw http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := rw.Write(make([]byte, 1<<16)); err != nil {
				return
			}
		}
	})
	d, _ := outside(t, "https://example.com/", w, true)
	begin := time.Now()
	if f := d.try(t.Context(), nil); f.Reason != "" || time.Since(begin) > 5*time.Second {
		t.Errorf("got %+v after %s", f, time.Since(begin))
	}
	header := serve(t, (*httptest.Server).StartTLS, func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("X", strings.Repeat("a", 1<<20))
	})
	d, _ = outside(t, "https://example.com/", header, true)
	if f := d.try(t.Context(), nil); f.Reason != ReasonConnect {
		t.Errorf("got %+v", f)
	}
}

// TestHangs has a network that never answers, at each step of a call.
func TestHangs(t *testing.T) {
	silent := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	for name, change := range map[string]func(*network){
		"lookup": func(n *network) {
			n.lookup = func(ctx context.Context, _ string) ([]netip.Addr, error) { return nil, silent(ctx) }
		},
		"connect": func(n *network) {
			n.connect = func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) { return nil, silent(ctx) }
		},
		"TLS": func(n *network) {
			n.connect = func(context.Context, netip.AddrPort) (net.Conn, error) {
				here, there := net.Pipe()
				go io.Copy(io.Discard, there)
				return here, nil
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				d, err := New(Config{URL: "https://example.com/"})
				if err != nil {
					t.Fatal(err)
				}
				d.network.lookup = found("8.8.8.8")
				change(&d.network)
				begin := time.Now()
				if r := d.try(t.Context(), nil); r.Reason != ReasonSlow || !r.again || time.Since(begin) != tryTimeout {
					t.Errorf("got %+v after %s", r, time.Since(begin))
				}
			})
		})
	}
}
