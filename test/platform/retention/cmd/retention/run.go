package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	drill "github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/retention"
)

// allowance is a careful guess for one run: some MB for some minutes.
const allowance = 1.0

var digest = regexp.MustCompile(`^([a-z0-9][A-Za-z0-9._/:-]*@)?sha256:[0-9a-f]{64}\z`)

// repeats is how often each behaviour test runs. Some of them look for a race.
const repeats = 10

// behaviour has the tests of test/s3 that can use a real zone.
var behaviour = []string{"TestWriteReadDelete", "TestDamagedUploadIsRefused", "TestList", "TestEmptyFolderStays",
	"TestDeleteMany", "TestUploadInParts", "TestConditionalWriteIsNoLock", "TestWrongKey"}

// result is one of the needs R2 to R5.
type result struct {
	Result string `json:"result"`
	Detail string `json:"detail"`
}

// report is the evidence. It has no secret.
type report struct {
	Result string `json:"result"`
	// Revision is the code of the deletion. Image has only the backup tool, the archive
	// command, and Postgres.
	Revision  string            `json:"revision"`
	Changed   bool              `json:"uncommitted_changes"`
	Image     string            `json:"image"`
	ImageID   string            `json:"image_id"`
	Encrypted bool              `json:"encrypted"`
	Began     time.Time         `json:"began"`
	Ended     time.Time         `json:"ended"`
	Needs     map[string]result `json:"needs"`
	Behaviour map[string]string `json:"behaviour"`
	Live      retention.Live    `json:"live"`
	Zone      retention.Book    `json:"zone"`
	// Ready is how long S3 did not know the new zone.
	Ready     float64  `json:"zone_ready_seconds"`
	Outside   float64  `json:"outside_usd"`
	Allowance float64  `json:"allowance_usd"`
	Problems  []string `json:"problems"`
}

type live struct {
	sandbox retention.Sandbox
	repo    string
	image   string
	// encrypted gives the fixture an invented passphrase.
	encrypted bool
	outside   float64
	out       io.Writer
	r         report
	key       string
	zone      *retention.Zone
}

// check refuses everything that is wrong before the first change.
func (l *live) check() error {
	switch {
	case l.image != "" && !digest.MatchString(l.image):
		return errors.New("-image needs a digest")
	case !(l.outside >= 0 && l.outside+allowance <= platform.TotalLimit):
		return fmt.Errorf("-outside-usd must be the sum of all other runs, and %d at most with this run", platform.TotalLimit)
	case !filepath.IsAbs(l.sandbox.Dir) || l.sandbox.Profile == "":
		return errors.New("-dir needs an absolute path, and -profile is necessary")
	}
	// The CLI looks for these files also in the folders above.
	for up := filepath.Dir(l.sandbox.Dir); ; up = filepath.Dir(up) {
		for _, name := range []string{".git", ".env", ".bunny", "bunny.jsonc"} {
			if _, err := os.Lstat(filepath.Join(up, name)); !os.IsNotExist(err) {
				return fmt.Errorf("the folder of the run is below a folder with %s", name)
			}
		}
		if up == filepath.Dir(up) {
			return nil
		}
	}
}

