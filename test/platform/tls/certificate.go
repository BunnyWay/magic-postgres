package tls

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// certificateLife is longer than the longest run with its deployment.
const certificateLife = 3 * time.Hour

// serverName is reserved, so it never exists in DNS and no public authority signs it.
func serverName(run string) string { return "db-" + run + ".test" }

// pair is a certificate for one name, from an authority for only this name. The key of
// the authority exists only in newPair, so nobody can sign a second certificate.
type pair struct{ ca, certificate, key, print string }

func newPair(name string, now time.Time) (p pair, err error) {
	authority, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return p, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return p, err
	}
	from, to := now.Add(-time.Hour), now.Add(certificateLife)
	root := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "magic-postgres test " + name},
		NotBefore: from, NotAfter: to, KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{name}}
	ca, err := x509.CreateCertificate(rand.Reader, root, root, authority.Public(), authority)
	if err != nil {
		return p, err
	}
	if root, err = x509.ParseCertificate(ca); err != nil {
		return p, err
	}
	leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: from, NotAfter: to, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
		root, key.Public(), authority)
	if err != nil {
		return p, err
	}
	private, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return p, err
	}
	return pair{block("CERTIFICATE", ca), block("CERTIFICATE", leaf), block("PRIVATE KEY", private), fingerprint(leaf)}, nil
}

// block has no line break at the end, so the last line in .env has the closing quote.
func block(kind string, der []byte) string {
	return strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})))
}

// fingerprint has the form of openssl and of the image.
func fingerprint(der []byte) string {
	return strings.ReplaceAll(fmt.Sprintf("% X", sha256.Sum256(der)), " ", ":")
}

// The own certificate in files --------------------------------------------------

const (
	ownDir = "/var/lib/postgresql/own-certificate"
	// keysScript makes two keys in the container, and gives only their public parts. So no
	// command and no file of this computer has a key.
	keysScript = "umask 077; mkdir -p " + ownDir + "; cd " + ownDir + `; for n in 1 2; do ` +
		`openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:P-256 -out $n.key 2>/dev/null; ` +
		`p=$(openssl pkey -in $n.key -pubout -outform DER | tail -c 64 | od -An -v -tx1 | tr -d ' \n'); echo "x$n=${p:0:64}"; echo "y$n=${p:64}"; done`
	// logMinutes is the longest wait for a line in the log. The image looks at the files
	// every 10 seconds, and a wrong pair needs two looks.
	logMinutes = 3
)

// chain is what the server must show: its certificate, and the one that signed it.
type chain struct{ text, leaf, middle string }

// newChains has one certificate for each key. An authority between the root and the
// certificate signs them, so a client that knows only the root needs the complete chain.
func newChains(name string, now time.Time, keys []*ecdsa.PublicKey) (root string, chains []chain, err error) {
	from, to := now.Add(-time.Hour), now.Add(certificateLife)
	authority := func(depth int) *x509.Certificate {
		return &x509.Certificate{Subject: pkix.Name{CommonName: fmt.Sprintf("magic-postgres test authority %d %s", depth, name)},
			NotBefore: from, NotAfter: to, KeyUsage: x509.KeyUsageCertSign, IsCA: true, BasicConstraintsValid: true,
			MaxPathLen: depth, MaxPathLenZero: true, PermittedDNSDomainsCritical: true, PermittedDNSDomains: []string{name}}
	}
	var signers [2]*ecdsa.PrivateKey
	for i := range signers {
		if signers[i], err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader); err != nil {
			return "", nil, err
		}
	}
	top, between := authority(1), authority(0)
	first, err := x509.CreateCertificate(rand.Reader, top, top, signers[0].Public(), signers[0])
	if err != nil {
		return "", nil, err
	}
	middle, err := x509.CreateCertificate(rand.Reader, between, top, signers[1].Public(), signers[0])
	if err != nil {
		return "", nil, err
	}
	if between, err = x509.ParseCertificate(middle); err != nil {
		return "", nil, err
	}
	for _, key := range keys {
		leaf, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
			NotBefore: from, NotAfter: to, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}},
			between, key, signers[1])
		if err != nil {
			return "", nil, err
		}
		chains = append(chains, chain{block("CERTIFICATE", leaf) + "\n" + block("CERTIFICATE", middle) + "\n", fingerprint(leaf), fingerprint(middle)})
	}
	return block("CERTIFICATE", first), chains, nil
}

