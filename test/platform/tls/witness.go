package tls

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"path/filepath"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// clockError is the largest difference between the clocks of the two computers.
const clockError = 5 * time.Minute

// judge accepts only a refusal by the list, from the exact server of this run, for a
// computer with a public address. All else is no proof, or an open door.
func judge(a witness.Answer, r witness.Request, asked, now time.Time) error {
	if a.Run != r.Run || a.Nonce != r.Nonce || a.Print != r.Print || a.At.Before(asked.Add(-clockError)) || a.At.After(now.Add(clockError)) {
		return platform.Plain("the answer is not for this request")
	}
	if a.Encrypted == AsksPassword || a.Plain == AsksPassword {
		return stop("THE DOOR IS OPEN for the second computer, or it has the address of the first one")
	}
	if a.Encrypted != Denied || a.Plain != NeedsTLS || a.Seen != witness.SeenPublic {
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
	r := witness.Request{Run: d.book.Run, Nonce: randomHex(16), Address: d.peer.Address, Name: d.peer.Name, Print: d.peer.Print, CA: d.state.CA, Ends: asked.Add(limit)}
	file, answer := filepath.Join(d.dir, witnessDir, "request.json"), filepath.Join(d.dir, witnessDir, "answer.json")
	if err := save(file, r); err != nil {
		return false, err
	}
	d.Log(fmt.Sprintf("# WAITING until %s for the second computer:\n#   1. Copy %s to it.\n#   2. There: ./witness -request request.json -out answer.json\n#   3. Copy the answer to %s",
		r.Ends.Format(time.RFC3339), file, answer))
	var a witness.Answer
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
	if err := judge(a, r, asked, time.Now()); err != nil {
		if isFatal(err) {
			return false, err
		}
		d.missing(err.Error())
		return false, nil
	}
	return true, nil
}