// run does one complete run. The zone goes also after an error, a time limit, or a signal.
func (l *live) run(ctx context.Context) (err error) {
	if err := l.check(); err != nil {
		return err
	}
	dir := l.sandbox.Dir
	if err := errors.Join(os.Mkdir(dir, 0o700), os.Mkdir(filepath.Join(dir, "empty"), 0o700), os.Mkdir(filepath.Join(dir, "evidence"), 0o700)); err != nil {
		return err
	}
	l.r = report{Image: l.image, Encrypted: l.encrypted, Began: time.Now().UTC(), Outside: l.outside, Allowance: allowance, Needs: map[string]result{}, Behaviour: map[string]string{}}
	for _, id := range []string{"R2", "R3", "R4", "R5"} {
		l.r.Needs[id] = result{"not run", ""}
	}
	ctx, cancel := context.WithTimeout(ctx, l.sandbox.Time.Work)
	defer cancel()
	defer func() {
		left := l.sandbox.Remove(ctx)
		b := l.sandbox.Book
		l.r.Zone = b
		if left == nil && len(b.Absent) > 0 && b.ID != "" {
			l.r.Needs["R2"] = result{"pass", fmt.Sprintf("zone %s with the ID %s: %d lists one after the other have neither", b.Name, b.ID, len(b.Absent))}
		} else if !b.Began.IsZero() {
			l.r.Needs["R2"] = result{"fail", "no proof that a known ID is gone"}
		}
		err = errors.Join(err, left)
		l.r.Result, l.r.Ended = "pass", time.Now().UTC()
		for _, n := range l.r.Needs {
			if n.Result != "pass" {
				l.r.Result = "fail"
			}
		}
		if err != nil {
			l.r.Result, l.r.Problems = "fail", strings.Split(err.Error(), "\n")
		} else if l.r.Result != "pass" {
			err = errors.New("one of R2 to R5 did not pass")
		}
		err = errors.Join(err, l.keep())
	}()
	if err := l.prepare(ctx); err != nil {
		return err
	}
	if l.key, err = l.sandbox.Create(ctx); err != nil {
		return err
	}
	if l.zone, err = retention.Bunny(l.sandbox.Book.Name, l.key); err != nil {
		return err
	}
	ready, err := l.zone.Ready(ctx, l.sandbox.Time.Ready, 2*time.Second)
	if err != nil {
		return err
	}
	l.r.Ready = ready.Seconds()
	fmt.Fprintf(l.out, "# S3 knows the new zone after %.0f seconds\n", l.r.Ready)
	// A difference between Bunny and the stand-in does not stop the second part: the gate
	// protects the kept files, and the comparison finds the effect.
	return errors.Join(l.behaviour(ctx), l.fixture(ctx))
}

