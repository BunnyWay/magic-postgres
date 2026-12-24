package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

const address = "https://example.com/hook/a-secret-token?key=other-secret"

// target takes the place of the network. It runs only in a bubble of synctest,
// so no test waits, and no test connects to anything.
type target struct {
	start time.Time
	lock  sync.Mutex
	calls []received
	// answer gets the number of the call, from 0. Without it, all is well.
	answer func(n int, r *http.Request) (*http.Response, error)
}

type received struct {
	after     time.Duration
	id, event string
}

func (g *target) RoundTrip(r *http.Request) (*http.Response, error) {
	var c call
	if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
		return nil, err
	}
	g.lock.Lock()
	n, answer := len(g.calls), g.answer
	g.calls = append(g.calls, received{time.Since(g.start), c.ID, c.Name})
	g.lock.Unlock()
	if answer == nil {
		return status(http.StatusOK), nil
	}
	return answer(n, r)
}

// recover makes all well from now on.
func (g *target) recover() {
	g.lock.Lock()
	defer g.lock.Unlock()
	g.answer = nil
}

func (g *target) events() (all []string) {
	for _, c := range g.calls {
		all = append(all, c.event)
	}
	return all
}

func status(code int, header ...string) *http.Response {
	r := &http.Response{StatusCode: code, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("an answer"))}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	return r
}

// bubble runs a test with its own clock, a running dispatcher, and its failures.
func bubble(t *testing.T, g *target, test func(t *testing.T, d *Dispatcher, failures *[]Failure, stop func())) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		var failures []Failure
		d, err := New(Config{URL: address, Failed: func(f Failure) { failures = append(failures, f) }})
		if err != nil {
			t.Fatal(err)
		}
		d.client.Transport = g
		g.start = time.Now()
		ctx, cancel := context.WithCancel(t.Context())
		ended := make(chan struct{})
		go func() { defer close(ended); d.Run(ctx) }()
		stop := func() { cancel(); <-ended }
		defer stop()
		test(t, d, &failures, stop)
	})
}

func flush(t *testing.T, d *Dispatcher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 24*time.Hour)
	defer cancel()
	if err := d.Flush(ctx); err != nil {
		t.Fatal(err)
	}
}

var (
	failed = event("backup_failed", message.BackupFailed, because("S3 does not answer"))
	done   = event("backup_done", message.BackupDone, nil)
)

func TestNew(t *testing.T) {
	for text, want := range map[string]Reason{"http://example.com/token": ReasonHTTPS, "https://10.0.0.1/token": ReasonPrivate, "": ReasonFormat} {
		if d, err := New(Config{URL: text}); d != nil || !errors.Is(err, want) {
			t.Errorf("%q: got %v, want %v", text, err, want)
		}
	}
}

func TestSend(t *testing.T) {
	g := &target{answer: func(n int, r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.URL.String() != address || r.Header.Get("Content-Type") != "application/json" || r.Header.Get("User-Agent") != "magic-postgres" {
			t.Errorf("got %s %s %v", r.Method, r.URL, r.Header)
		}
		return status(http.StatusNoContent), nil
	}}
	bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, _ func()) {
		d.Send(failed)
		d.Send(failed)
		d.Send(done)
		flush(t, d)
		if got, want := g.events(), []string{"backup_failed", "backup_done"}; !slices.Equal(got, want) || len(*failures) > 0 {
			t.Errorf("got %v and %v, want %v", got, *failures, want)
		}
		if a, b := g.calls[0].id, g.calls[1].id; a == "" || a == b {
			t.Errorf("each event needs its own id: %q, %q", a, b)
		}
	})
}

// TestSendTime gives a time to an event without one.
func TestSendTime(t *testing.T) {
	var got call
	g := &target{answer: func(_ int, r *http.Request) (*http.Response, error) {
		content, _ := r.GetBody()
		return status(200), json.NewDecoder(content).Decode(&got)
	}}
	bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, _ func()) {
		e := failed
		e.Time = time.Time{}
		d.Send(e)
		flush(t, d)
		if !got.Time.Equal(g.start) {
			t.Errorf("got %s, want %s", got.Time, g.start)
		}
	})
}