// own is the state of the steps with the files. The third certificate has the first key,
// and goes into use with the second one, so it is wrong.
type own struct {
	root   string
	chains []chain
	// held is a connection from before the change, and before is what the server said then.
	held   connection
	before session
}

// inPod runs a script of these steps until it gives the wanted values. A second start of
// each script does no harm.
func (d *Driver) inPod(ctx context.Context, what, script string, check func(map[string]string) bool) (got map[string]string, err error) {
	d.planned = [][]string{d.execArgs(script)}
	defer func() { d.planned = nil }()
	err = d.until(ctx, d.Time.Ready, what, func() (err error) {
		if got, err = d.facts(ctx, script); err == nil && !check(got) {
			err = platform.Plain("the container did not confirm this: " + what)
		}
		return err
	})
	return got, err
}

// prepare writes all keys and certificates to the volume. Nothing uses them yet.
func (o *own) prepare(ctx context.Context, d *Driver) error {
	var keys []*ecdsa.PublicKey
	if _, err := d.inPod(ctx, "keys on the volume", keysScript, func(got map[string]string) bool {
		keys = nil
		for _, n := range []string{"1", "2"} {
			point, err := hex.DecodeString("04" + got["x"+n] + got["y"+n])
			if err != nil {
				return false
			}
			key, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), point)
			if err != nil {
				return false
			}
			keys = append(keys, key)
		}
		return true
	}); err != nil {
		return err
	}
	var err error
	if o.root, o.chains, err = newChains(d.state.Name, time.Now(), append(keys, keys[0])); err != nil {
		return err
	}
	// The cleanup must know each certificate that the server can show.
	d.state.Shown = []string{d.state.Print}
	for _, c := range o.chains {
		d.state.Shown = append(d.state.Shown, c.leaf)
	}
	if err := d.saveState(); err != nil {
		return err
	}
	for i, c := range o.chains {
		script := fmt.Sprintf("cd %s; echo %s | base64 -d >%d.pem; echo written=%d", ownDir, base64.StdEncoding.EncodeToString([]byte(c.text)), i+1, i+1)
		if _, err := d.inPod(ctx, "certificate on the volume", script, func(got map[string]string) bool { return got["written"] == fmt.Sprint(i+1) }); err != nil {
			return err
		}
	}
	return o.put(ctx, d, 1, 1)
}

// put replaces both files that the image reads.
func (o *own) put(ctx context.Context, d *Driver, certificate, key int) error {
	_, err := d.inPod(ctx, "new files", fmt.Sprintf("umask 077; cd %s; cp %d.key new; mv new key.pem; cp %d.pem new; mv new certificate.pem; echo put=%d",
		ownDir, key, certificate, certificate), func(got map[string]string) bool { return got["put"] == fmt.Sprint(certificate) })
	return err
}

// shows wants that a client outside gets exactly this chain. Only old can still be there.
// Each other certificate is final.
func (d *Driver) shows(ctx context.Context, c chain, old string) error {
	return d.until(ctx, d.Time.Ready, "complete chain", func() error {
		o, _, shown, _ := d.sight(ctx)
		if len(shown) == 0 {
			return platform.Plain("the last answer of the address: " + string(o))
		}
		var prints []string
		for _, x := range shown {
			prints = append(prints, fingerprint(x.Raw))
		}
		switch {
		case prints[0] == old:
			return platform.Plain("the server still shows the certificate from before")
		case prints[0] != c.leaf:
			return stop("the server does not show the expected certificate")
		case !slices.Equal(prints, []string{c.leaf, c.middle}):
			return stop(fmt.Sprintf("the chain is not complete: the server shows %d certificates, and not exactly the 2 of the file", len(prints)))
		}
		return nil
	})
}

