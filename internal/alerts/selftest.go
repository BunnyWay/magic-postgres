package alerts

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// selfTest is the text of a test call. It is never in the log, so it is not in
// the catalogue. The code must stay free there.
var selfTest = message.Message{Code: "MP701", Level: message.Info, What: "This is a test of the webhook. Nothing is wrong."}

// Test makes one call to the target now, with the same rules as for an event:
// only HTTPS, only public addresses, no redirect, and one time limit. It never
// tries again. It does not wait for the events, and has no effect on them.
//
// The error is a Reason, so it has no address and no text of the target. The
// status is zero if there was no answer. ReasonStopped means that the context
// ended, or that the dispatcher did.
func (d *Dispatcher) Test(ctx context.Context) (status int, err error) {
	d.lock.Lock()
	ended := d.ended
	d.lock.Unlock()
	if ended {
		return 0, ReasonStopped
	}
	// Texts and a time always have a JSON form.
	content, _ := json.Marshal(call{ID: rand.Text(), Time: time.Now().UTC(), Name: "webhook_test",
		Code: selfTest.Code, Level: selfTest.Level, What: selfTest.What})
	r := d.try(ctx, content)
	if r.Reason != "" {
		return r.Status, r.Reason
	}
	return r.Status, nil
}
