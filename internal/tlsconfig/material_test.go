package tlsconfig

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	a := newAuthority(t)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecKey := newKey(t).(*ecdsa.PrivateKey)
	ecDER, err := x509.MarshalECPrivateKey(ecKey)
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ certificate, key []byte }{
		"RSA, PKCS 8": {a.sign(rsaKey.Public(), leaf("db.example.com")), keyPEM(t, rsaKey)},
		"RSA, PKCS 1": {a.sign(rsaKey.Public(), leaf("db.example.com")), blocks("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(rsaKey))},
		"EC with its parameters": {a.sign(ecKey.Public(), leaf("db.example.com")),
			append(blocks("EC PARAMETERS", []byte{6, 8, 42, 134, 72, 206, 61, 3, 1, 7}), blocks("EC PRIVATE KEY", ecDER)...)},
		"Ed25519":           {a.sign(edKey.Public(), leaf("db.example.com")), keyPEM(t, edKey)},
		"text around it":    {append([]byte("Subject: db\r\n"), a.sign(ecKey.Public(), leaf("db.example.com"))...), keyPEM(t, ecKey)},
		"Windows new lines": {bytes.ReplaceAll(a.sign(ecKey.Public(), leaf("db.example.com")), []byte("\n"), []byte("\r\n")), keyPEM(t, ecKey)},
	} {
		m, err := Parse(c.certificate, c.key, now)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		again, err := decode(m.encode(), now)
		if err != nil || again.Fingerprint() != m.Fingerprint() || !bytes.Equal(again.encode(), m.encode()) {
			t.Errorf("%s: the file has a different content: %v", name, err)
		}
		if got := bytes.Count(m.Certificate(), []byte("BEGIN CERTIFICATE")); got != 2 || bytes.Contains(m.Certificate(), []byte("PRIVATE")) {
			t.Errorf("%s: the public part has %d certificates", name, got)
		}
	}
}

func TestParseRefuses(t *testing.T) {
	a := newAuthority(t)
	key := newKey(t)
	good, goodKey := a.sign(key.Public(), leaf("db.example.com")), keyPEM(t, key)
	with := func(change func(*x509.Certificate)) []byte {
		c := leaf("db.example.com")
		change(c)
		return a.sign(key.Public(), c)
	}
	small, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	curve, err := ecdsa.GenerateKey(elliptic.P224(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	first, second := pem.Decode(good)
	for name, c := range map[string]struct {
		certificate, key []byte
		want             Reason
	}{
		"nothing":              {nil, nil, ReasonNotPEM},
		"text":                 {[]byte("hello"), goodKey, ReasonNotPEM},
		"no key":               {good, nil, ReasonNotPEM},
		"key is a certificate": {good, good, ReasonNotPEM},
		"cut certificate":      {good[:len(good)/3], goodKey, ReasonNotPEM},
		"cut second one":       {good[:len(good)-60], goodKey, ReasonNotPEM},
		"cut key":              {good, goodKey[:len(goodKey)-30], ReasonNotPEM},
		"wrong certificate":    {blocks("CERTIFICATE", []byte("hello")), goodKey, ReasonNotPEM},
		"wrong second one":     {append(slices.Clone(good), blocks("CERTIFICATE", []byte("hello"))...), goodKey, ReasonNotPEM},
		"wrong key":            {good, blocks("PRIVATE KEY", []byte("hello")), ReasonNotPEM},
		"two keys":             {good, append(slices.Clone(goodKey), goodKey...), ReasonNotPEM},
		"request":              {blocks("CERTIFICATE REQUEST", first.Bytes), goodKey, ReasonNotPEM},
		"key inside":           {append(slices.Clone(good), goodKey...), goodKey, ReasonKeyInside},
		"passphrase":           {good, blocks("ENCRYPTED PRIVATE KEY", []byte("x")), ReasonKeyLocked},
		"old passphrase": {good, pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: []byte("x"),
			Headers: map[string]string{"Proc-Type": "4,ENCRYPTED", "DEK-Info": "AES-256-CBC,00"}}), ReasonKeyLocked},
		"other key":        {good, keyPEM(t, newKey(t)), ReasonMismatch},
		"wrong order":      {append(slices.Clone(second), pem.EncodeToMemory(first)...), goodKey, ReasonMismatch},
		"small key":        {a.sign(small.Public(), leaf("db.example.com")), keyPEM(t, small), ReasonWeak},
		"small curve":      {a.sign(curve.Public(), leaf("db.example.com")), keyPEM(t, curve), ReasonWeak},
		"small authority":  {append(slices.Clone(good), weakAuthority(t, small)...), goodKey, ReasonWeak},
		"for clients only": {with(func(c *x509.Certificate) { c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth} }), goodKey, ReasonNotServer},
		"for authorities":  {with(func(c *x509.Certificate) { c.KeyUsage = x509.KeyUsageCertSign }), goodKey, ReasonNotServer},
		"expired":          {with(func(c *x509.Certificate) { c.NotAfter = now.Add(-time.Second) }), goodKey, ReasonExpired},
		"not yet":          {with(func(c *x509.Certificate) { c.NotBefore = now.Add(time.Second) }), goodKey, ReasonNotYetValid},
	} {
		m, err := Parse(c.certificate, c.key, now)
		if reason(err) != c.want || m != nil {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

func weakAuthority(t *testing.T, key *rsa.PrivateKey) []byte {
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now, NotAfter: now.Add(day), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, c, c, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	return blocks("CERTIFICATE", der)
}

// TestKeyIsNotPrinted shows that no usual way to print a value has the key.
func TestKeyIsNotPrinted(t *testing.T) {
	m, err := newSelfSigned(mustNames(t, ""), now)
	if err != nil {
		t.Fatal(err)
	}
	secret := m.key.(*ecdsa.PrivateKey)
	d, err := secret.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	number := new(big.Int).SetBytes(d)
	var out bytes.Buffer
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		fmt.Fprintf(&out, verb+"\n"+verb+"\n"+verb+"\n", m, *m, struct {
			Shown  *Material
			hidden *Material
		}{m, m})
	}
	slog.New(slog.NewTextHandler(&out, nil)).Info("x", "m", m, "value", *m)
	slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "m", m, "value", *m)
	if err := json.NewEncoder(&out).Encode(m); err != nil {
		t.Fatal(err)
	}
	for _, form := range []string{number.String(), number.Text(16), "PRIVATE", fmt.Sprint(d)} {
		if strings.Contains(strings.ToLower(out.String()), strings.ToLower(form)) {
			t.Errorf("the output has the key")
		}
	}
	if !strings.Contains(out.String(), m.Fingerprint()) {
		t.Error("the output does not name the certificate")
	}
}

func TestSelfSigned(t *testing.T) {
	names := mustNames(t, "db.example.com", "9.9.9.9", "2606:4700::1")
	m, err := newSelfSigned(names, now)
	if err != nil {
		t.Fatal(err)
	}
	c := m.chain[0]
	if got := strings.Join(c.DNSNames, " "); got != "db.example.com localhost" {
		t.Errorf("the domains are %q", got)
	}
	if got := fmt.Sprint(c.IPAddresses); got != "[9.9.9.9 2606:4700::1 127.0.0.1 ::1]" {
		t.Errorf("the addresses are %s", got)
	}
	// A client trusts it for this server, and not for other certificates.
	if c.IsCA || c.KeyUsage != x509.KeyUsageDigitalSignature || !slices.Equal(c.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
		t.Error("the certificate permits more than a server")
	}
	if !c.NotBefore.Before(now) || c.NotAfter.Sub(now) != selfSignedLife {
		t.Errorf("it is valid from %v to %v", c.NotBefore, c.NotAfter)
	}
	if m.Trust(x509.NewCertPool(), now) != TrustPinned {
		t.Error("only a copy of the certificate gives trust")
	}
	other, err := newSelfSigned(names, now)
	if err != nil {
		t.Fatal(err)
	}
	if other.Fingerprint() == m.Fingerprint() || other.chain[0].SerialNumber.Cmp(c.SerialNumber) == 0 || m.sameKey(other) {
		t.Error("two certificates must have different keys and numbers")
	}
}

func TestTrust(t *testing.T) {
	a := newAuthority(t)
	key := newKey(t)
	m, err := Parse(a.sign(key.Public(), leaf("db.example.com")), keyPEM(t, key), now)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Trust(a.roots(), now); got != TrustPublic {
		t.Errorf("known authority: %v", got)
	}
	if got := m.Trust(x509.NewCertPool(), now); got != TrustPrivate {
		t.Errorf("unknown authority: %v", got)
	}
}

// TestInstructions shows the steps for the client, and that they never promise
// a check that does not happen.
func TestInstructions(t *testing.T) {
	a := newAuthority(t)
	key := newKey(t)
	signed, err := Parse(a.sign(key.Public(), leaf("db.example.com")), keyPEM(t, key), now)
	if err != nil {
		t.Fatal(err)
	}
	own, err := newSelfSigned(mustNames(t, "db.example.com"), now)
	if err != nil {
		t.Fatal(err)
	}
	nameless, err := newSelfSigned(mustNames(t, ""), now)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		m         *Material
		trust     Trust
		has, lack []string
	}{
		{own, TrustPinned, []string{"sslrootcert=server.crt", "verify-full", "does not check", own.Fingerprint(), string(own.Certificate())}, []string{"system"}},
		{nameless, TrustPinned, []string{"sslrootcert=server.crt", "verify-ca"}, []string{"verify-full"}},
		{signed, TrustPublic, []string{"sslrootcert=system", "verify-full"}, []string{"server.crt", "BEGIN"}},
		{signed, TrustPrivate, []string{"your authority", "verify-full"}, []string{"system", "BEGIN"}},
	} {
		text := strings.Join(c.m.Instructions(c.trust), "\n") + "\n"
		for _, want := range c.has {
			if !strings.Contains(text, want) {
				t.Errorf("%v: no %q in\n%s", c.trust, want, text)
			}
		}
		for _, wrong := range append(c.lack, "PRIVATE") {
			if strings.Contains(text, wrong) {
				t.Errorf("%v: %q in\n%s", c.trust, wrong, text)
			}
		}
	}
}

