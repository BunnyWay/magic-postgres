package ownership

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
)

// These limits are fixed. Options can only be stricter.
const (
	MaxRequests = 250
	MaxWriters  = 16
	MaxRounds   = 10
	// MaxTime limits the checks, and the cleanup again.
	MaxTime = 2 * time.Minute
)

const (
	readRounds  = 3
	listObjects = 5
	listPage    = 2
	// maxPages allows pages with one object, and an empty last page.
	maxPages = listObjects + 1
)

var (
	// ErrOptions means that the run did not send a request.
	ErrOptions = errors.New("ownership: the options are missing, over the limits, or do not allow the full plan")
	// ErrNotEmpty means that the run did not write.
	ErrNotEmpty = errors.New("ownership: cannot prove that the prefix of this run is empty, so the run wrote nothing")
)

// Limits of one run.
type Limits struct {
	// Requests includes the cleanup.
	Requests int
	// Time limits all checks, Cleanup the cleanup, and Request each request.
	Time, Cleanup, Request time.Duration
}

// Options of one run.
type Options struct {
	// Connect returns a new client. The run calls it for each request.
	Connect func() (Store, error)
	// Started receives the prefix before the first write. After a crash, only
	// the prefix finds the objects of the run.
	Started func(prefix string)
	// Writers is the number of parallel writers in each round of a race.
	Writers, Rounds int
	Limits          Limits
}

func (o Options) objects() int { return 1 + o.Rounds + 2 + o.Rounds + readRounds + listObjects }

// Planned is the largest number of requests of a run.
func (o Options) Planned() int {
	first, create, update := 1, 3, 6
	races := o.Rounds*(o.Writers+1) + o.Rounds*(o.Writers+2)
	return first + create + update + races + readRounds*4 + listObjects + maxPages + o.objects() + 1
}

func (o Options) valid() bool {
	l := o.Limits
	return o.Connect != nil && o.Writers >= 2 && o.Writers <= MaxWriters && o.Rounds >= 1 && o.Rounds <= MaxRounds &&
		l.Requests >= o.Planned() && l.Requests <= MaxRequests &&
		l.Time > 0 && l.Time <= MaxTime && l.Cleanup > 0 && l.Cleanup <= MaxTime &&
		l.Request > 0 && l.Request <= l.Time
}

type run struct {
	Options
	prefix string

	mu       sync.Mutex
	allowed  int // requests that the current phase may reach
	requests int
	written  []string // each object of a PUT that was sent
	unknown  []string // each object with a PUT of unknown outcome
}

// Run does all checks, and then removes its own objects. It returns an error
// only if it wrote nothing.
func Run(ctx context.Context, o Options) (Report, error) {
	if !o.valid() {
		return Report{}, ErrOptions
	}
	r := &run{Options: o, prefix: "magic-postgres-conformance-" + strings.ToLower(rand.Text())}
	r.allowed = o.Limits.Requests - o.objects() - 1

	checks, cancel := context.WithTimeout(ctx, o.Limits.Time)
	defer cancel()
	if first := r.list(checks, r.prefix, "", 1); first.Outcome != Done || len(first.Keys) > 0 || first.Next != "" {
		return Report{Prefix: r.prefix, Requests: r.requests}, ErrNotEmpty
	}
	if o.Started != nil {
		o.Started(r.prefix)
	}
	report := Report{Prefix: r.prefix, Checks: []Check{
		r.create(checks), r.race(checks, CheckCreateRace), r.update(checks),
		r.race(checks, CheckUpdateRace), r.read(checks), r.pages(checks),
	}}
	report.Cleanup = r.cleanup(context.WithoutCancel(ctx))
	report.Requests = r.requests
	return report, nil
}

// send sends one request with a new client, inside the limits.
func (r *run) send(ctx context.Context, request func(context.Context, Store) Result) Result {
	r.mu.Lock()
	if ctx.Err() != nil || r.requests >= r.allowed {
		r.mu.Unlock()
		return Result{Outcome: NotSent}
	}
	r.requests++
	r.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, r.Limits.Request)
	defer cancel()
	answer := make(chan Result, 1)
	go func() {
		store, err := r.Connect()
		if err != nil || store == nil {
			answer <- Result{Outcome: NotSent}
			return
		}
		answer <- request(ctx, store)
	}()
	select {
	case result := <-answer:
		return result
	case <-ctx.Done():
		// The client can ignore its deadline. The run does not.
		return Result{}
	}
}

func (r *run) put(ctx context.Context, key string, body []byte, when Condition) Result {
	result := r.send(ctx, func(ctx context.Context, s Store) Result { return s.Put(ctx, key, body, when) })
	r.mu.Lock()
	defer r.mu.Unlock()
	if result.Outcome != NotSent && !slices.Contains(r.written, key) {
		r.written = append(r.written, key)
	}
	if result.Outcome == Unknown && !slices.Contains(r.unknown, key) {
		r.unknown = append(r.unknown, key)
	}
	return result
}

