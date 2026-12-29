// Package witness is all that the second computer of a TLS test needs. This computer builds it
// from the source, and the source arrives in small parts. So keep the imports few: start.sh
// sends only this package, its command, and the package tlsconfig.
package witness

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

// The second computer accepts only these public ports.
const (
	Port       = 5432
	MappedPort = 6432
)

const maxRequest = 4 << 20

// RunName is the form of the name of a run.
var RunName = regexp.MustCompile(`^[0-9a-f]{8}\z`)

// ServerName is reserved, so it never exists in DNS and no public authority signs it.
func ServerName(run string) string { return "db-" + run + ".test" }

// Fingerprint has the form of openssl and of the image.
func Fingerprint(der []byte) string {
	return strings.ReplaceAll(fmt.Sprintf("% X", sha256.Sum256(der)), " ", ":")
}

// PublicIPv4 uses the rules of the product for an address on the internet.
func PublicIPv4(a netip.Addr) bool {
	names, err := tlsconfig.NewNames("", []netip.Addr{a})
	return err == nil && a.Is4() && names.Provable(true) == nil
}

// Request is the file for the second computer. It has no readable password and no key, and it
// does not have the address of the first computer.
type Request struct {
	Run     string    `json:"run"`
	Nonce   string    `json:"nonce"`
	Address string    `json:"address"`
	Name    string    `json:"server_name"`
	CA      string    `json:"ca"`
	Print   string    `json:"fingerprint"`
	Ends    time.Time `json:"ends_at"`
	// Sealed is the password, only for the default access, and only for the second computer.
	Sealed string `json:"sealed_password,omitzero"`
}

// Answer is the file from the second computer. It has no IP address.
type Answer struct {
	Run   string    `json:"run"`
	Nonce string    `json:"nonce"`
	Print string    `json:"fingerprint"`
	At    time.Time `json:"at"`
	// Encrypted and Plain are the outcomes with and without TLS.
	Encrypted Outcome `json:"with_tls"`
	Plain     Outcome `json:"without_tls"`
	// Seen tells if the server saw a public address for this computer.
	Seen string `json:"address_seen_by_server"`
	// Login is the outcome with the password, and Client is Mark for the address that the
	// server saw then.
	Login  Outcome `json:"login,omitzero"`
	Client string  `json:"client,omitzero"`
}

// Mark lets the first computer compare an address with its own, without the address in a file.
func (r Request) Mark(client string) string { return Fingerprint([]byte(r.Nonce + " " + client)) }

// The values of Seen.
const (
	SeenPublic = "public"
	SeenOther  = "not-public"
	seenNone   = "unknown"
)

// Try is the work of the second computer. Without a password, it
// never starts a login.
func Try(ctx context.Context, dial Dial, r Request, password string) (Answer, error) {
	a := Answer{Run: r.Run, Nonce: r.Nonce, Print: r.Print, Seen: seenNone}
	to, err := netip.ParseAddrPort(r.Address)
	mapped := to.Port() == MappedPort && password == "" && r.Name == ServerName(r.Run)
	if err != nil || !PublicIPv4(to.Addr()) || to.Port() != Port && !mapped || !RunName.MatchString(r.Run) ||
		r.Name != ServerName(r.Run) && r.Name != to.Addr().String() {
		return a, errors.New("the request does not have the known form")
	}
	if !time.Now().Before(r.Ends) {
		return a, errors.New("the request is too old")
	}
	p, err := NewPeer(r.Address, r.Name, r.Print, r.CA)
	if err != nil {
		return a, err
	}
	var seen netip.Addr
	a.Encrypted, seen, _ = p.Knock(ctx, dial, true)
	a.Plain, _, _ = p.Knock(ctx, dial, false)
	if password != "" {
		if a.Login, seen = p.login(ctx, dial, password); a.Login == LoggedIn {
			a.Client = r.Mark(seen.String())
		}
	}
	if seen.IsValid() {
		if a.Seen = SeenOther; PublicIPv4(seen) {
			a.Seen = SeenPublic
		}
	}
	a.At = time.Now().UTC()
	return a, nil
}

// Load reads the file of a run on the second computer.
func Load(path string) (r Request, err error) {
	// A pipe could block without an end.
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() || info.Size() > maxRequest {
		return Request{}, errors.New("the request is not a file, or is too large")
	}
	text, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(text, &r, json.RejectUnknownMembers(true)) != nil {
		return Request{}, errors.New("the request is not readable, or does not have the known form")
	}
	return r, nil
}

// Save writes the answer into a new file.
func (a Answer) Save(path string) error {
	text, err := json.Marshal(a)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return errors.New("the file for the answer already exists, or nobody can write it")
	}
	_, err = f.Write(text)
	return errors.Join(err, f.Close())
}
