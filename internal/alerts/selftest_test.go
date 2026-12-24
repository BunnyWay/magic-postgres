package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

// TestSelfTest makes one call, whatever the answer is.
func TestSelfTest(t *testing.T) {
	down := errors.New("refused by " + address)
	for name, c := range map[string]struct {
		answer func(int, *http.Request) (*http.Response, error)
		status int
		want   error
	}{
		"good":     {nil, 200, nil},
		"down":     {func(int, *http.Request) (*http.Response, error) { return nil, down }, 0, ReasonConnect},
		"broken":   {func(int, *http.Request) (*http.Response, error) { return status(503, "Retry-After", "1"), nil }, 503, ReasonBroken},
		"refused":  {func(int, *http.Request) (*http.Response, error) { return status(404), nil }, 404, ReasonRefused},
		"redirect": {func(int, *http.Request) (*http.Response, error) { return status(302, "Location", address), nil }, 302, ReasonRedirect},
		"slow": {func(_ int, r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		}, 0, ReasonSlow},
	} {
		t.Run(name, func(t *testing.T) {
			g := &target{answer: c.answer}
			bubble(t, g, func(t *testing.T, d *Dispatcher, failures *[]Failure, _ func()) {
				code, err := d.Test(t.Context())
				if code != c.status || err != c.want {
					t.Errorf("got %d and %v, want %d and %v", code, err, c.status, c.want)
				}
				if took := time.Since(g.start); took > tryTimeout {
					t.Errorf("the test took %s", took)
				}
				// No second try comes later, and the log has no lost event.
				time.Sleep(24 * time.Hour)
				synctest.Wait()
				if len(g.calls) != 1 || g.calls[0].event != "webhook_test" || len(*failures) > 0 {
					t.Errorf("got %v and %+v", g.calls, *failures)
				}
			})
		})
	}
}

// TestSelfTestBody says that it is a test, and has nothing from the database.
func TestSelfTestBody(t *testing.T) {
	var got call
	g := &target{answer: func(_ int, r *http.Request) (*http.Response, error) {
		content, _ := r.GetBody()
		return status(204), json.NewDecoder(content).Decode(&got)
	}}
	bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, _ func()) {
		if code, err := d.Test(t.Context()); code != 204 || err != nil {
			t.Fatal(code, err)
		}
		if got.ID == "" || !got.Time.Equal(g.start) || got.Level != message.Info || !strings.Contains(got.What, "test") || len(got.Facts) > 0 || got.Code == "" {
			t.Errorf("got %+v", got)
		}
		if _, used := catalogue()[got.Code]; used {
			t.Errorf("a different message has the code %s", got.Code)
		}
	})
}

// TestSelfTestDuringRetries does not wait for the events, and does not change
// what the target already knows.
func TestSelfTestDuringRetries(t *testing.T) {
	g := &target{answer: func(int, *http.Request) (*http.Response, error) { return status(500), nil }}
	bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, _ func()) {
		d.Send(failed)
		synctest.Wait()
		if _, err := d.Test(t.Context()); err != ReasonBroken || time.Since(g.start) != 0 {
			t.Errorf("got %v after %s", err, time.Since(g.start))
		}
		g.recover()
		flush(t, d)
		d.Send(failed)
		d.Send(done)
		flush(t, d)
		if got := strings.Join(g.events(), " "); got != "backup_failed webhook_test backup_failed backup_done" {
			t.Errorf("got %s", got)
		}
	})
}

func TestSelfTestStops(t *testing.T) {
	g := &target{answer: func(_ int, r *http.Request) (*http.Response, error) {
		<-r.Context().Done()
		return nil, r.Context().Err()
	}}
	bubble(t, g, func(t *testing.T, d *Dispatcher, _ *[]Failure, stop func()) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := d.Test(ctx); err != ReasonStopped || time.Since(g.start) != time.Second {
			t.Errorf("got %v after %s", err, time.Since(g.start))
		}
		stop()
		if _, err := d.Test(t.Context()); err != ReasonStopped || len(g.calls) != 1 {
			t.Errorf("after the stop: %v and %d calls", err, len(g.calls))
		}
	})
}

// TestSelfTestUsesTheSameWay out as the events: only to public addresses, and
// only to a certificate that is valid. The server is on this machine.
func TestSelfTestUsesTheSameWay(t *testing.T) {
	w := serve(t, (*httptest.Server).StartTLS, ok)
	d, connected := outside(t, "https://example.com/token", w, true)
	if code, err := d.Test(t.Context()); code != 200 || err != nil {
		t.Errorf("got %d and %v", code, err)
	}
	d.network.lookup = found("8.8.8.8", "169.254.169.254")
	if code, err := d.Test(t.Context()); code != 0 || err != ReasonPrivate || len(*connected) != 1 {
		t.Errorf("a private address: %d and %v, connected to %v", code, err, *connected)
	}
	d, _ = outside(t, "https://example.com/token", w, false)
	if code, err := d.Test(t.Context()); code != 0 || err != ReasonCertificate || w.hits.Load() != 1 {
		t.Errorf("a wrong certificate: %d and %v, %d calls", code, err, w.hits.Load())
	}
}
