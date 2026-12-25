// Command harness runs the restore engine with the real pgBackRest and the real
// Postgres. The tests copy it into the reference image.
//
//	harness SETUP.json
//
// It is not the start of the image. It has a local file as the receipt, and an
// owner that always agrees. It is also the operator, who approves each request
// for its own volume. The result is one line of JSON.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/restore"
)

// Setup is one restore.
type Setup struct {
	Own, Source  restore.Place
	OwnConfig    string
	SourceConfig string
	Request      restore.Request
	Patience     time.Duration
	// Pause replaces the time between two looks at a gap.
	Pause time.Duration
	// Change makes the plan wrong, after the engine made it.
	Change struct {
		Timeline uint32
		// Damaged takes a backup with damaged pages, and permits the tool to only
		// warn about them.
		Damaged bool
	}
}

// Report is what the test reads.
type Report struct {
	Error, Reason string
	// Cause has the text of the tools.
	Cause    string
	Result   restore.Result
	Evidence restore.Evidence
	// Files are the change files that Postgres received, in this order.
	Files []string
	// Data tells if the database has its name.
	Data bool
	// Left are the processes that still run.
	Left string
	// Seconds is the time of the replay.
	Seconds float64
}

const (
	root = "/var/lib/postgresql"
	data = root + "/19/docker"
)

func main() {
	var s Setup
	content, err := os.ReadFile(os.Args[1])
	if err == nil {
		err = json.Unmarshal(content, &s)
	}
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	r := run(ctx, s)
	line, _ := json.Marshal(r)
	fmt.Printf("REPORT %s\n", line)
	if r.Error != "" {
		os.Exit(1)
	}
}

func run(ctx context.Context, s Setup) (r Report) {
	u, err := user.Lookup("postgres")
	if err != nil {
		panic(err)
	}
	uid, _ := strconv.Atoi(u.Uid)
	gid, _ := strconv.Atoi(u.Gid)
	command := func(ctx context.Context, name string, args ...string) *exec.Cmd {
		for i, a := range args {
			if s.Change.Damaged && a == "--checksum-page-error" {
				args[i] = "--no-checksum-page-error"
			}
		}
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env, cmd.Dir = []string{"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8"}, "/"
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}}
		return cmd
	}
	own := func(path string) error { return os.Lchown(path, uid, gid) }

	catalog := func(p restore.Place, config string) restore.Repository {
		if config == "" {
			return nil
		}
		return changed{s, restore.Catalog{Where: p, Stanza: backup.Stanza, Judge: s.judge, Run: func(ctx context.Context, args ...string) restore.Answer {
			cmd := command(ctx, "pgbackrest", append([]string{"--config=" + config, "--stanza=" + backup.Stanza, "--io-timeout=5"}, args...)...)
			var out, text bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &text
			err := cmd.Run()
			a := restore.Answer{Stdout: out.Bytes(), Stderr: text.Bytes()}
			if err != nil {
				a.Exit = max(cmd.ProcessState.ExitCode(), 1)
			}
			return a
		}}}
	}
	from := s.SourceConfig
	if from == "" {
		from = s.OwnConfig
	}
	b := restore.Backrest{Config: from, Stanza: backup.Stanza, Command: command, Every: time.Second}
	replay := &watched{r: &r, change: s.Change.Timeline, inner: restore.Private{Tool: b, Own: own, User: "postgres", Run: "/run/restore", Patience: s.Patience, Log: os.Stderr}}
	_ = os.MkdirAll("/run/restore", 0o755)
	e := &restore.Engine{
		Volume: restore.Volume{Root: root, Data: data, Own: own}, Major: "19", App: "app-1", AutoRestore: true,
		Own: catalog(s.Own, s.OwnConfig), Receipts: local{s.Own}, Owner: always{},
		Tool: tool{b, s.Change.Timeline}, Postgres: replay,
		Report: func(p restore.Progress) { fmt.Fprintf(os.Stderr, "PROGRESS %s %d/%d\n", p.Phase, p.Done, p.Total) }, Every: time.Second,
	}
	e.OnGap = func(g restore.Gap) { fmt.Fprintf(os.Stderr, "GAP %s\n", g.Missing) }
	if s.Pause > 0 {
		e.Pause = func(ctx context.Context, _ time.Duration) error { time.Sleep(s.Pause); return ctx.Err() }
	}
	if s.SourceConfig != "" {
		e.Source = catalog(s.Source, s.SourceConfig)
	}
	approval, _, err := e.Offer(ctx, s.Request)
	if err == nil {
		s.Request.Approval = &approval
		r.Result, err = e.Run(ctx, s.Request)
	}
	if err != nil {
		r.Error = err.Error()
		var p *restore.Problem
		if errors.As(err, &p) {
			r.Reason, r.Cause = string(p.Reason), fmt.Sprint(p.Err)
		}
	}
	_, missing := os.Stat(filepath.Join(data, "PG_VERSION"))
	r.Data = missing == nil
	left, _ := exec.Command("bash", "-c", `for p in /proc/[0-9]*; do c=$(tr '\0' ' ' < $p/cmdline 2>/dev/null); case "$c" in postgres*|pgbackrest*) echo "$c";; esac; done`).Output()
	r.Left = string(left)
	return r
}

