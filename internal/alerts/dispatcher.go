package alerts

import (
	"context"
	"crypto/rand"
	"net/http"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// waits are the pauses between the tries of one event. After the last try, the
// event is lost for the target, but the log still has it.
var waits = [...]time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 2 * time.Minute, longestWait}

const (
	// longestWait also limits the pause that a target can ask for.
	longestWait = 10 * time.Minute
	// mostWaiting limits the events in memory. If there are more, the oldest one
	// goes away, because the newest ones describe the state of now.
	mostWaiting = 64
)

// Config describes the webhook of one database.
type Config struct {
	// URL is a secret.
	URL string
	// Failed receives each event that did not reach the target, for the log. It
	// can be nil. Run calls it, and Send never does, so it can use a lock that
	// the caller of Send has.
	Failed func(Failure)
}

// Failure describes events that the target did not get. It has no secret.
type Failure struct {
	Reason Reason
	// Event is the name of the event. It is empty if the name is wrong, or if
	// Events counts events that never had a call.
	Event  string
	Events int
	// Tries is the number of calls. Status is the last answer, if there was one.
	Tries, Status int
}

// Dispatcher sends events, one after the other and in their order.
type Dispatcher struct {
	url     string
	failed  func(Failure)
	secrets secrets
	network network
	client  http.Client

	// lock protects the rest. Nobody holds it during a call.
	lock   sync.Mutex
	memory memory
	queue  []item
	// full counts the events that lost their place in the queue.
	full int
	// wake has a value if Run must look at the queue.
	wake chan struct{}
	// idle closes when no event waits. It is nil if none waits now.
	idle  chan struct{}
	ended bool
}

type item struct {
	event message.Event
	// content is empty if the image does not know the event.
	content []byte
}

// New checks the address. It connects to nobody. Its error is a Reason.
func New(c Config) (*Dispatcher, error) {
	u, err := parse(c.URL)
	if err != nil {
		return nil, err
	}
	d := &Dispatcher{url: c.URL, failed: c.Failed, network: internetOnly(), wake: make(chan struct{}, 1)}
	d.client = d.network.client()
	d.Hide(c.URL)
	// A short path is no secret, and it would hide too much.
	if path := u.RequestURI(); len(path) >= 8 {
		d.Hide(path)
	}
	return d, nil
}

// Hide adds secrets that no call may have, for example each secret setting and a
// generated password. The address of the webhook is already one of them.
func (d *Dispatcher) Hide(values ...string) { d.secrets.add(values...) }

// Send gives an event to the target, if the target does not know it yet. It
// never waits for the network. It works before Run too.
func (d *Dispatcher) Send(e message.Event) {
	now := time.Now()
	if e.Time.IsZero() {
		e.Time = now
	}
	d.lock.Lock()
	defer d.lock.Unlock()
	if d.ended || !d.memory.take(e, now) {
		return
	}
	content, _ := body(e, rand.Text(), &d.secrets)
	// Only the reason is still necessary, and the map belongs to the caller.
	e.Facts = map[string]string{reasonFact: e.Facts[reasonFact]}
	if len(d.queue) == mostWaiting {
		d.memory.lost(d.queue[0].event)
		d.queue = d.queue[1:]
		d.full++
	}
	d.queue = append(d.queue, item{e, content})
	if d.idle == nil {
		d.idle = make(chan struct{})
	}
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// Run sends the events until the context ends. Call it one time. Its context
// must live longer than the database, so that the last events can go out: call
// Flush first, and then end the context.
func (d *Dispatcher) Run(ctx context.Context) {
	for ctx.Err() == nil {
		i, full, any := d.next()
		if full > 0 {
			d.report(Failure{Reason: ReasonFull, Events: full})
		}
		if any {
			d.deliver(ctx, i)
			continue
		}
		if d.rest() {
			select {
			case <-ctx.Done():
			case <-d.wake:
			}
		}
	}
	d.lock.Lock()
	left := len(d.queue) + d.full
	d.ended, d.queue, d.full = true, nil, 0
	d.lock.Unlock()
	if left > 0 {
		d.report(Failure{Reason: ReasonStopped, Events: left})
	}
	d.rest()
}

func (d *Dispatcher) next() (i item, full int, any bool) {
	d.lock.Lock()
	defer d.lock.Unlock()
	full, d.full = d.full, 0
	if len(d.queue) > 0 {
		i, any = d.queue[0], true
		d.queue = d.queue[1:]
	}
	return i, full, any
}

// rest tells those who wait that there is no work, if this is still true.
func (d *Dispatcher) rest() bool {
	d.lock.Lock()
	defer d.lock.Unlock()
	if len(d.queue) > 0 || d.full > 0 {
		return false
	}
	if d.idle != nil {
		close(d.idle)
		d.idle = nil
	}
	return true
}

func (d *Dispatcher) deliver(ctx context.Context, i item) {
	r := result{Failure: Failure{Reason: ReasonUnknown}}
	tries := 0
	for i.content != nil {
		r = d.try(ctx, i.content)
		tries++
		if r.Reason == "" {
			return
		}
		if !r.again || tries > len(waits) {
			break
		}
		select {
		case <-time.After(max(waits[tries-1], r.pause)):
			continue
		case <-ctx.Done():
			r.Reason = ReasonStopped
		}
		break
	}
	d.lock.Lock()
	d.memory.lost(i.event)
	d.lock.Unlock()
	if names.MatchString(i.event.Name) {
		r.Event = i.event.Name
	}
	r.Events, r.Tries = 1, tries
	d.report(r.Failure)
}

func (d *Dispatcher) report(f Failure) {
	if d.failed != nil {
		d.failed(f)
	}
}

// Flush waits until no event waits, or until the context ends. An event that did
// not reach the target does not wait any more.
func (d *Dispatcher) Flush(ctx context.Context) error {
	d.lock.Lock()
	idle := d.idle
	d.lock.Unlock()
	if idle == nil {
		return nil
	}
	select {
	case <-idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
