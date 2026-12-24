package check

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"sync"
	"testing"
	"time"
)

// Webhook receives the alerts of one test.
type Webhook struct {
	// URL is the address for a container.
	URL string

	mu     sync.Mutex
	events []string
}

// NewWebhook starts a receiver. An alert is a JSON object with the field
// "event".
func NewWebhook(t *testing.T) *Webhook {
	t.Helper()
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	w := &Webhook{URL: fmt.Sprintf("http://host.docker.internal:%d/", listener.Addr().(*net.TCPAddr).Port)}
	server := &http.Server{Handler: w}
	go server.Serve(listener)
	t.Cleanup(func() { server.Close() })
	return w
}

func (w *Webhook) ServeHTTP(_ http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var alert struct{ Event string }
	if err := json.Unmarshal(body, &alert); err != nil || alert.Event == "" {
		alert.Event = fmt.Sprintf("not an alert: %q", body)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.events = append(w.events, alert.Event)
}

// arrival is how long an expected alert can take.
const arrival = 5 * time.Second

// compare waits for the expected alerts, and finds missing and extra ones.
func (w *Webhook) compare(expected []string) (problems []string) {
	var count map[string]int
	for deadline := time.Now().Add(arrival); ; time.Sleep(50 * time.Millisecond) {
		count = map[string]int{}
		for _, event := range expected {
			count[event]++
		}
		w.mu.Lock()
		for _, event := range w.events {
			count[event]--
		}
		w.mu.Unlock()
		missing := false
		for _, n := range count {
			missing = missing || n > 0
		}
		if !missing || time.Now().After(deadline) {
			break
		}
	}
	for event, n := range count {
		switch {
		case n > 0:
			problems = append(problems, fmt.Sprintf("%q did not arrive (%d missing)", event, n))
		case n < 0:
			problems = append(problems, fmt.Sprintf("%q arrived, but nobody expected it (%d extra)", event, -n))
		}
	}
	sort.Strings(problems)
	return problems
}
