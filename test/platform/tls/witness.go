package tls

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Request is the file for the second computer. It has no password and no key, and it
// does not have the address of the first computer.
type Request struct {
	Run     string    `json:"run"`
	Nonce   string    `json:"nonce"`
	Address string    `json:"address"`
	Name    string    `json:"server_name"`
	CA      string    `json:"ca"`
	Print   string    `json:"fingerprint"`
	Ends    time.Time `json:"ends_at"`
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
}

const (
	seenPublic = "public"
	seenOther  = "not-public"
	seenNone   = "unknown"
	// clockError is the largest difference between the clocks of the two computers.
	clockError = 5 * time.Minute
)

// Witness is the work of the second computer. It never sends a password.
func Witness(ctx context.Context, dial Dial, r Request) (Answer, error) {
	a := Answer{Run: r.Run, Nonce: r.Nonce, Print: r.Print, Seen: seenNone}
	to, err := netip.ParseAddrPort(r.Address)
	if err != nil || !publicIPv4(to.Addr()) || to.Port() != port || !runName.MatchString(r.Run) || r.Name != serverName(r.Run) {
		return a, platform.Plain("the request does not have the known form")
	}
	if !time.Now().Before(r.Ends) {
		return a, platform.Plain("the request is too old")
	}
	p, err := newPeer(r.Address, r.Name, r.Print, r.CA)
	if err != nil {
		return a, err
	}
	var seen netip.Addr
	a.Encrypted, seen, _ = p.knock(ctx, dial, true)
	a.Plain, _, _ = p.knock(ctx, dial, false)
	if seen.IsValid() {
		if a.Seen = seenOther; publicIPv4(seen) {
			a.Seen = seenPublic
		}
	}
	a.At = time.Now().UTC()
	return a, nil
}

// LoadRequest reads the file of a run on the second computer.
func LoadRequest(path string) (r Request, err error) {
	text, err := readFile(path)
	if err != nil || json.Unmarshal(text, &r, json.RejectUnknownMembers(true)) != nil {
		return Request{}, platform.Plain("the request is not readable, or does not have the known form")
	}
	return r, nil
}

// Save writes the answer into a new file.
func (a Answer) Save(path string) error {
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		return platform.Plain("the file for the answer already exists")
	}
	return save(path, a)
}

// judge accepts only a refusal by the list, from the exact server of this run, for a
// computer with a public address. All else is no proof, or an open door.
func (a Answer) judge(r Request, asked, now time.Time) error {
	if a.Run != r.Run || a.Nonce != r.Nonce || a.Print != r.Print || a.At.Before(asked.Add(-clockError)) || a.At.After(now.Add(clockError)) {
		return platform.Plain("the answer is not for this request")
	}
	if a.Encrypted == AsksPassword || a.Plain == AsksPassword {
		return stop("THE DOOR IS OPEN for the second computer, or it has the address of the first one")
	}
	if a.Encrypted != Denied || a.Plain != NeedsTLS || a.Seen != seenPublic {
		return platform.Plain("the second computer has no proof of a refusal by the list")
	}
	return nil
}

// witness waits for the answer. The first result is true only with a proof. No answer
// is no error, but the result of the run is then only "partial".
func (d *Driver) witness(ctx context.Context) (bool, error) {
	if d.spec.Witness == 0 {
		d.missing("a second computer with a different public IPv4 address (witness_minutes)")
		return false, nil
	}
	asked := time.Now().UTC()
	limit := time.Duration(d.spec.Witness) * d.minute()
	r := Request{Run: d.book.Run, Nonce: randomHex(16), Address: d.peer.address, Name: d.peer.name, Print: d.peer.print, CA: d.state.CA, Ends: asked.Add(limit)}
	file, answer := filepath.Join(d.dir, witnessDir, "request.json"), filepath.Join(d.dir, witnessDir, "answer.json")
	if err := save(file, r); err != nil {
		return false, err
	}
	d.Log(fmt.Sprintf("# WAITING until %s for the second computer:\n#   1. Copy %s to it.\n#   2. There: tls witness -request request.json -out answer.json\n#   3. Copy the answer to %s",
		r.Ends.Format(time.RFC3339), file, answer))
	var a Answer
	for {
		text, err := readFile(answer)
		// A copy can be incomplete for a moment.
		if err == nil && json.Unmarshal(text, &a, json.RejectUnknownMembers(true)) == nil {
			break
		}
		if !time.Now().Before(r.Ends) {
			d.missing("an answer of the second computer before the end of the wait")
			return false, nil
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(d.Time.Poll):
		}
	}
	if err := a.judge(r, asked, time.Now()); err != nil {
		if isFatal(err) {
			return false, err
		}
		d.missing(err.Error())
		return false, nil
	}
	return true, nil
}
