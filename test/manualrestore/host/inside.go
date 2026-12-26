package host

import (
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	// Inside is the folder of the drill in both containers.
	Inside = "/tmp/drill"
	begin  = "@drill begin"
	// piece is the longest part of a file in one command. With more, Process needs several
	// commands for it: see maxLine.
	piece = 650
)

var (
	ended  = regexp.MustCompile(`^@drill exit=([0-9]{1,3})\z`)
	reason = regexp.MustCompile(`(?m)^reason=([A-Za-z0-9 .,'_=-]{1,200})$`)
	line   = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_:/. +-]{1,64})\z`)
	first  = regexp.MustCompile(`(?m)^Last backup +[0-9]{8}-[0-9]{6}F\b`)
	asked  = regexp.MustCompile(`(?m)^Your request +(waits since|the backup runs now|done at)?`)
)

// inside runs a script in the container, and returns its output. The script and its
// values have no secret. label is for the log.
//
// The exit code of the CLI is only a second sign: see framed. Without both signs, the
// error is unknown: the connection can end while the script still runs.
func (d *Driver) inside(ctx context.Context, r *Resource, limit time.Duration, label, script string) (string, error) {
	args, shown := d.exec(r, label, script)
	reply, err := d.call(ctx, emptyDir, limit, args, shown)
	if _, ok := errors.AsType[fatal](err); ok {
		return "", fmt.Errorf("%s: %w", label, err)
	} else if err != nil {
		return "", unknown{fmt.Errorf("%s: %w", label, err)}
	}
	_, text, ok := strings.Cut(strings.ReplaceAll(string(reply.Out), "\r", ""), begin+"\n")
	text = strings.TrimRight(text, "\n")
	last := strings.LastIndex(text, "\n") + 1
	code := ended.FindStringSubmatch(text[last:])
	if !ok || code == nil || code[1] == "0" && reply.Code != 0 {
		return "", unknown{platform.Plain(label + ": the command did not end normally")}
	}
	text = text[:last]
	if code[1] != "0" {
		return "", platform.Plain(label + " failed with the code " + code[1] + d.why(text))
	}
	return text, nil
}

// exec returns the command for a script, and its form for the log.
func (d *Driver) exec(r *Resource, label, script string) (args []string, shown string) {
	args = []string{"apps", "console", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", d.Config.Profile, "--"}
	shown = strings.Join(args, " ") + " bash -c <" + label + ">"
	return append(args, "bash", "-c", framed(script)), shown
}

// unknown is an error after which the script can still run, or can have an effect.
type unknown struct{ error }

func (u unknown) Unwrap() error { return u.error }

// why returns the reason that a script gives, but never a secret.
func (d *Driver) why(text string) string {
	if m := reason.FindStringSubmatch(text); m != nil && !d.leaks(m[1]) {
		return ": " + m[1]
	}
	return ""
}

// put copies a file in small parts, and compares its sum. If a part has no answer, it
// starts again with the first part: this part empties the file.
func (d *Driver) put(ctx context.Context, r *Resource, name string, content []byte) error {
	if d.leaks(string(content)) {
		return stop("a secret must not be in a copied file")
	}
	return d.steady(ctx, d.Time.Ready, "copy of "+name, func() (bool, error) {
		return true, d.putOnce(ctx, r, name, content)
	})
}

func (d *Driver) putOnce(ctx context.Context, r *Resource, name string, content []byte) error {
	text := packed(content)
	parts := slices.Collect(slices.Chunk([]byte(text), piece))
	for i, part := range parts {
		to := ">>"
		if i == 0 {
			to = ">"
		}
		if _, err := d.inside(ctx, r, d.Time.Call, fmt.Sprintf("copy %s, part %d of %d", name, i+1, len(parts)), partScript(name, string(part), to)); err != nil {
			return err
		}
	}
	_, err := d.inside(ctx, r, d.Time.Call, "compare "+name, sumScript(name, fmt.Sprintf("%x", sha256.Sum256(content))))
	return err
}

// manifest is the output of after-backup.sql.
type manifest struct {
	text   string
	values map[string]string
}

// fields reads NAME=VALUE lines. Each other line is an error.
func fields(text string) (map[string]string, error) {
	values := map[string]string{}
	for l := range strings.Lines(text) {
		m := line.FindStringSubmatch(strings.TrimSuffix(l, "\n"))
		if m == nil || values[m[1]] != "" {
			return nil, platform.Plain("the output has a line that is not known")
		}
		values[m[1]] = m[2]
	}
	return values, nil
}

// begun waits for the first backup of the empty database, and copies job.sh.
func (d *Driver) begun(ctx context.Context, r *Resource) error {
	err := d.until(ctx, d.Time.Ready, "first backup", func() (bool, error) {
		out, err := d.inside(ctx, r, d.Time.Call, "status", statusScript)
		return first.MatchString(out), err
	})
	if err != nil {
		return err
	}
	return d.put(ctx, r, jobName, jobFile)
}

// fill is step 1 of the guide, without the stop.
func (d *Driver) fill(ctx context.Context, r *Resource, f drillFiles) (m manifest, err error) {
	if err := d.begun(ctx, r); err != nil {
		return m, err
	}
	if err := d.put(ctx, r, "seed.sql", f.seed); err != nil {
		return m, err
	}
	if err := d.put(ctx, r, "after-backup.sql", f.after); err != nil {
		return m, err
	}
	if _, err := d.inside(ctx, r, d.Time.Call, "seed.sql", seedScript); err != nil {
		return m, err
	}
	if d.loss != nil {
		if err := d.loss.load(ctx, r); err != nil {
			return m, err
		}
	}
	limit := d.Time.Ready
	if d.large != nil {
		if err := d.large.load(ctx, r); err != nil {
			return m, err
		}
		limit = max(limit, d.Config.backupLimit())
	}
	if _, err := d.inside(ctx, r, d.Time.Call, "backup now", backupScript); err != nil {
		return m, err
	}
	var last string
	err = d.until(ctx, limit, "requested backup", func() (bool, error) {
		// The backup is no job, so nobody else ends it.
		if err := d.large.above(ctx, r); err != nil {
			return false, err
		}
		out, err := d.inside(ctx, r, d.Time.Call, "status", statusScript)
		if err != nil {
			return false, err
		}
		last = out
		switch q := asked.FindStringSubmatch(out); {
		case q == nil:
			return false, platform.Plain("the status has no request")
		case q[1] == "":
			return false, stop("the requested backup failed")
		default:
			return q[1] == "done at", nil
		}
	})
	if err != nil {
		return m, err
	}
	if d.large != nil {
		if err := d.large.backup(last); err != nil {
			return m, err
		}
	}
	if d.loss != nil {
		if err := d.loss.backup(last); err != nil {
			return m, err
		}
	}
	if m.text, err = d.job(ctx, r, afterJob); err != nil {
		return m, err
	}
	if m.values, err = fields(m.text); err != nil {
		return m, err
	}
	for _, name := range []string{"system_id", "run", "target", "pitr_rows", "pitr_sum", "latest_rows", "latest_sum"} {
		if m.values[name] == "" {
			return m, platform.Plain("the manifest has no " + name)
		}
	}
	if !strings.HasSuffix(m.text, "\ncomplete=yes\n") {
		return m, platform.Plain("the manifest is not complete")
	}
	if d.large != nil {
		return m, d.large.tail(ctx, r)
	}
	if d.loss != nil {
		return m, d.loss.source(ctx, r)
	}
	return m, nil
}

// prepare waits for the own empty database of the destination, and copies the files.
func (d *Driver) prepare(ctx context.Context, r *Resource, f drillFiles, m manifest) error {
	err := d.until(ctx, d.Time.Ready, "database of the destination", func() (bool, error) {
		out, err := d.inside(ctx, r, d.Time.Call, "query", queryScript)
		return out == "42\n", err
	})
	if err != nil {
		return err
	}
	if err := d.put(ctx, r, jobName, jobFile); err != nil {
		return err
	}
	if err := d.put(ctx, r, "recover.sh", f.recover); err != nil {
		return err
	}
	if err := d.put(ctx, r, "manifest", []byte(m.text)); err != nil {
		return err
	}
	if d.loss != nil {
		return d.loss.put(ctx, r, false)
	}
	if d.large == nil {
		return nil
	}
	return d.large.start(ctx, r, false)
}

// restore runs one mode, and compares its evidence with the manifest of the source.
// It saves the record of a failure itself, because the cleanup can take an hour.
func (d *Driver) restore(ctx context.Context, r *Resource, mode, endpoint, zone string, m manifest) (out string, err error) {
	want := map[string]string{
		"result": "pass", "class": d.Class, "automatic_failover": "not-tested", "mode": mode,
		"run": m.values["run"], "system_id": m.values["system_id"],
		"rows": m.values[mode+"_rows"], "rows_sha256": m.values[mode+"_sum"],
		"key_upload": "denied", "backups_unchanged": "yes", "clean_stop": "yes", "checksums": "good",
	}
	if d.Config.full() {
		want["copy_rule"] = "bounded"
	}
	out, err = d.job(ctx, r, mode, endpoint, zone)
	if err == nil {
		err = compare(out, want)
	}
	if err == nil {
		err = d.keep(mode, out)
	}
	if err != nil {
		return "", errors.Join(err, d.failure(mode, out, want, err))
	}
	return out, nil
}

// compare wants each value, and no line that is not known.
func compare(out string, want map[string]string) error {
	got, err := evidence(out)
	if err != nil {
		return err
	}
	if names := wrong(got, want); len(names) > 0 {
		return platform.Plain("the evidence has a wrong value for " + strings.Join(names, ", "))
	}
	return nil
}

// evidence reads the output of recover.sh. The line with the versions has other
// characters, and proves nothing.
func evidence(out string) (map[string]string, error) {
	var known strings.Builder
	for l := range strings.Lines(out) {
		if !strings.HasPrefix(l, "tools=") {
			known.WriteString(l)
		}
	}
	return fields(known.String())
}

func wrong(got, want map[string]string) (names []string) {
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if got[name] != want[name] {
			names = append(names, name)
		}
	}
	return names
}

// Failure is the record of a failed restore. It has no line of the output, only the
// reason of recover.sh, and values with a known name and form.
type Failure struct {
	Result  string `json:"result"`
	Mode    string `json:"mode"`
	At      string `json:"at"`
	Problem string `json:"problem"`
	// End and Code are empty if nobody saw the end of the job.
	End  string `json:"job_end,omitempty"`
	Code string `json:"job_exit_code,omitempty"`
	// Reason is empty if recover.sh ended without one.
	Reason string `json:"reason,omitempty"`
	Bytes  int    `json:"output_bytes"`
	// Unknown has the numbers of the first lines that are not evidence.
	Unknown []int `json:"unknown_lines,omitempty"`
	// Wrong is only for an output that has evidence.
	Wrong []string          `json:"wrong_values,omitempty"`
	Seen  map[string]string `json:"seen_values,omitempty"`
}

const (
	maxProblem = 500
	maxUnknown = 5
)

var (
	gaveUp = regexp.MustCompile(`(?m)^result=fail\nreason=([A-Za-z0-9 .,'_=-]{1,200})$`)
	// shown are the values that a failure can show. The drill makes all of them.
	shown = map[string]*regexp.Regexp{
		"class": regexp.MustCompile(`^(manual-remote-storage|local-stand-in|simulated)\z`), "mode": regexp.MustCompile(`^(pitr|latest)\z`),
		"run": regexp.MustCompile(`^[0-9a-f-]{36}\z`), "system_id": digits, "rows": digits, "rows_sha256": regexp.MustCompile(`^[0-9a-f]{64}\z`),
		"timeline": regexp.MustCompile(`^[0-9A-F]{8}\z`), "files_after_backup": digits, "copy_seconds": digits, "replay_seconds": digits,
	}
	digits = regexp.MustCompile(`^[0-9]{1,20}\z`)
)

// verdict returns the reason of recover.sh. Only its own two lines count, because the
// output of the job can have lines of other programs.
func (d *Driver) verdict(out string) string {
	if m := gaveUp.FindStringSubmatch(out); m != nil && !d.leaks(m[1]) {
		return m[1]
	}
	return ""
}

// failure saves why a restore failed. The file never has the name of good evidence.
func (d *Driver) failure(mode, out string, want map[string]string, cause error) error {
	f := Failure{Result: "fail", Mode: mode, At: now(), Problem: cause.Error()}
	if len(f.Problem) > maxProblem {
		f.Problem = strings.ToValidUTF8(f.Problem[:maxProblem], "")
	}
	if e, ok := errors.AsType[jobError](cause); ok {
		out, f.End, f.Code = e.out, e.state.end, e.state.code
	} else if out != "" {
		f.End, f.Code = "exit", "0" // job returns an output only then.
	}
	f.Bytes = len(out)
	f.Reason = d.verdict(out)
	got, n := map[string]string{}, 0
	f.Seen = map[string]string{}
	for l := range strings.Lines(out) {
		n++
		m := line.FindStringSubmatch(strings.TrimSuffix(l, "\n"))
		switch {
		case strings.HasPrefix(l, "tools="), strings.HasPrefix(l, "reason=") && f.Reason != "":
		case m == nil || got[m[1]] != "":
			if len(f.Unknown) < maxUnknown {
				f.Unknown = append(f.Unknown, n)
			}
		default:
			got[m[1]] = m[2]
			if form := shown[m[1]]; form != nil && form.MatchString(m[2]) && !d.leaks(m[2]) {
				f.Seen[m[1]] = m[2]
			}
		}
	}
	if got["result"] == "pass" {
		f.Wrong = wrong(got, want)
	}
	text, err := json.Marshal(f, jsontext.WithIndent("  "), json.Deterministic(true))
	if err == nil {
		err = d.keep(mode+"-failure.json", string(text))
	}
	if err != nil {
		return fmt.Errorf("the record of the failure is not saved: %w", err)
	}
	d.say("Restore failed: " + mode + ". The reason is in " + evidenceDir + "/" + mode + "-failure.json")
	return nil
}
