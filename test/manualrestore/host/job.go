package host

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// A job is a step that is too long for one connection. A connection without output
// ended early on the platform, and its end proves nothing. So job.sh starts the step
// apart from the connection, and each later command is short.

// jobFile runs in both containers.
//
//go:embed job.sh
var jobFile []byte

const (
	jobName  = "job.sh"
	afterJob = "after-backup"
	// misses is how many failed looks one after the other end the wait.
	misses = 5
	// largeMisses is for the large run: after hours of work, 10 minutes without the
	// platform must not end it.
	largeMisses = 20
	// maxJobOutput is the limit for the output of a job in one command.
	maxJobOutput = 64 << 10
	// maxFullOutput is for 80 GB: 2388 chunks give 221 kB. The driver reads it in parts.
	// One part is below the 28 kB that arrived in one command.
	maxFullOutput = 512 << 10
	partLines     = 250
)

// modes are the jobs of the destination, in their order.
var modes = []string{"pitr", "latest"}

// jobLimits are the limits inside the container. They also apply if this driver
// dies. The SQL file waits up to 2 minutes for the last change file. recover.sh can
// use its limit of 10 minutes for the copy, and again for the replay.
var jobLimits = map[string]time.Duration{afterJob: 4 * time.Minute, modes[0]: 24 * time.Minute, modes[1]: 24 * time.Minute}

// limit returns the limit of a job. The large run has its own ones.
func (c Config) limit(job string) time.Duration {
	if limit := fullLimits[job]; c.full() && limit != 0 {
		return limit
	}
	if limit := lossLimits[job]; c.Loss != nil && limit != 0 {
		return limit
	}
	if limit := scaleLimits[job]; c.Scale != nil && limit != 0 {
		return limit
	}
	return jobLimits[job]
}

type jobState struct {
	state, end, code, sum, command string
	bytes                          int
}

var jobAnswer = regexp.MustCompile(`^(?:state=(absent|running|lost)|state=(ended)\nend=(exit|stopped|deadline|space)\ncode=([0-9]{1,3})\nbytes=([0-9]{1,6})\nsum=([0-9a-f]{64})\ncommand=([A-Za-z0-9 ./;=_-]{1,200}))\n\z`)

// job runs a step to its end, and returns its complete output. It starts the step one
// time at most: the ledger, the gate, and the folder in the container each refuse a
// second start. If the end is not proven, it stops the job.
func (d *Driver) job(ctx context.Context, r *Resource, name string, more ...string) (string, error) {
	if d.large == nil || !d.large.follows(r, name) {
		if err := d.begin(ctx, r, name, more...); err != nil {
			return "", err
		}
	}
	// After an unknown answer, only the folder of the job tells if it started.
	s, err := d.follow(ctx, r, name)
	if err != nil && d.suspended(ctx) {
		return "", err // The job goes on, and the next driver follows it.
	}
	if err != nil {
		return "", errors.Join(err, d.halt(ctx, r, name))
	}
	var out string
	err = d.steady(ctx, d.Time.Ready, "output of "+name, func() (_ bool, err error) {
		if out, err = d.output(ctx, r, name, s.bytes); err != nil {
			return false, err
		}
		if len(out) != s.bytes || fmt.Sprintf("%x", sha256.Sum256([]byte(out))) != s.sum {
			return false, platform.Plain("the output of " + name + " is not complete")
		}
		return true, nil
	})
	var why string
	switch {
	case s.end == "space":
		why = "the volume has too little free space, so the job " + name + " ended with the code " + s.code
	case s.end != "exit":
		why = "the job " + name + " did not end by itself: " + s.end + ", with the code " + s.code
	case s.code != "0":
		why = "the job " + name + " failed with the code " + s.code + ": " + d.cause(out)
	}
	if why != "" {
		err = errors.Join(platform.Plain(why+". Its command: "+s.command), err)
	}
	if err != nil {
		return "", jobError{err, s, out}
	}
	return out, nil
}

// cause returns the error text of a failed job. It shows only known forms, because each
// other line can have data or a secret. Of Postgres, it shows the code, and the text only if
// after-backup.sql has exactly this text.
func (d *Driver) cause(out string) string {
	if reason := d.verdict(out); reason != "" {
		return reason
	}
	if m := sqlState.FindStringSubmatch(out); m != nil {
		why := "the error of Postgres has the code " + m[1]
		if slices.Contains(d.raised, m[2]) {
			why += ": " + m[2]
		}
		return why
	}
	if m := programError.FindStringSubmatch(out); m != nil && !d.leaks(m[1]) {
		return m[1]
	}
	return fmt.Sprintf("no known error is in the %d bytes of its output that arrived", len(out))
}

