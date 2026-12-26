package host

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/rpo"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// The crash test is the same drill, with three differences. A writer runs until the
// source ends, the source ends with rpo.CrashScript and not cleanly, and the source is
// gone before the destination exists. The package rpo has the rules and the verdict.

const (
	// crashed is the word of the gate for the end of the source.
	crashed    = "crash"
	streamName = "stream.sql"
	// streamTime is the shortest life of the writer. It must live longer than the test.
	streamTime = 10 * time.Minute
	// longPause is a bit less than the longest pause that the checker accepts.
	longPause = 4 * time.Second
	// lastAnswers is how long the writer can end by itself after the crash. The mark in
	// the journal must come 5 seconds after the crash at most.
	lastAnswers = 2 * time.Second

	writerScript = "psql -X -U postgres -d postgres -f " + Inside + "/" + streamName
)

var lossLimits = map[string]time.Duration{loadJob: 10 * time.Minute, checkSourceJob: 5 * time.Minute, checkCopyJob: 10 * time.Minute}

// lossLayout is one chunk, so about 40 MB.
var lossLayout = scale.Layout{Version: scale.LayoutVersion, Seed: "magic", Chunks: 1}

// LossConfig returns the crash test for this specification, with a new name.
func LossConfig(s rpo.Spec) Config {
	s.Run = randomHex(4)
	return Config{Profile: s.Profile, Registry: s.Registry, Image: s.Image, GB: rpo.VolumeGB, Loss: &s}
}

func (c Config) checkLoss() error {
	s := *c.Loss
	problems := s.Check()
	if c.Profile != s.Profile || c.Registry != s.Registry || c.Image != s.Image || c.GB != rpo.VolumeGB || c.Scale != nil {
		problems = append(problems, "the apps do not fit the specification")
	}
	if len(problems) > 0 {
		return platform.Plain("the specification is refused:\n- " + strings.Join(problems, "\n- "))
	}
	return nil
}

func (c Config) lossPlan() string {
	return fmt.Sprintf("Crash test:\n- one order each %v. The orders run %v and %v more, and then Postgres ends without a warning\n- %v later, nothing may have changed. Then the source is removed\n"+
		"- time: %d minutes, and then %d for the cleanup\n- allowance: %.2f USD\n",
		c.Loss.Pause(), Normal.Write, c.Loss.Hold(), Normal.Settle, c.Loss.Minutes, c.Loss.Cleanup, c.Loss.Allowance)
}

// lossFiles returns the files of the package scale for one container.
func (c Config) lossFiles(source bool) (map[string][]byte, error) {
	check, err := scale.CheckScript(lossLayout)
	files := map[string][]byte{"check.sql": []byte(check)}
	if !source {
		files["copy.sh"] = copyFile
		return files, err
	}
	pause := c.Loss.Pause()
	load, err2 := scale.LoadScript(lossLayout, 0, lossLayout.Chunks, 32)
	files["load.sql"], files[streamName] = []byte(load), []byte(scale.StreamScript(int(streamTime/pause), pause))
	return files, errors.Join(err, err2)
}

// copyFile checks the copy of recover.sh.
//
//go:embed copy.sh
var copyFile []byte

// loss is the state of a crash test.
type loss struct {
	d        *Driver
	manifest scale.Manifest
	out      rpo.Evidence
}

func newLoss(d *Driver) (*loss, error) {
	l := &loss{d: d, out: rpo.Evidence{Began: time.Now().UTC()}}
	return l, l.keep(rpo.SpecFile, d.Config.Loss)
}

func (l *loss) path(name string) string { return filepath.Join(l.d.Dir, evidenceDir, name) }