// TestTries has the complete schedule of a target that is down.
func TestTries(t *testing.T) {
	down := errors.New("refused by " + address)
	for name, test := range map[string]struct {
		answer func(int, *http.Request) (*http.Response, error)
		// each is the time of one try.
		each time.Duration
		want Failure
	}{
		"down":   {func(int, *http.Request) (*http.Response, error) { return nil, down }, 0, Failure{Reason: ReasonConnect}},
		"broken": {func(int, *http.Request) (*http.Response, error) { return status(503), nil }, 0, Failure{Reason: ReasonBroken, Status: 503}},
		"slow": {func(_ int, r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}, tryTimeout, Failure{Reason: ReasonSlow}},
	} {
		t.Run(name, func(t *testing.T) {
			g := &target{answer: test.answer}
			bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, _ func()) {
				d.Send(failed)
				flush(t, d)
				at, i := time.Duration(0), 0
				for _, wait := range []time.Duration{0, time.Second, 5 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute} {
					at += wait
					if i >= len(g.calls) || g.calls[i].after != at || g.calls[i].id != g.calls[0].id {
						t.Fatalf("call %d must be at %s with the same id: %v", i, at, g.calls)
					}
					at += test.each
					i++
				}
				test.want.Event, test.want.Events, test.want.Tries = "backup_failed", 1, 6
				if len(g.calls) != 6 || !slices.Equal(*failures, []Failure{test.want}) {
					t.Errorf("got %d calls and %+v, want %+v", len(g.calls), *failures, test.want)
				}
				// The target never got it, so the next one goes out.
				g.recover()
				d.Send(failed)
				flush(t, d)
				if len(g.calls) != 7 || len(*failures) != 1 {
					t.Errorf("got %d calls and %+v", len(g.calls), *failures)
				}
			})
		})
	}
}

func TestStatus(t *testing.T) {
	for code, want := range map[int]struct {
		tries  int
		reason Reason
	}{
		200: {1, ""}, 202: {1, ""}, 204: {1, ""}, 299: {1, ""},
		301: {1, ReasonRedirect}, 302: {1, ReasonRedirect}, 303: {1, ReasonRedirect}, 304: {1, ReasonRedirect},
		307: {1, ReasonRedirect}, 308: {1, ReasonRedirect},
		400: {1, ReasonRefused}, 401: {1, ReasonRefused}, 403: {1, ReasonRefused}, 404: {1, ReasonRefused}, 410: {1, ReasonRefused}, 413: {1, ReasonRefused},
		408: {6, ReasonBroken}, 425: {6, ReasonBroken}, 429: {6, ReasonBroken}, 500: {6, ReasonBroken}, 502: {6, ReasonBroken}, 504: {6, ReasonBroken},
		600: {1, ReasonRefused},
	} {
		g := &target{answer: func(int, *http.Request) (*http.Response, error) {
			return status(code, "Location", "https://other.example.com/"), nil
		}}
		bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, _ func()) {
			d.Send(failed)
			flush(t, d)
			var all []Failure
			if want.reason != "" {
				all = []Failure{{Reason: want.reason, Event: "backup_failed", Events: 1, Tries: want.tries, Status: code}}
			}
			if len(g.calls) != want.tries || !slices.Equal(*failures, all) {
				t.Errorf("%d: got %d calls and %+v, want %d and %+v", code, len(g.calls), *failures, want.tries, all)
			}
		})
	}
}

// TestRetryAfter waits as long as the target asks, but never too long.
func TestRetryAfter(t *testing.T) {
	for header, want := range map[string]time.Duration{
		"": time.Second, "0": time.Second, "60": time.Minute, "99999999": longestWait, "9999999999999999999999": time.Second,
		"-5": time.Second, "soon": time.Second,
	} {
		g := &target{answer: func(n int, _ *http.Request) (*http.Response, error) {
			if n == 0 {
				return status(429, "Retry-After", header), nil
			}
			return status(200), nil
		}}
		bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, _ func()) {
			d.Send(failed)
			flush(t, d)
			if len(g.calls) != 2 || g.calls[1].after != want {
				t.Errorf("%q: got %v, want a second call after %s", header, g.calls, want)
			}
		})
	}
}

func many(n int) (all []message.Event) {
	for i := range n {
		all = append(all, event("test_"+string([]byte{byte('a' + i/676), byte('a' + i/26%26), byte('a' + i%26)}), message.VolumeLow, nil))
	}
	return all
}

// TestSendNeverWaits has a target that hangs. The clock of the bubble moves only
// when everybody waits, so not even one moment may go by.
func TestSendNeverWaits(t *testing.T) {
	g := &target{answer: func(_ int, r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}}
	bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, stop func()) {
		events := many(1000)
		d.Send(events[0])
		synctest.Wait()
		for _, e := range events[1:] {
			d.Send(e)
		}
		if time.Since(g.start) != 0 {
			t.Errorf("Send waited %s", time.Since(g.start))
		}
		// The newest events stay.
		g.recover()
		flush(t, d)
		var want []string
		for _, e := range append(events[:1:1], events[1000-mostWaiting:]...) {
			want = append(want, e.Name)
		}
		if got := g.events()[1:]; !slices.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
		if full := (Failure{Reason: ReasonFull, Events: 999 - mostWaiting}); !slices.Equal(*failures, []Failure{full}) {
			t.Errorf("got %+v, want %+v", *failures, full)
		}
		// A lost event is not a repeated one.
		d.Send(events[1])
		flush(t, d)
		if got := g.events(); got[len(got)-1] != events[1].Name {
			t.Error("the event that did not find a place must go out the next time")
		}
	})
}