func (r *run) get(ctx context.Context, key string) Result {
	return r.send(ctx, func(ctx context.Context, s Store) Result { return s.Get(ctx, key) })
}

func (r *run) list(ctx context.Context, prefix, token string, limit int) Result {
	return r.send(ctx, func(ctx context.Context, s Store) Result { return s.List(ctx, prefix, token, limit) })
}

// key has no "/", because Bunny S3 keeps the name of an empty folder.
func (r *run) key(name string) string { return r.prefix + "-" + name }

// body is different for each write, so equal ETags mean the same write.
func body() []byte { return []byte("conformance " + rand.Text()) }

func (c Check) end(v Verdict, reason string, status int) Check {
	c.Verdict, c.Reason, c.Status = v, reason, status
	return c
}

// expect returns true if the outcome is one of the wanted outcomes. If not, it
// sets the verdict. The reason is for a definite answer that is wrong.
func (c *Check) expect(r Result, reason string, want ...Outcome) bool {
	if slices.Contains(want, r.Outcome) {
		return true
	}
	switch r.Outcome {
	case Unsupported:
		*c = c.end(NotSupported, "the server does not support a request", r.Status)
	case NotSent:
		*c = c.end(Inconclusive, "a limit, a cancel, or the client stopped a request", 0)
	case PreconditionFailed, Conflict, Missing, Done:
		*c = c.end(Fail, reason, r.Status)
	default:
		*c = c.end(Inconclusive, "the outcome of a request is unknown", r.Status)
	}
	return false
}

// holds returns true if a read shows exactly the write.
func (c *Check) holds(read Result, body []byte, write Result, reason string) bool {
	if !c.expect(read, reason, Done) {
		return false
	}
	if !bytes.Equal(read.Body, body) || read.ETag != write.ETag {
		*c = c.end(Fail, reason, read.Status)
		return false
	}
	return true
}

// tagged returns true if a later If-Match can use the ETag of a write.
func (c *Check) tagged(write Result) bool {
	if strongETag(write.ETag) {
		return true
	}
	*c = c.end(Fail, "a write returned no usable ETag", write.Status)
	return false
}

func (r *run) create(ctx context.Context) Check {
	c, key, winner := Check{Name: CheckCreate}, r.key("create"), body()
	first := r.put(ctx, key, winner, IfAbsent())
	if !c.expect(first, "the first create failed", Done) || !c.tagged(first) {
		return c
	}
	second := r.put(ctx, key, body(), IfAbsent())
	if !c.expect(second, "a second create did not fail with 412", PreconditionFailed) ||
		!c.holds(r.get(ctx, key), winner, first, "a refused create changed the object") {
		return c
	}
	return c.end(Pass, "", 0)
}

func (r *run) update(ctx context.Context) Check {
	c, key, winner := Check{Name: CheckUpdate}, r.key("update"), body()
	seed := r.put(ctx, key, body(), Always())
	if !c.expect(seed, "a write without a condition failed", Done) || !c.tagged(seed) {
		return c
	}
	current := r.put(ctx, key, winner, IfMatch(seed.ETag))
	if !c.expect(current, "an update with the current ETag failed", Done) || !c.tagged(current) {
		return c
	}
	if current.ETag == seed.ETag {
		return c.end(Fail, "an update did not change the ETag", current.Status)
	}
	stale := r.put(ctx, key, body(), IfMatch(seed.ETag))
	if !c.expect(stale, "an update with an old ETag did not fail with 412", PreconditionFailed) ||
		!c.holds(r.get(ctx, key), winner, current, "a refused update changed the object") {
		return c
	}
	absent := r.key("update-absent")
	if !c.expect(r.put(ctx, absent, body(), IfMatch(seed.ETag)), "an update of a missing object did not fail", PreconditionFailed, Missing) ||
		!c.expect(r.get(ctx, absent), "a refused update created an object", Missing) {
		return c
	}
	return c.end(Pass, "", 0)
}

// race stops at the first round that is not good.
func (r *run) race(ctx context.Context, name string) Check {
	c := Check{Name: name}
	for round := range r.Rounds {
		key, when := r.key(fmt.Sprintf("%s-%d", name, round)), IfAbsent()
		if name == CheckUpdateRace {
			seed := r.put(ctx, key, body(), Always())
			if !c.expect(seed, "a write without a condition failed", Done) || !c.tagged(seed) {
				return c
			}
			when = IfMatch(seed.ETag)
		}
		bodies, results := make([][]byte, r.Writers), make([]Result, r.Writers)
		start := make(chan struct{})
		var writers sync.WaitGroup
		for i := range r.Writers {
			bodies[i] = body()
			writers.Go(func() {
				<-start
				results[i] = r.put(ctx, key, bodies[i], when)
			})
		}
		close(start)
		writers.Wait()

		winner, verdict, reason, overlap := judgeRace(results)
		if round == 0 || overlap < c.Overlap {
			c.Overlap = overlap
		}
		if verdict != Pass {
			return c.end(verdict, reason, 0)
		}
		if !c.tagged(results[winner]) ||
			!c.holds(r.get(ctx, key), bodies[winner], results[winner], "the object is not the write of the winner") {
			return c
		}
	}
	return c.end(Pass, "", 0)
}

