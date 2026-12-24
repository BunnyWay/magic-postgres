package control

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fake is a service without a database, S3, or network.
type fake struct {
	status  func(context.Context) (Status, error)
	webhook func(context.Context) (Webhook, error)
	trigger Trigger
	asked   atomic.Int32
	tested  atomic.Int32
}

func (f *fake) Status(ctx context.Context) (Status, error) {
	if f.status != nil {
		return f.status(ctx)
	}
	return healthy(), nil
}

func (f *fake) RequestBackup(context.Context) (Backup, error) {
	f.asked.Add(1)
	return f.trigger.Ask(), nil
}

func (f *fake) TestWebhook(ctx context.Context) (Webhook, error) {
	f.tested.Add(1)
	if f.webhook != nil {
		return f.webhook(ctx)
	}
	return Webhook{State: WebhookDelivered, Status: 204}, nil
}

// running starts a server. The answer stops it, and waits for its end.
func running(t *testing.T, f Service, change func(*Server)) (folder string, stop func()) {
	t.Helper()
	folder = place(t)
	s, err := Listen(folder, f)
	must(t, err)
	if change != nil {
		change(s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	stop = func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("the server does not stop")
		}
	}
	t.Cleanup(stop)
	return folder, stop
}

func dial(t *testing.T, folder string) net.Conn {
	t.Helper()
	c, err := net.Dial("unix", filepath.Join(folder, socketFile))
	must(t, err)
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	return c
}

func raw(t *testing.T, folder, request string) string {
	t.Helper()
	c := dial(t, folder)
	// The server can refuse before it reads everything.
	io.WriteString(c, request)
	answer, _ := bufio.NewReader(c).ReadString('\n')
	return strings.TrimSpace(answer)
}

func TestCommands(t *testing.T) {
	f := &fake{}
	folder, _ := running(t, f, nil)
	ctx := context.Background()

	a, err := Ask(ctx, folder, CommandStatus)
	must(t, err)
	if a.Status == nil || a.Status.Protection() != Protected || a.Status.Oldest.Backup != label {
		t.Errorf("%+v", a.Status)
	}
	for i, want := range []Backup{BackupAccepted, BackupWaiting} {
		if a, err := Ask(ctx, folder, CommandBackup); err != nil || a.Backup != want {
			t.Errorf("request %d: %+v, %v", i, a, err)
		}
	}
	if !f.trigger.Take() || f.trigger.Take() {
		t.Error("two requests must give one backup")
	}
	if f.tested.Load() != 0 {
		t.Error("only the test may call the webhook")
	}
	if a, err := Ask(ctx, folder, CommandWebhook); err != nil || a.Webhook == nil || a.Webhook.Status != 204 || f.tested.Load() != 1 {
		t.Errorf("%+v, %v", a, err)
	}
}

func TestParse(t *testing.T) {
	for text, want := range map[string]bool{
		"status": true, "backup now": true, "test webhook": true,
		"": false, "backup": false, "test": false, "Status": false, "status now": false, "backup now --force": false, "postgres": false,
	} {
		if _, ok := Parse(strings.Fields(text)); ok != want {
			t.Errorf("%q: %t", text, ok)
		}
	}
}

func TestWrongRequests(t *testing.T) {
	f := &fake{}
	folder, _ := running(t, f, nil)
	for name, request := range map[string]string{
		"a different command": `{"command":"stop"}`,
		"no command":          `{}`,
		"null":                `null`,
		"not JSON":            `status`,
		"nothing":             ``,
		"an option":           `{"command":"backup now","type":"full"}`,
		"two values":          `{"command":"backup now"}{"command":"backup now"}`,
		"two requests":        "{\"command\":\"backup now\"}\n{\"command\":\"backup now\"}",
		"too long":            `{"command":"` + strings.Repeat("x", 2*maxRequest) + `"}`,
		"too long, spaces":    strings.Repeat(" ", maxRequest) + `{"command":"backup now"}`,
	} {
		if got := raw(t, folder, request+"\n"); got != `{"problem":"wrong_request"}` {
			t.Errorf("%s: %q", name, got)
		}
	}
	if f.asked.Load() != 0 {
		t.Error("a wrong request had an effect")
	}
}