func (l *loss) keep(name string, v any) error {
	text, err := json.Marshal(v, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return l.d.keep(name, string(text))
}

// live saves the identities of an app that runs.
func (l *loss) live(r *Resource, found platform.Target) {
	into := &l.out.Source
	if r == l.d.book.Destination {
		into = &l.out.Copy
	}
	into.Live = platform.Live{Target: found, At: time.Now().UTC()}
}

func (l *loss) put(ctx context.Context, r *Resource, source bool) error {
	files, err := l.d.Config.lossFiles(source)
	if err != nil {
		return err
	}
	for name, text := range files {
		if err := l.d.put(ctx, r, name, text); err != nil {
			return err
		}
	}
	return nil
}

func (l *loss) load(ctx context.Context, r *Resource) error {
	if err := l.put(ctx, r, true); err != nil {
		return err
	}
	l.d.say("Load the data")
	s, _, err := l.d.scan(ctx, r, loadJob)
	if err != nil {
		return err
	}
	if l.manifest, err = s.Manifest(l.d.book.Run, lossLayout); err != nil {
		return err
	}
	return scale.WriteManifest(l.path(rpo.ManifestFile), l.manifest)
}

var backupDone = regexp.MustCompile(`(?m)^Your request +done at ([0-9TZ:-]{20}): `)

func (l *loss) backup(status string) (err error) {
	m := backupDone.FindStringSubmatch(status)
	if m == nil {
		return platform.Plain("the status does not have the times of the backup")
	}
	l.out.Backup, err = time.Parse(time.RFC3339, m[1])
	return err
}

func (l *loss) source(ctx context.Context, r *Resource) error {
	l.d.say("Check all data of the source")
	_, text, err := l.d.scan(ctx, r, checkSourceJob)
	if err != nil {
		return err
	}
	return l.d.keep(rpo.SourceFile, text)
}

// The writer ------------------------------------------------------------------

// answers reads the output of the writer while it arrives, and saves each answer on this
// computer. After the first line that is not from the writer, it accepts nothing.
type answers struct {
	mu     sync.Mutex
	stream *scale.Stream
	text   []byte
	began  bool
	err    error
	// since is the first answer after the last long pause.
	since, last time.Time
}

func (o *answers) Write(p []byte) (int, error) {
	at := time.Now().UTC()
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.err != nil {
		return len(p), nil
	}
	o.text = append(o.text, p...)
	for o.err == nil {
		line, rest, complete := bytes.Cut(o.text, []byte("\n"))
		if !complete {
			break
		}
		o.text = rest
		text := strings.TrimSuffix(string(line), "\r")
		if !o.began {
			o.began = text == begin
			continue
		}
		if o.err = o.stream.Line(text, at); o.err == nil && strings.HasPrefix(text, "confirmed=") {
			if o.last.IsZero() || at.Sub(o.last) > longPause {
				o.since = at
			}
			o.last = at
		}
	}
	if len(o.text) > maxTyped {
		o.err = scale.ErrOtherLine
	}
	return len(p), nil
}

// ready tells if the orders ran long enough without a long pause.
func (o *answers) ready(long time.Duration) (bool, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return !o.last.IsZero() && o.last.Sub(o.since) >= long && time.Since(o.last) < longPause, o.err
}

// start starts a script without a wait for its end, and closes the channel then. Its
// output goes to out.
func (d *Driver) start(ctx context.Context, r *Resource, label, script string, out *answers) (<-chan struct{}, error) {
	cli, ok := d.CLI.(Process)
	if !ok {
		return nil, stop("the writer needs a real program")
	}
	args, shown := d.exec(r, label, script)
	if err := d.admit(ctx, emptyDir, args, shown); err != nil {
		return nil, err
	}
	cli.Out = out
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		cli.Run(ctx, filepath.Join(d.Dir, emptyDir), args) // Only the lines count.
	}()
	return ended, nil
}

// The crash -------------------------------------------------------------------

