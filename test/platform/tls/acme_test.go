package tls

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"os"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
)

// issue returns a self-signed certificate for the address, or one of an authority.
func issue(t *testing.T, signed bool) (root, certificate, key string) {
	t.Helper()
	make := func(c, parent *x509.Certificate, signer *ecdsa.PrivateKey) ([]byte, *ecdsa.PrivateKey) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		if signer == nil {
			parent, signer = c, k
		}
		der, err := x509.CreateCertificate(rand.Reader, c, parent, k.Public(), signer)
		if err != nil {
			t.Fatal(err)
		}
		return der, k
	}
	name := func(n int64, c x509.Certificate) *x509.Certificate {
		c.SerialNumber, c.Subject = big.NewInt(n), pkix.Name{CommonName: "SIMULATED"}
		c.NotBefore, c.NotAfter = time.Now().Add(-time.Hour), time.Now().Add(159*time.Hour)
		return &c
	}
	leaf := name(2, x509.Certificate{IPAddresses: []net.IP{net.ParseIP(public).To4()}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	parent := name(1, x509.Certificate{IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign})
	authority, signer := make(parent, nil, nil)
	if !signed {
		signer = nil
	}
	der, k := make(leaf, parent, signer)
	private, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return block("CERTIFICATE", authority), block("CERTIFICATE", der), block("PRIVATE KEY", private)
}

// acmeFake adds the settings of the authority, port 80, and a restart to fake.
type acmeFake struct {
	*fake
	t *testing.T
	// looks from outside since the settings.
	pushed  bool
	looks   int
	starts  int
	asked   string
	env     string
	listens string
	issued  [2]string
}

func (f *acmeFake) app() *fakeApp { return f.apps[len(f.apps)-1] }

func (f *acmeFake) use(certificate, key string) {
	f.app().secrets["SECRET_TLS_CERTIFICATE"], f.app().secrets["SECRET_TLS_KEY"] = certificate, key
}

func (f *acmeFake) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	call := strings.Join(args, " ")
	reply := func(s string) (host.Reply, error) {
		f.calls = append(f.calls, call)
		return host.Reply{Out: []byte(s)}, nil
	}
	is := func(words string) bool { return strings.HasPrefix(call, words) }
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case is("apps endpoints list"):
		list := []object{}
		for _, id := range f.app().endpoints {
			e := f.endpoint(id)
			if e["ports"] = "5432\u21925432, 80\u219280"; f.fault == "other address" && f.pushed {
				e["host"] = second + ":5432"
			}
			list = append(list, e)
		}
		out, _ := text(list)
		return reply(out)
	case is("apps env push"):
		file, _ := os.ReadFile(args[3])
		f.env, f.pushed, f.asked = string(file), true, "1.0"
		f.app().pod++
		f.starts++
		_, certificate, key := issue(f.t, false)
		f.use(certificate, key)
		if f.fault != "closed before" {
			f.app().allow = first
		}
		return reply(hunter)
	case is("apps restart"):
		f.app().pod++
		f.starts++
		if f.fault == "new request" {
			f.asked += "1"
		}
		return reply(hunter)
	case is("apps console"):
		script, out := args[len(args)-1], ""
		if m := regexp.MustCompile(`GET /([0-9a-f]+) .*\\r\\n\\r\\n([0-9a-f]+)\\n`).FindStringSubmatch(script); m != nil {
			f.listens = m[2]
			if f.fault == "port 80 of a different app" {
				f.listens = "different"
			}
			f.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			f.mu.Lock()
			f.listens, out = "", "served=3\n"
		} else if _, n, ok := strings.Cut(script, "echo written="); ok {
			out = "written=" + n[:1] + "\n"
		} else {
			out = "system_id=" + system + "\nfingerprint=" + f.app().print() + "\nstarted=" + strings.Repeat("1", f.starts+1) + "\nport80=closed\nasked="
			if f.asked == "" {
				out += "never\n"
			} else {
				out += f.asked + "\n"
				for k, v := range rules(first) {
					out += k + "=" + v + "\n"
				}
			}
		}
		return reply(begin + "\n" + out + "@tls exit=0\n")
	}
	f.mu.Unlock()
	defer f.mu.Lock()
	return f.fake.Run(ctx, dir, args)
}

func (f *acmeFake) dial(ctx context.Context, network, address string) (net.Conn, error) {
	f.mu.Lock()
	if address == public+":80" {
		defer f.mu.Unlock()
		if f.listens == "" {
			return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		}
		client, server := net.Pipe()
		go func(text string) {
			server.Read(make([]byte, 100))
			server.Write([]byte("HTTP/1.0 200 OK\r\n\r\n" + text))
			server.Close()
		}(f.listens)
		return client, nil
	}
	if !f.pushed {
		f.mu.Unlock()
		return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
	}
	if f.looks++; f.looks == 7 && f.fault != "no certificate" {
		f.use(f.issued[0], f.issued[1])
		f.app().allow = first
	}
	f.mu.Unlock()
	return f.fake.dial(first)(ctx, network, address)
}

// TestACME breaks one fact at a time. In each case, nothing stays.
func TestACME(t *testing.T) {
	for fault, want := range map[string]string{
		"":                           "",
		"other address":              "different ID or address",
		"port 80 of a different app": "did not see",
		"closed before":              "no look saw the access",
		"no certificate":             "no certificate of the authority",
		"new request":                "a new request",
	} {
		t.Run(fault, func(t *testing.T) {
			f := &acmeFake{fake: newFake(), t: t}
			f.fault = fault
			d := driver(f.fake)
			d.CLI, d.Dial, d.ACME = f, f.dial, true
			d.Time.Poll = 20 * time.Millisecond
			// The certificate exists only later, but its authority must be known.
			authority, certificate, key := issue(t, true)
			d.roots, f.issued = []byte(authority), [2]string{certificate, key}
			s, err := d.Run(t.Context(), root(t), spec(t))
			if fault == "" && (err != nil || s.Result != Pass || len(s.Passed) != 8) || fault != "" && (err == nil || !strings.Contains(err.Error(), want) || s.Result != Fail) {
				t.Fatalf("%+v %v", s, err)
			}
			if s.Cleanup != "complete" || s.Endpoint != endRemoved {
				t.Errorf("cleanup %q, endpoint %q", s.Cleanup, s.Endpoint)
			}
			if f.pushed && (!strings.Contains(f.env, "ACME_DIRECTORY=https://acme-staging-v02.") || !strings.Contains(f.env, "ACME_PUBLIC_IPS="+public+"\n")) {
				t.Error("the settings are wrong")
			}
			if fault == "port 80 of a different app" && f.pushed {
				t.Error("the run asked the authority without a proof of port 80")
			}
			clean(t, f.fake, d)
		})
	}
}
