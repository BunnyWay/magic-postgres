package s3

import (
	"testing"
	"time"
)

func TestOutage(t *testing.T) {
	s, c := standIn(t)
	c.do(200, "PUT", "x", "", []byte("data"))
	s.SetFaults(Outage())
	if status, _, err := c.try("GET", "x", "", nil); err == nil {
		t.Fatalf("got an answer during the outage: %d", status)
	}
	s.SetFaults()
	c.do(200, "GET", "x", "", nil)
}

func TestSlow(t *testing.T) {
	s, c := standIn(t)
	// A normal answer takes milliseconds, but a busy computer can make it much slower.
	const delay = 2 * time.Second
	s.SetFaults(Slow(2, delay))
	for i, slow := range []bool{false, true, false, true} {
		start := time.Now()
		c.do(200, "GET", "", "list-type=2", nil)
		if took := time.Since(start); (took >= delay) != slow {
			t.Errorf("request %d took %v", i+1, took)
		}
	}
}

func TestFailing(t *testing.T) {
	s, c := standIn(t)
	s.SetFaults(Failing(3, 503))
	for _, want := range []int{200, 200, 503, 200, 200, 503} {
		c.do(want, "PUT", "x", "", []byte("data"))
	}
	if n := s.Affected(); n != 2 {
		t.Fatalf("%d requests affected, want 2", n)
	}
}

func TestCutUploads(t *testing.T) {
	s, c := standIn(t)
	s.SetFaults(CutUploads(1))
	if _, _, err := c.try("PUT", "x", "", make([]byte, 1<<20)); err == nil {
		t.Fatal("the upload worked")
	}
	c.do(404, "GET", "x", "", nil)
}