// crash runs the writer, ends the source under it, and removes the source.
func (l *loss) crash(ctx context.Context, r *Resource) (err error) {
	d := l.d
	l.out.Interrupt.Method = rpo.Freeze
	d.book.SystemID = l.manifest.Server.SystemID
	end, err := rpo.CrashScript(d.book.SystemID)
	if err != nil {
		return err
	}
	if err := d.book.save(d.Dir); err != nil {
		return err
	}

	d.say("Send orders with one long command, and save each answer here")
	stream, err := scale.NewStream(l.path(rpo.JournalFile))
	if err != nil {
		return err
	}
	writer, cancel := context.WithCancel(ctx)
	defer cancel()
	out := &answers{stream: stream}
	ended, err := d.start(writer, r, "writer", writerScript, out)
	if err != nil {
		return errors.Join(err, stream.Close())
	}
	// endWriter returns when no answer can arrive any more.
	endWriter := func(wait time.Duration) error {
		select {
		case <-ended:
		case <-time.After(wait):
			cancel()
			<-ended
		}
		l.out.Delay = stream.Delay().Seconds()
		return stream.Close()
	}
	err = d.until(ctx, streamTime, "orders without a pause", func() (bool, error) {
		done, err := out.ready(d.Time.Write)
		select {
		case <-ended:
			return false, stop("the writer ended before the crash")
		default:
		}
		if err != nil {
			return false, fatal{fmt.Errorf("the writer: %w", err)}
		}
		return done, nil
	})
	if err != nil {
		return errors.Join(err, endWriter(0))
	}

	select {
	case <-ctx.Done():
		return errors.Join(ctx.Err(), endWriter(0))
	case <-time.After(d.Config.Loss.Hold()):
	}

	d.say("End Postgres without a warning")
	l.out.Interrupt.Asked = time.Now().UTC()
	answer, failed := d.inside(ctx, r, d.Time.Call, crashed, end)
	l.out.Interrupt.Answered = time.Now().UTC()
	if err := errors.Join(endWriter(lastAnswers), scale.MarkLost(l.path(rpo.JournalFile), time.Now().UTC())); err != nil {
		return errors.Join(failed, err)
	}
	// After a lost answer, only the look tells what happened.
	if _, lost := errors.AsType[unknown](failed); failed != nil && !lost {
		return failed
	} else if failed == nil && answer != "killed=yes\n" {
		return stop("the answer of the crash does not have the known form")
	}

	d.say("Prove the crash, and that nothing changes after it")
	if l.out.Interrupt.After, err = l.look(ctx, r); err != nil {
		return err
	}
	if problems := l.out.Interrupt.After.Crashed(); len(problems) > 0 {
		return stop("there was no crash: " + strings.Join(problems, "; "))
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d.Time.Settle):
	}
	if l.out.Interrupt.Last, err = l.look(ctx, r); err != nil {
		return err
	}
	if !l.out.Interrupt.After.Same(l.out.Interrupt.Last) {
		return stop("the source or S3 changed after the crash")
	}

	d.say("Remove the source, and prove it")
	return d.remove(ctx, r)
}

func (l *loss) look(ctx context.Context, r *Resource) (look rpo.Look, err error) {
	err = l.d.steady(ctx, l.d.Time.Ready, "look at the source", func() (bool, error) {
		out, err := l.d.inside(ctx, r, l.d.Time.Call, "look", rpo.LookScript)
		if err == nil {
			look, err = rpo.ParseLook(out, time.Now().UTC())
		}
		return err == nil, err
	})
	return look, err
}

// The copy --------------------------------------------------------------------

// check reads the orders in the copy. The verdict comes after the cleanup.
func (l *loss) check(ctx context.Context, r *Resource, recovered string) error {
	l.out.Recovery.Mode, l.out.Recovery.Ready = rpo.Manual, time.Now().UTC()
	if err := l.d.keep(rpo.RecoveryFile, recovered); err != nil {
		return err
	}
	l.d.say("Check all data of the copy")
	_, text, err := l.d.scan(ctx, r, checkCopyJob)
	if err != nil {
		return err
	}
	return l.d.keep(rpo.CopyFile, text)
}

// finish saves the evidence after the cleanup. Only a complete run gets a verdict.
func (l *loss) finish(complete bool, s *Summary) error {
	b := l.d.book
	l.out.Zone = rpo.Zone{ID: b.Zone.ID, Name: b.Zone.Name, Created: b.Zone.Began, Absent: b.Zone.Absent}
	l.out.Source.Created, l.out.Source.Absent = b.Source.Began, b.Source.Absent
	l.out.Copy.Created, l.out.Copy.Absent = b.Destination.Began, b.Destination.Absent
	l.out.Ended = time.Now().UTC()
	err := errors.Join(l.keep(rpo.EvidenceFile, l.out), l.clean())
	if err != nil || !complete {
		return err
	}
	v, err := rpo.Check(filepath.Join(l.d.Dir, evidenceDir))
	if err != nil {
		return err
	}
	if s.Loss = &v; v.Result == rpo.Fail {
		return errors.New(strings.Join(v.Problems, "; "))
	}
	return nil
}

// clean proves that no file of the evidence has a secret. The package scale writes two
// of them itself.
func (l *loss) clean() error {
	files, err := os.ReadDir(l.path(""))
	if err != nil {
		return err
	}
	for _, f := range files {
		text, err := os.ReadFile(l.path(f.Name()))
		if err != nil {
			return err
		}
		if slices.ContainsFunc(l.d.secrets, func(s string) bool { return bytes.Contains(text, []byte(s)) }) {
			return errors.Join(platform.Plain("a secret was in the evidence, so the file is deleted: "+f.Name()), os.Remove(l.path(f.Name())))
		}
	}
	return nil
}