// judgeRace needs a known outcome of each writer. Only two winners are a proof
// without it.
func judgeRace(results []Result) (winner int, v Verdict, reason string, overlap int) {
	count := map[Outcome]int{}
	for i, r := range results {
		if r.Outcome == Done && count[Done] == 0 {
			winner = i
		}
		count[r.Outcome]++
	}
	for _, r := range results {
		w := results[winner]
		if !r.Sent.IsZero() && !w.Sent.IsZero() && r.Sent.Before(w.Answered) && w.Sent.Before(r.Answered) {
			overlap++
		}
	}
	switch {
	case count[Done] > 1:
		return winner, Fail, "more than one writer won", overlap
	case count[Unsupported] > 0:
		return winner, NotSupported, "the server does not support a request", overlap
	case len(results) == 0, count[Done]+count[PreconditionFailed]+count[Conflict] != len(results):
		return winner, Inconclusive, "the outcome of a writer is unknown", overlap
	case count[Done] == 0:
		return winner, Fail, "no writer won", overlap
	case overlap < 2:
		return winner, Inconclusive, "no other request was on its way together with the winner", overlap
	}
	return winner, Pass, "", overlap
}

func (r *run) read(ctx context.Context) Check {
	c := Check{Name: CheckRead}
	for round := range readRounds {
		key := r.key(fmt.Sprintf("read-%d", round))
		for range 2 {
			text := body()
			write := r.put(ctx, key, text, Always())
			if !c.expect(write, "a write without a condition failed", Done) || !c.tagged(write) ||
				!c.holds(r.get(ctx, key), text, write, "a new client did not read the last write") {
				return c
			}
		}
	}
	return c.end(Pass, "", 0)
}

func (r *run) pages(ctx context.Context) Check {
	c := Check{Name: CheckList}
	var want, got []string
	for i := range listObjects {
		key := r.key(fmt.Sprintf("list-%d", i))
		if !c.expect(r.put(ctx, key, body(), Always()), "a write without a condition failed", Done) {
			return c
		}
		want = append(want, key)
	}
	token := ""
	for range maxPages {
		page := r.list(ctx, r.key("list-"), token, listPage)
		if !c.expect(page, "a list failed", Done) {
			return c
		}
		if len(page.Keys) > listPage {
			return c.end(Fail, "a page is larger than its limit", page.Status)
		}
		got = append(got, page.Keys...)
		if page.Next == "" {
			if !slices.Equal(got, want) {
				return c.end(Fail, "the list does not show each object once and in order", page.Status)
			}
			return c.end(Pass, "", 0)
		}
		if page.Next == token {
			return c.end(Fail, "a page leads to itself", page.Status)
		}
		token = page.Next
	}
	return c.end(Fail, "the list has too many pages", 0)
}

// cleanup deletes only objects that this run wrote or can have written. It has its own
// requests and time, so that a stopped run also cleans up.
func (r *run) cleanup(ctx context.Context) Cleanup {
	ctx, cancel := context.WithTimeout(ctx, r.Limits.Cleanup)
	defer cancel()
	r.mu.Lock()
	r.allowed = r.Limits.Requests
	written, unknown := slices.Clone(r.written), slices.Clone(r.unknown)
	r.mu.Unlock()

	var out Cleanup
	var stays []string
	for _, key := range written {
		done := r.send(ctx, func(ctx context.Context, s Store) Result { return s.Delete(ctx, key) })
		if done.Outcome != Done && done.Outcome != Missing {
			stays = append(stays, key)
		}
	}
	left := r.list(ctx, r.prefix, "", 1000)
	for _, key := range left.Keys {
		if slices.Contains(written, key) {
			stays = append(stays, key)
		} else {
			out.Foreign++
		}
	}
	out.Recheck = append(slices.Clone(stays), unknown...)
	slices.Sort(out.Recheck)
	out.Recheck = slices.Compact(out.Recheck)
	switch {
	case left.Outcome != Done || left.Next != "" || out.Foreign > 0 || len(stays) > 0:
		out.State = CleanupIncomplete
	case len(unknown) > 0:
		out.State = CleanupUncertain
	default:
		out.State = Clean
	}
	return out
}