// trust makes this certificate the only one that a client accepts from now on.
func (o *own) trust(d *Driver, c chain) error {
	d.state.CA, d.state.Print = o.root, c.leaf
	return errors.Join(d.saveState(), d.connectTo(d.state.Endpoint.Address))
}

// use changes the settings from the certificate itself to the files.
func (o *own) use(ctx context.Context, d *Driver, password, system string) (map[string]string, error) {
	old := d.state.Print
	if err := d.set(ctx, "TLS_CERTIFICATE=", "TLS_KEY=", "TLS_CERTIFICATE_FILE="+ownDir+"/certificate.pem", "TLS_KEY_FILE="+ownDir+"/key.pem"); err != nil {
		return nil, err
	}
	if err := o.trust(d, o.chains[0]); err != nil {
		return nil, err
	}
	if err := d.until(ctx, d.Time.Ready, "start with the files", func() error {
		if err := d.live(ctx, true); err != nil {
			return err
		}
		id, err := d.canary(ctx)
		if err == nil && id != system {
			err = stop("this is a different database")
		}
		return err
	}); err != nil {
		return nil, err
	}
	if err := d.shows(ctx, o.chains[0], old); err != nil {
		return nil, err
	}
	facts, err := d.enter(ctx, password, system)
	facts["certificates_shown"], facts["fingerprint"] = "2", o.chains[0].leaf
	return facts, err
}

// change replaces the files with a good pair. The connection from before stays open.
func (o *own) change(ctx context.Context, d *Driver, password, system string) (map[string]string, error) {
	if err := d.until(ctx, d.Time.Ready, "connection before the change", func() (err error) {
		o.held, o.before, _, _, err = d.peer.open(ctx, d.Dial, password)
		return err
	}); err != nil {
		return nil, err
	}
	if err := o.put(ctx, d, 2, 2); err != nil {
		return nil, err
	}
	next := o.chains[1]
	if err := d.logged(ctx, [][2]string{{"MP608", "[magic] INFO MP608:"}, {"fingerprint", next.leaf}}); err != nil {
		return nil, err
	}
	// The message comes only after Postgres gave the new certificate to a client.
	if err := errors.Join(d.shows(ctx, next, ""), o.trust(d, next)); err != nil {
		return nil, err
	}
	return o.still(ctx, d, password, system)
}

// refuse replaces the files with a certificate and a key that do not belong together.
func (o *own) refuse(ctx context.Context, d *Driver, password, system string) (map[string]string, error) {
	if err := o.put(ctx, d, 3, 2); err != nil {
		return nil, err
	}
	if err := d.logged(ctx, [][2]string{{"MP607", "[magic] WARNING MP607:"}, {"reason", "[magic] - The reason: the private key does not belong to the first certificate"}}); err != nil {
		return nil, err
	}
	if err := d.shows(ctx, o.chains[1], ""); err != nil {
		return nil, err
	}
	return o.still(ctx, d, password, system)
}

// still wants a new login, the connection from before the change, and the same start of
// Postgres in both.
func (o *own) still(ctx context.Context, d *Driver, password, system string) (map[string]string, error) {
	facts, err := d.enter(ctx, password, system)
	if err != nil {
		return nil, err
	}
	now, err := ask(ctx, o.held)
	if err != nil {
		return nil, stop("the connection from before the change ended")
	}
	if o.before.started == "" || now.started != o.before.started || facts["postgres_start"] != o.before.started {
		return nil, stop("Postgres started again")
	}
	facts["fingerprint"], facts["connection_from_before"] = d.state.Print, "continues"
	return facts, nil
}

func (o *own) close() {
	if o.held != nil {
		ctx, cancel := context.WithTimeout(context.Background(), connectTime)
		defer cancel()
		o.held.Close(ctx)
	}
}

// logged waits for all lines. Each one has a word for the search, and its text.
func (d *Driver) logged(ctx context.Context, lines [][2]string) error {
	return d.until(ctx, min(d.Time.Ready, logMinutes*time.Minute), "line in the log", func() error {
		for _, line := range lines {
			if found, err := d.said(ctx, line[0], line[1]); err != nil || len(found) == 0 {
				return errors.Join(err, platform.Plain("the log does not have: "+line[1]))
			}
		}
		return nil
	})
}