// output reads the output of a job that ended. The caller compares its sum.
func (d *Driver) output(ctx context.Context, r *Resource, name string, bytes int) (string, error) {
	if bytes <= maxJobOutput {
		return d.inside(ctx, r, d.Time.Call, "output "+name, jobScript("output", name))
	}
	var out strings.Builder
	for n := 0; out.Len() < bytes; n++ {
		part, err := d.inside(ctx, r, d.Time.Call, fmt.Sprintf("output %s, part %d", name, n), partOutputScript(name, n))
		if err == nil && (part == "" || strings.Count(part, "\n") > partLines) {
			err = platform.Plain("a part of the output does not have the known form")
		}
		if err != nil {
			return "", err
		}
		out.WriteString(part)
	}
	return out.String(), nil
}

// sqlState is what psql shows of an error in a script. Only after-backup has a text.
var sqlState = regexp.MustCompile(`(?m)^psql:[^ ]+ (?:ERROR|FATAL|PANIC):  ([0-9A-Z]{5})(?:: (.*))?$`)

// raise is an error that a script of the drill defines.
var raise = regexp.MustCompile(`raise exception '([^'%]+)';`)

// programError is what Bash shows of an error in a script of the drill, and psql of an
// error of its connection.
var programError = regexp.MustCompile(`(?m)^(?:[^ :]*/)?((?:[a-z-]+\.sh: line [0-9]+|psql: error): [A-Za-z0-9 .,:'"/()_=-]{1,200})$`)

// begin starts a job. No error means that it perhaps started.
func (d *Driver) begin(ctx context.Context, r *Resource, name string, more ...string) error {
	if slices.Contains(r.Jobs, name) {
		return stop("the job " + name + " started before")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	r.Jobs = append(r.Jobs, name)
	if err := d.book.save(d.Dir); err != nil {
		return err
	}
	// The end of ctx does not cut the start, because it could still have an effect later.
	_, err := d.inside(context.WithoutCancel(ctx), r, d.Time.Call, "start "+name, startScript(d.Config, name, more...))
	if _, ok := errors.AsType[unknown](err); err != nil && !ok {
		return errors.Join(err, d.halt(ctx, r, name))
	}
	return nil
}

// jobError is the failure of a job with a proven end. out is raw: only failure reads
// it, and nothing may save or show it. The error has only the known forms of cause.
type jobError struct {
	error
	state jobState
	out   string
}

func (e jobError) Unwrap() error { return e.error }

// follow waits for the recorded end of a job.
func (d *Driver) follow(ctx context.Context, r *Resource, name string) (s jobState, err error) {
	// The container ends the job at its limit. The rest is for the last looks.
	err = d.steady(ctx, d.Config.limit(name)+2*time.Minute, "end of the job "+name, func() (_ bool, err error) {
		if s, err = d.look(ctx, r, name); err != nil {
			return false, err
		}
		switch s.state {
		case "absent":
			return false, stop("the job " + name + " did not start, and it must not start again")
		case "lost":
			return false, stop("the job " + name + " has no record of its end")
		case "running":
			if d.large != nil {
				return false, d.large.beat(ctx, r)
			}
		}
		return s.state == "ended", nil
	})
	return s, err
}

func (d *Driver) look(ctx context.Context, r *Resource, name string) (s jobState, err error) {
	out, err := d.inside(ctx, r, d.Time.Call, "status "+name, jobScript("status", name))
	if err != nil {
		return s, err
	}
	m := jobAnswer.FindStringSubmatch(out)
	if m == nil {
		return s, platform.Plain("the status of " + name + " does not have the known form")
	}
	n, _ := strconv.Atoi(m[5])
	if n > maxJobOutput && !d.Config.full() || n > maxFullOutput {
		return s, stop("the output of " + name + " is too long")
	}
	return jobState{state: m[1] + m[2], end: m[3], code: m[4], bytes: n, sum: m[6], command: m[7]}, nil
}

// halt stops a job, and waits until none of its processes runs. It also prevents a
// start that arrives late. The end of ctx does not stop it. The cleanup deletes the
// app in all cases, and this is the final stop.
func (d *Driver) halt(ctx context.Context, r *Resource, name string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*d.Time.Call)
	defer cancel()
	asked := false
	err := d.steady(ctx, 2*d.Time.Call, "stop of the job "+name, func() (bool, error) {
		if !asked {
			if _, err := d.inside(ctx, r, d.Time.Call, "stop "+name, jobScript("stop", name)); err != nil {
				return false, err
			}
			asked = true
		}
		s, err := d.look(ctx, r, name)
		return s.state == "ended" || s.state == "lost", err
	})
	if err != nil {
		return fmt.Errorf("the job %s can still run until its app is deleted: %w", name, err)
	}
	return nil
}

// steady is until, but it also ends after several failed looks.
func (d *Driver) steady(ctx context.Context, limit time.Duration, what string, look func() (bool, error)) error {
	bad, misses := 0, misses
	if d.large != nil {
		misses = largeMisses
	}
	return d.until(ctx, limit, what, func() (bool, error) {
		done, err := look()
		if err == nil {
			bad = 0
		} else if bad++; bad >= misses && ctx.Err() == nil {
			return false, fatal{Err: err}
		}
		return done, err
	})
}
