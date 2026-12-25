package s3

import (
	"io"
	"net/http"
	"time"
)

// Fault makes requests fail or wait. The zero value does nothing.
//
// Faults are counted and not random, so that a failed test fails again.
type Fault struct {
	// Match selects the requests. Without it, the fault affects all requests.
	Match func(*http.Request) bool
	// Every affects only each n-th selected request. 0 and 1 affect all.
	Every int
	// Delay waits before the answer.
	Delay time.Duration
	// Status answers with this HTTP status, for example 500 or 503.
	Status int
	// Code replaces the usual S3 error code of the status.
	Code string
	// Cut closes the connection without an answer. A request with a body
	// loses it in the middle.
	Cut bool

	count, affected int
}

// SetFaults replaces all faults. Without arguments, S3 works normally again.
func (s *Server) SetFaults(faults ...Fault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = nil
	for _, f := range faults {
		s.faults = append(s.faults, &f)
	}
}

// Affected returns how many requests the current faults affected. A test uses
// it to prove that its failures really occurred.
func (s *Server) Affected() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, f := range s.faults {
		n += f.affected
	}
	return n
}

// Outage closes each connection without an answer.
func Outage() Fault { return Fault{Cut: true} }

// Slow delays each n-th request. Bunny S3 needs up to 6 s for rare requests.
func Slow(every int, delay time.Duration) Fault { return Fault{Every: every, Delay: delay} }

// Failing answers each n-th request with an HTTP error.
func Failing(every, status int) Fault { return Fault{Every: every, Status: status} }

// NoZone answers as Bunny S3 does for a zone that does not exist, or not yet.
func NoZone() Fault { return Fault{Status: http.StatusNotFound, Code: "NoSuchBucket"} }

// CutUploads closes the connection in the middle of each n-th upload.
func CutUploads(every int) Fault {
	return Fault{Every: every, Cut: true, Match: func(r *http.Request) bool { return r.Method == http.MethodPut }}
}

// applyFaults returns false if the request got its answer here.
func (s *Server) applyFaults(w http.ResponseWriter, r *http.Request) bool {
	var active []Fault
	s.mu.Lock()
	for _, f := range s.faults {
		if f.Match != nil && !f.Match(r) {
			continue
		}
		f.count++
		if f.Every < 2 || f.count%f.Every == 0 {
			f.affected++
			active = append(active, *f)
		}
	}
	s.mu.Unlock()

	for _, f := range active {
		select {
		case <-time.After(f.Delay):
		case <-r.Context().Done():
			return false
		}
		if f.Cut {
			io.CopyN(io.Discard, r.Body, r.ContentLength/2)
			// This panic is the documented way to cut a connection.
			panic(http.ErrAbortHandler)
		}
		if f.Status != 0 {
			io.Copy(io.Discard, r.Body)
			code := "InternalError"
			if f.Status == http.StatusServiceUnavailable {
				code = "SlowDown"
				w.Header().Set("Retry-After", "1")
			}
			if f.Code != "" {
				code = f.Code
			}
			fail(w, f.Status, code)
			return false
		}
	}
	return true
}
