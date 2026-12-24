package restore

import (
	"sync"
	"time"
)

// Phase is a long part of a restore.
type Phase string

const (
	Download Phase = "download"
	Replay   Phase = "replay"
)

// Progress is what a part really did, and not a guess.
type Progress struct {
	Phase Phase
	// Total is zero if nobody knows the end.
	Done, Total int64
	Elapsed     time.Duration
	// Left assumes the same speed until the end. It is zero if it is not known.
	Left time.Duration
}

// meter limits the reports. The numbers never go back, and never pass the end.
type meter struct {
	send  func(Progress)
	now   func() time.Time
	every time.Duration

	lock    sync.Mutex
	started int
	begin   time.Time
	last    time.Time
	state   Progress
}

func newMeter(send func(Progress), now func() time.Time, every time.Duration) *meter {
	if send == nil {
		send = func(Progress) {}
	}
	return &meter{send: send, now: now, every: every}
}

// phase begins a new part, and returns the function for its reports. Reports of
// an earlier part have no effect from now on.
func (m *meter) phase(p Phase) func(done, total int64) {
	m.lock.Lock()
	defer m.lock.Unlock()
	m.started++
	id := m.started
	m.begin = m.now()
	m.last, m.state = m.begin, Progress{Phase: p}
	m.send(m.state)
	return func(done, total int64) {
		m.lock.Lock()
		defer m.lock.Unlock()
		if id == m.started {
			m.report(done, total)
		}
	}
}

func (m *meter) report(done, total int64) {
	s := &m.state
	s.Total = max(s.Total, total)
	s.Done = max(s.Done, done)
	if s.Total > 0 {
		s.Done = min(s.Done, s.Total)
	}
	now := m.now()
	if now.Sub(m.last) < m.every {
		return
	}
	m.last = now
	s.Elapsed, s.Left = now.Sub(m.begin), 0
	if s.Done > 0 && s.Total > 0 {
		s.Left = time.Duration(float64(s.Elapsed) * float64(s.Total-s.Done) / float64(s.Done))
	}
	m.send(*s)
}