func TestSilentClient(t *testing.T) {
	folder, _ := running(t, &fake{}, func(s *Server) { s.limits.read = 20 * time.Millisecond })
	for _, part := range []string{"", `{"command":"status"}`} {
		// Without the end of the line, the request is not complete.
		if got := raw(t, folder, part); got != `{"problem":"wrong_request"}` {
			t.Errorf("%q: %q", part, got)
		}
	}
}

func TestErrorsStayInside(t *testing.T) {
	secret := errors.New("the key is SECRET")
	for name, f := range map[string]*fake{
		"an error": {status: func(context.Context) (Status, error) { return Status{}, secret }},
		"a panic":  {status: func(context.Context) (Status, error) { panic(secret) }},
		"a wrong text": {status: func(context.Context) (Status, error) {
			s := healthy()
			s.Postgres = "SECRET"
			return s, nil
		}},
	} {
		var failed atomic.Int32
		folder, stop := running(t, f, func(s *Server) {
			s.Failed = func(c Command, err error) {
				if c == CommandStatus && err != nil {
					failed.Add(1)
				}
			}
		})
		if got := raw(t, folder, `{"command":"status"}`+"\n"); got != `{"problem":"failed"}` {
			t.Errorf("%s: %q", name, got)
		}
		if _, err := Ask(context.Background(), folder, CommandStatus); !errors.Is(err, ProblemFailed) {
			t.Errorf("%s: %v", name, err)
		}
		if failed.Load() != 2 {
			t.Errorf("%s: the caller got %d errors", name, failed.Load())
		}
		stop()
	}
}

func TestClientLeaves(t *testing.T) {
	started, ended := make(chan struct{}), make(chan struct{})
	folder, _ := running(t, &fake{status: func(ctx context.Context) (Status, error) {
		close(started)
		<-ctx.Done()
		close(ended)
		return Status{}, ctx.Err()
	}}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-started
		cancel()
	}()
	if _, err := Ask(ctx, folder, CommandStatus); !errors.Is(err, context.Canceled) {
		t.Errorf("the client got %v", err)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the command continues without a client")
	}
}

// A service that ignores its context keeps its place, but it blocks neither
// the client nor the stop of the server.
func TestServiceHangs(t *testing.T) {
	block := make(chan struct{})
	defer close(block)
	folder, stop := running(t, &fake{status: func(context.Context) (Status, error) {
		<-block
		return healthy(), nil
	}}, func(s *Server) { s.limits.answer, s.limits.place = 20*time.Millisecond, 20*time.Millisecond })
	for range maxParallel {
		if _, err := Ask(context.Background(), folder, CommandStatus); !errors.Is(err, ProblemTimeout) {
			t.Fatal(err)
		}
	}
	if _, err := Ask(context.Background(), folder, CommandBackup); !errors.Is(err, ProblemBusy) {
		t.Errorf("there is no limit: %v", err)
	}
	stop()
}

func TestServerStops(t *testing.T) {
	started := make(chan struct{})
	folder, stop := running(t, &fake{status: func(ctx context.Context) (Status, error) {
		close(started)
		<-ctx.Done()
		return Status{}, ctx.Err()
	}}, nil)
	silent := dial(t, folder)
	result := make(chan error, 1)
	go func() {
		_, err := Ask(context.Background(), folder, CommandStatus)
		result <- err
	}()
	<-started
	stop()
	if err := <-result; !errors.Is(err, ProblemStopping) {
		t.Errorf("the client got %v", err)
	}
	if got, _ := io.ReadAll(silent); string(got) != `{"problem":"stopping"}`+"\n" {
		t.Errorf("the silent client got %q", got)
	}
	if _, err := Ask(context.Background(), folder, CommandStatus); !errors.Is(err, ErrNotRunning) {
		t.Errorf("after the stop: %v", err)
	}
}

