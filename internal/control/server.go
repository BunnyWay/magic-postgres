package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

const (
	maxRequest = 1 << 10
	maxAnswer  = 64 << 10
	// maxParallel limits the commands that run. The next ones wait shortly.
	maxParallel = 4
)

// limits are the longest times for one connection. Together they are shorter
// than askTimeout.
type limits struct {
	// place is for a client that waits for a free place.
	place, read, answer, webhook, write time.Duration
}

var normal = limits{place: time.Second, read: 2 * time.Second, answer: 5 * time.Second, webhook: 30 * time.Second, write: 2 * time.Second}

type request struct {
	Command Command `json:"command"`
}

// Server answers the administrator.
type Server struct {
	// Failed receives an error of the service. The error can have a secret, so
	// the caller must check it before it goes into the log. It can be nil. Set it
	// before Run.
	Failed func(Command, error)

	service Service
	socket  *socket
	limits  limits
	places  chan struct{}
	webhook sync.Mutex
}

// Listen makes the socket ready in its own folder, for example
// /run/magic-postgres/control. Call Run or Close after it.
func Listen(folder string, service Service) (*Server, error) {
	s, err := listen(folder)
	if err != nil {
		return nil, err
	}
	return &Server{service: service, socket: s, limits: normal, places: make(chan struct{}, maxParallel)}, nil
}

// Close deletes the socket. It is only necessary without Run.
func (s *Server) Close() error { return s.socket.Close() }

// Run answers until the context ends. It never waits for a service that ignores
// its context. A client that does not read can delay the end by 2 seconds.
func (s *Server) Run(ctx context.Context) {
	defer s.Close()
	defer context.AfterFunc(ctx, func() { s.Close() })()
	var open sync.WaitGroup
	defer open.Wait()
	for {
		c, err := s.socket.Accept()
		switch {
		case errors.Is(err, net.ErrClosed):
			return
		case err != nil:
			// For example, too many open files.
			sleep(ctx, s.limits.place)
		case s.place(ctx):
			open.Go(func() { s.serve(ctx, c) })
		default:
			s.send(c, Answer{Problem: s.ended(ctx, ProblemBusy)})
			c.Close()
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

func (s *Server) place(ctx context.Context) bool {
	select {
	case s.places <- struct{}{}:
		return true
	case <-ctx.Done():
	case <-time.After(s.limits.place):
	}
	return false
}

// ended returns the problem, or the end of the server as the reason for it.
func (s *Server) ended(ctx context.Context, p Problem) Problem {
	if ctx.Err() != nil {
		return ProblemStopping
	}
	return p
}

// serve reads one request, and answers it.
func (s *Server) serve(ctx context.Context, c net.Conn) {
	var work sync.WaitGroup
	defer func() {
		c.Close()
		// A service that ignores its context keeps its place.
		go func() {
			work.Wait()
			<-s.places
		}()
	}()
	c.SetReadDeadline(time.Now().Add(s.limits.read))
	defer context.AfterFunc(ctx, func() { c.SetReadDeadline(time.Unix(1, 0)) })()

	r := bufio.NewReaderSize(c, maxRequest)
	var q request
	err := receive(r, &q)
	command, ok := Parse([]string{string(q.Command)})
	if err != nil || !ok || r.Buffered() > 0 {
		s.send(c, Answer{Problem: s.ended(ctx, ProblemRequest)})
		return
	}

	limit := s.limits.answer
	if command == CommandWebhook {
		limit = s.limits.webhook
	}
	running, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	c.SetReadDeadline(time.Time{})
	go func() {
		// The client sends nothing more, so this ends only when it leaves, or when
		// the connection closes.
		r.ReadByte()
		cancel()
	}()
	done := make(chan Answer, 1)
	work.Go(func() { done <- s.do(running, command) })
	var a Answer
	select {
	case a = <-done:
	case <-running.Done():
		a.Problem = ProblemTimeout
	}
	if a.Problem != "" && running.Err() != nil {
		a.Problem = s.ended(ctx, ProblemTimeout)
	}
	s.send(c, a)
}

// do asks the service. A problem of the service must not stop the database, so
// a panic is only an error here.
func (s *Server) do(ctx context.Context, c Command) (a Answer) {
	var err error
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("control: panic: %v", p)
		}
		if err == nil {
			return
		}
		a = Answer{Problem: ProblemFailed}
		if s.Failed != nil && ctx.Err() == nil {
			s.Failed(c, err)
		}
	}()
	switch c {
	case CommandStatus:
		var status Status
		status, err = s.service.Status(ctx)
		if status.Taken.IsZero() {
			status.Taken = Moment{time.Now()}
		}
		a.Status = &status
	case CommandBackup:
		a.Backup, err = s.service.RequestBackup(ctx)
	case CommandWebhook:
		if !s.webhook.TryLock() {
			return Answer{Problem: ProblemBusy}
		}
		defer s.webhook.Unlock()
		var w Webhook
		w, err = s.service.TestWebhook(ctx)
		a.Webhook = &w
	}
	if err == nil {
		err = a.check(c)
	}
	return a
}

func (s *Server) send(c net.Conn, a Answer) {
	content, err := json.Marshal(a)
	if err != nil || len(content) >= maxAnswer {
		content = []byte(`{"problem":"` + string(ProblemFailed) + `"}`)
	}
	c.SetWriteDeadline(time.Now().Add(s.limits.write))
	// If the client left, nobody needs the answer.
	c.Write(append(content, '\n'))
}

// receive reads one line with one JSON value. The buffer of the reader limits
// the line. A field that is not known is an error.
func receive(r *bufio.Reader, v any) error {
	line, err := r.ReadSlice('\n')
	if err != nil {
		return err
	}
	d := json.NewDecoder(bytes.NewReader(line))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errAnswer
	}
	return nil
}