// shake connects a client to a server with this certificate, inside the test.
func shake(t *testing.T, m *Material, client *tls.Config) error {
	t.Helper()
	pair, err := tls.X509KeyPair(m.encode(), m.encode())
	if err != nil {
		t.Fatal(err)
	}
	client.Time = func() time.Time { return now }
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// A pipe has no buffer. There, a refusal of the client waits for the timeout.
	l, err := net.Listen("unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		theirs, err := l.Accept()
		if err != nil {
			return
		}
		defer theirs.Close()
		_ = tls.Server(theirs, &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}).HandshakeContext(ctx)
	}()
	ours, err := net.Dial("unix", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer ours.Close()
	return tls.Client(ours, client).HandshakeContext(ctx)
}

// TestHandshake follows the instructions with a real client.
func TestHandshake(t *testing.T) {
	m, err := newSelfSigned(mustNames(t, "db.example.com", "9.9.9.9", "2606:4700::1"), now)
	if err != nil {
		t.Fatal(err)
	}
	copied := x509.NewCertPool()
	if !copied.AppendCertsFromPEM(m.Certificate()) {
		t.Fatal("the client cannot read the copy")
	}
	for _, host := range []string{"db.example.com", "9.9.9.9", "2606:4700::1", "localhost", "127.0.0.1"} {
		if err := shake(t, m, &tls.Config{RootCAs: copied, ServerName: host}); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
	if err := shake(t, m, &tls.Config{RootCAs: copied, ServerName: "other.example.com"}); err == nil {
		t.Error("the client accepts a different name")
	}
	if err := shake(t, m, &tls.Config{RootCAs: x509.NewCertPool(), ServerName: "db.example.com"}); err == nil {
		t.Error("a client without the copy accepts the certificate")
	}
	replaced, err := newSelfSigned(mustNames(t, "db.example.com"), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := shake(t, replaced, &tls.Config{RootCAs: copied, ServerName: "db.example.com"}); err == nil {
		t.Error("the client accepts a different certificate with the same names")
	}
}