func (l *live) keep() error {
	text, err := json.Marshal(l.r, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	if l.key != "" && bytes.Contains(text, []byte(l.key)) {
		return errors.New("the password is in the evidence, so nothing is saved")
	}
	return os.WriteFile(filepath.Join(l.sandbox.Dir, "evidence", "summary.json"), text, 0o600)
}

// prepare finds the code and the image before the zone costs money.
func (l *live) prepare(ctx context.Context) error {
	output := func(name string, args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = l.repo
		out, err := cmd.Output()
		if err != nil {
			err = fmt.Errorf("%s %s: %w", name, args[0], err)
		}
		return strings.TrimSpace(string(out)), err
	}
	var err error
	if l.r.Revision, err = output("git", "rev-parse", "HEAD"); err != nil {
		return err
	}
	changes, err := output("git", "status", "--porcelain")
	if err != nil {
		return err
	}
	l.r.Changed = changes != ""
	if l.image == "" {
		fmt.Fprintln(l.out, "# Build the image of this repository")
		l.r.Image = "built from the revision"
		l.r.ImageID, err = output("docker", "build", "-q", "--label", "magic-postgres-test", ".")
		return err
	}
	if _, err := output("docker", "image", "inspect", l.image); err != nil {
		if _, err := output("docker", "pull", "-q", l.image); err != nil {
			return err
		}
	}
	l.r.ImageID, err = output("docker", "image", "inspect", "-f", "{{.Id}}", l.image)
	return err
}

// behaviour runs the tests of test/s3 in the zone, and removes their files.
func (l *live) behaviour(ctx context.Context) error {
	fmt.Fprintln(l.out, "# R4: behaviour tests of test/s3")
	text, err := l.test(ctx, "behaviour.log", repeats, 10*time.Minute, "./test/s3", "^("+strings.Join(behaviour, "|")+")$")
	passed := 0
	for _, name := range behaviour {
		n := strings.Count(text, "\n--- PASS: "+name+" ")
		l.r.Behaviour[name] = fmt.Sprintf("%d of %d", n, repeats)
		if n == repeats {
			passed++
		}
	}
	left := l.zone.RemoveBehaviour(ctx)
	l.need("R4", err == nil && left == nil && passed == len(behaviour),
		fmt.Sprintf("%d of %d tests pass %d times, and their files are gone: %v", passed, len(behaviour), repeats, left == nil))
	return errors.Join(err, left)
}

// fixture runs TestLive, and reads its result.
func (l *live) fixture(ctx context.Context) error {
	fmt.Fprintln(l.out, "# R3 and R5: fixture, interruption, next deletion, and restores")
	file := filepath.Join(l.sandbox.Dir, "evidence", "live.json")
	env := []string{"RETENTION_LIVE=" + file, "RETENTION_TEST_IMAGE=" + l.r.ImageID}
	if l.encrypted {
		env = append(env, "RETENTION_ENCRYPTED=1")
	}
	_, err := l.test(ctx, "live.log", 1, time.Hour, "./test/platform/retention", "^TestLive$", env...)
	text, readErr := os.ReadFile(file)
	if readErr == nil {
		readErr = json.Unmarshal(text, &l.r.Live)
	}
	requests, passed := 0, 0
	for _, p := range l.r.Live.Points {
		requests += p.Requests[0] + p.Requests[1]
		if p.Passed && len(p.Restored) == 6 {
			passed++
		}
	}
	l.need("R3", l.r.Live.GateRefuses && requests > 0, fmt.Sprintf("the gate refused to delete a kept file, and got %d requests to delete old files", requests))
	l.need("R5", err == nil && readErr == nil && passed == 2, fmt.Sprintf("%d of 2 points pass, each with 6 restores and an empty zone", passed))
	return errors.Join(err, readErr)
}

func (l *live) need(id string, pass bool, detail string) {
	l.r.Needs[id] = result{map[bool]string{true: "pass", false: "fail"}[pass], detail}
	fmt.Fprintf(l.out, "%s %s: %s\n", id, l.r.Needs[id].Result, detail)
}

// test starts Go tests with the password in the environment. It removes the password from
// their output, and saves the rest.
func (l *live) test(ctx context.Context, log string, count int, limit time.Duration, pkg, run string, env ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "go", "test", fmt.Sprintf("-count=%d", count), "-v", "-timeout="+limit.String(), "-run="+run, pkg)
	cmd.Dir = l.repo
	cmd.Env = append(os.Environ(), append(env, "BUNNY_S3_ENDPOINT="+retention.Host, "BUNNY_S3_ZONE="+l.sandbox.Book.Name, "BUNNY_S3_KEY="+l.key)...)
	// The end of ctx stops the whole group, so no test uses the zone during its removal.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	reader, writer := io.Pipe()
	cmd.Stdout, cmd.Stderr = writer, writer
	var text strings.Builder
	text.WriteString("\n")
	done := make(chan error, 1)
	go func() {
		lines := bufio.NewScanner(reader)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			line := strings.ReplaceAll(lines.Text(), l.key, "[removed]")
			fmt.Fprintln(&text, line)
			fmt.Fprintln(l.out, line)
		}
		reader.CloseWithError(lines.Err())
		done <- lines.Err()
	}()
	err := cmd.Run()
	writer.Close()
	err = cmp.Or(err, <-done)
	if err != nil {
		err = fmt.Errorf("%s: %w", pkg, err)
	}
	return text.String(), errors.Join(err, os.WriteFile(filepath.Join(l.sandbox.Dir, "evidence", log), []byte(text.String()), 0o600))
}

func sandbox(cli drill.Process, profile, dir string, out io.Writer) retention.Sandbox {
	return retention.Sandbox{CLI: cli, Time: drill.Normal, Shape: drill.Recorded, Profile: profile, Dir: dir,
		Log: func(text string) { fmt.Fprintln(out, text) }}
}