// TestStop ends the work at once, also in a call or between two tries.
func TestStop(t *testing.T) {
	for name, answer := range map[string]func(int, *http.Request) (*http.Response, error){
		"in a call": func(_ int, r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		},
		"between two tries": func(int, *http.Request) (*http.Response, error) { return status(500), nil },
	} {
		g := &target{answer: answer}
		bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, stop func()) {
			d.Send(failed)
			d.Send(event("changes_wait", message.ChangesWait, nil))
			d.Send(event("volume_almost_full", message.VolumeLow, nil))
			synctest.Wait()
			stop()
			if time.Since(g.start) != 0 {
				t.Errorf("%s: the stop took %s", name, time.Since(g.start))
			}
			events := 0
			for _, f := range *failures {
				if f.Reason != ReasonStopped {
					t.Errorf("%s: got %+v", name, f)
				}
				events += f.Events
			}
			if events != 3 {
				t.Errorf("%s: got %+v, want 3 events", name, *failures)
			}
			// Nobody takes an event now, so nobody may wait for it.
			d.Send(event("later", message.VolumeLow, nil))
			flush(t, d)
			if len(g.calls) != 1 {
				t.Errorf("%s: got %d calls", name, len(g.calls))
			}
		})
	}
}

// TestFlushEnds has a caller that has only a short time, for example before the
// image refuses to start.
func TestFlushEnds(t *testing.T) {
	g := &target{answer: func(int, *http.Request) (*http.Response, error) { return status(500), nil }}
	bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, _ func()) {
		d.Send(event("start_refused", message.VolumeInUse, nil))
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		err := d.Flush(ctx)
		synctest.Wait()
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(g.start) != 3*time.Second || len(g.calls) != 2 {
			t.Errorf("got %v after %s, with %d calls", err, time.Since(g.start), len(g.calls))
		}
	})
}

// TestBeforeRun keeps the events of the start until the work begins.
func TestBeforeRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &target{start: time.Now()}
		d, err := New(Config{URL: address})
		if err != nil {
			t.Fatal(err)
		}
		d.client.Transport = g
		d.Send(failed)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go d.Run(ctx)
		flush(t, d)
		if len(g.calls) != 1 {
			t.Errorf("got %d calls", len(g.calls))
		}
	})
}

// TestUnknown tells about an event without a text, and does not send it.
func TestUnknown(t *testing.T) {
	g := new(target)
	bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, _ func()) {
		e := failed
		e.Code = "MP999"
		d.Send(e)
		flush(t, d)
		if want := (Failure{Reason: ReasonUnknown, Event: "backup_failed", Events: 1}); len(g.calls) != 0 || !slices.Equal(*failures, []Failure{want}) {
			t.Errorf("got %d calls and %+v", len(g.calls), *failures)
		}
		// A wrong name can have anything, so it stays here.
		e.Name = "https://key@s3"
		d.Send(e)
		flush(t, d)
		if want := (Failure{Reason: ReasonUnknown, Events: 1}); len(*failures) != 2 || (*failures)[1] != want {
			t.Errorf("got %+v, want %+v", *failures, want)
		}
	})
}

// TestNoSecret looks for each secret in all that leaves the dispatcher.
func TestNoSecret(t *testing.T) {
	var sent strings.Builder
	g := &target{answer: func(_ int, r *http.Request) (*http.Response, error) {
		content, _ := r.GetBody()
		io.Copy(&sent, content)
		return nil, fmt.Errorf("cannot reach %s with hunter2", address)
	}}
	bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, _ func()) {
		d.Hide("hunter2")
		for i, text := range []string{"hunter2 is wrong", "see /hook/a-secret-token?key=other-secret", address} {
			e := event("test_"+string(rune('a'+i)), message.BackupFailed, map[string]string{"reason": text, "password": "hunter2", "bytes": "hunter2"})
			e.What = "hunter2"
			d.Send(e)
		}
		flush(t, d)
		if len(*failures) != 3 {
			t.Errorf("got %+v", *failures)
		}
		for _, secret := range []string{"hunter2", "a-secret-token", "other-secret"} {
			if strings.Contains(sent.String(), secret) || strings.Contains(fmt.Sprintf("%+v", *failures), secret) {
				t.Errorf("%s left the image: %s %+v", secret, sent.String(), *failures)
			}
		}
	})
}

// TestTogether is for the race detector.
func TestTogether(t *testing.T) {
	g := new(target)
	bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, _ func()) {
		for i := range 8 {
			go func() {
				for n := range 100 {
					d.Hide("secret-" + strconv.Itoa(n))
					d.Send(failed)
					d.Send(done)
					d.Send(event("test_"+string(rune('a'+i)), message.VolumeLow, nil))
				}
			}()
			go d.Flush(t.Context())
		}
		synctest.Wait()
		flush(t, d)
		if len(g.calls) < 8 {
			t.Errorf("got %d calls", len(g.calls))
		}
	})
}