// judge uses the rules of the backup package.
func (s Setup) judge(info, files restore.Answer) (restore.State, map[string]bool) {
	output := func(a restore.Answer) backup.Output {
		return backup.Output{Exit: a.Exit, Stdout: a.Stdout, Stderr: a.Stderr}
	}
	r := backup.Inspect(output(info), "", output(files), backup.Want{Major: "19"})
	good := map[string]bool{}
	for _, b := range r.Backups {
		good[b.Label] = b.Good()
	}
	switch r.State {
	case backup.Empty:
		return restore.Empty, nil
	case backup.Usable:
		return restore.Usable, good
	case backup.Incomplete:
		if s.Change.Damaged {
			for label := range good {
				good[label] = true
			}
			return restore.Usable, good
		}
	case backup.Unknown:
		return restore.Unknown, nil
	}
	return restore.Unclear, nil
}

// changed is what the engine sees in S3.
type changed struct {
	setup Setup
	restore.Repository
}

func (c changed) Describe(ctx context.Context, label string) (restore.Contents, error) {
	if c.setup.Change.Damaged {
		return restore.Contents{Label: label, Size: 1 << 20}, nil
	}
	return c.Repository.Describe(ctx, label)
}

// tool can follow a different timeline than the plan of the engine.
type tool struct {
	restore.Backrest
	timeline uint32
}

func (t tool) Restore(ctx context.Context, p restore.Plan, folder string, report func(done, total int64)) error {
	if t.timeline != 0 {
		p.Timeline = t.timeline
	}
	return t.Backrest.Restore(ctx, p, folder, report)
}

type watched struct {
	inner  restore.Private
	r      *Report
	change uint32
}

func (w *watched) Replay(ctx context.Context, p restore.Plan, folder string, report func(done, total int64)) (restore.Evidence, error) {
	began := time.Now()
	w.inner.OnFile = func(name string) { w.r.Files = append(w.r.Files, name) }
	e, err := w.inner.Replay(ctx, p, folder, report)
	w.r.Evidence, w.r.Seconds = e, time.Since(began).Seconds()
	return e, err
}

type always struct{}

func (always) Check(context.Context) error { return nil }

// local keeps the receipt in a file on the volume.
type local struct{ place restore.Place }

const receipt = root + "/receipt.json"

func (l local) Place() restore.Place                 { return l.place }
func (l local) Read(context.Context) ([]byte, error) { return os.ReadFile(receipt) }
func (l local) Write(_ context.Context, content []byte) error {
	return os.WriteFile(receipt, content, 0o600)
}