func TestOneWebhookTest(t *testing.T) {
	started, block := make(chan struct{}), make(chan struct{})
	f := &fake{webhook: func(context.Context) (Webhook, error) {
		close(started)
		<-block
		return Webhook{State: WebhookFailed, Cause: CauseSlow}, nil
	}}
	folder, _ := running(t, f, nil)
	result := make(chan error, 1)
	go func() {
		a, err := Ask(context.Background(), folder, CommandWebhook)
		if err == nil && a.Webhook.Cause != CauseSlow {
			err = errors.New("the cause is missing")
		}
		result <- err
	}()
	<-started
	if _, err := Ask(context.Background(), folder, CommandWebhook); !errors.Is(err, ProblemBusy) {
		t.Errorf("the second test got %v", err)
	}
	if _, err := Ask(context.Background(), folder, CommandStatus); err != nil {
		t.Errorf("the status waits for the webhook: %v", err)
	}
	close(block)
	must(t, <-result)
	if f.tested.Load() != 1 {
		t.Errorf("%d tests", f.tested.Load())
	}
}

func TestNotRunning(t *testing.T) {
	if _, err := Ask(context.Background(), place(t), CommandStatus); !errors.Is(err, ErrNotRunning) {
		t.Error(err)
	}
}

func TestParallel(t *testing.T) {
	var now, most atomic.Int32
	f := &fake{status: func(context.Context) (Status, error) {
		n := now.Add(1)
		defer now.Add(-1)
		for m := most.Load(); n > m && !most.CompareAndSwap(m, n); m = most.Load() {
		}
		time.Sleep(time.Millisecond)
		return healthy(), nil
	}}
	// The race detector is slow, so no request may lose its place here.
	folder, _ := running(t, f, func(s *Server) { s.limits.place = 10 * time.Second })
	var backups, accepted atomic.Int32
	var all sync.WaitGroup
	for range 8 {
		all.Go(func() {
			for range 25 {
				if _, err := Ask(context.Background(), folder, CommandStatus); err != nil {
					t.Error(err)
				}
				a, err := Ask(context.Background(), folder, CommandBackup)
				if err != nil {
					t.Error(err)
				}
				if a.Backup == BackupAccepted {
					accepted.Add(1)
				}
				if f.trigger.Take() {
					backups.Add(1)
				}
			}
		})
	}
	all.Wait()
	if f.trigger.Take() {
		backups.Add(1)
	}
	if backups.Load() != accepted.Load() || accepted.Load() == 0 {
		t.Errorf("%d backups for %d accepted requests", backups.Load(), accepted.Load())
	}
	if most.Load() > maxParallel {
		t.Errorf("%d commands ran in parallel", most.Load())
	}
}

func TestAnswerFits(t *testing.T) {
	s := healthy()
	for name, a := range map[string]Answer{
		"nothing":        {},
		"a wrong part":   {Backup: BackupAccepted},
		"two parts":      {Status: &s, Backup: BackupAccepted},
		"a wrong status": {Status: &Status{Owner: "SECRET"}},
	} {
		if a.check(CommandStatus) == nil {
			t.Errorf("%s fits", name)
		}
	}
	for _, b := range []Backup{BackupAccepted, BackupWaiting, BackupRunning, BackupOff, BackupTooSoon, BackupNotReady} {
		if err := (Answer{Backup: b}).check(CommandBackup); err != nil {
			t.Errorf("%s does not fit", b)
		}
	}
	if err := (Answer{Backup: "SECRET"}).check(CommandBackup); err == nil {
		t.Error("each text is an answer")
	}
}
