package recoveryguard

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// Native proves the refusal in the own start of the platform. The second app has no
// command, so the platform starts the image itself. The only witness is the log of
// exactly this app. NATIVE.md is the guide.
type Native struct{ *Driver }

// NativeResultFile is the result, in the folder of the source.
const NativeResultFile = "evidence/nativestart.json"

const (
	codeReady    = "MP201"
	codeCreating = "MP202"
	codeRestores = "MP406"
	// anyRefusal finds the reason if the image refuses with a different code.
	anyRefusal = "REFUSED"

	logLimit = 100
	// quietLooks is how many looks, one after the other, must show the refusal and no
	// sign of a database. A line can be late.
	quietLooks = 6

	stepControl = "Find the creation and the start of the source in its log"
	stepNative  = "Start the image on a new volume, without a command"
	stepRefusal = "Find the refusal in the log of this app, and no sign of a database"
)

var (
	// refusals are the correct answers: MP401 of an image that cannot restore, and
	// MP420 of one that can.
	refusals = []string{"MP401", "MP420"}
	// signs must not be in the log of the second app.
	signs = []string{codeCreating, codeReady, codeRestores}
	// searches are the only words that a request can look for.
	searches = append(append(slices.Clone(refusals), signs...), anyRefusal)

	// logLine wants the start of a message. Other lines also name codes.
	logLine = regexp.MustCompile(`\[magic\] (INFO|WARNING|ERROR|REFUSED) (MP[0-9]{3}):`)
	plain   = regexp.MustCompile(`^[A-Za-z_-]{1,30}\z`)
)

// NativeNotProven is in each plan and each result.
var NativeNotProven = []string{
	"The state of the volume and of S3 after the refusal. No command runs in the second app, so the log is the only witness.",
	"The exit code, and what the platform does after it. The result only records the status of the app.",
	"Other cases, for example a wrong key or an outage of S3. The command recoveryguard has them.",
	"A restore. The command nativestart restore has it.",
	"Automatic takeover and fencing. The stopped source is only a condition of this run.",
	"A volume that became empty, or that a person attached again. The volume of the second app is new.",
}

// NativeSummary is the result of a run. It has only codes, numbers, and IDs, and no
// line of a log.
type NativeSummary struct {
	Result string `json:"result"`
	Class  string `json:"class"`
	Image  string `json:"image"`
	// Refusal is the code in the log of the second app, after the start by the platform.
	Refusal string `json:"native_refusal"`
	// Database is "no-sign-in-log" only after a pass of the last step.
	Database  string              `json:"database"`
	Restore   string              `json:"restore"`
	Takeover  string              `json:"automatic_takeover"`
	Fencing   string              `json:"fencing"`
	Passed    []reliability.Step  `json:"passed_steps"`
	NotProven []string            `json:"not_proven"`
	Cleanup   string              `json:"cleanup"`
	Problems  string              `json:"problems,omitempty"`
	Source    *reliability.Ledger `json:"source"`
	Second    *reliability.Ledger `json:"second"`
	Ended     time.Time           `json:"ended_at"`
}

// Run does the test, and always the cleanup.
func (n Native) Run(ctx context.Context, root string, c Config) (s NativeSummary, err error) {
	d := n.Driver
	err = d.session(ctx, root, c, 2, NativeResultFile, n.test, func(end outcome) any {
		s = NativeSummary{Result: end.result, Class: d.Class, Image: c.Image, Refusal: "not-proven", Database: "not-proven", Restore: "not-tested",
			Takeover: "not-tested", Fencing: "not-claimed", Passed: d.steps, NotProven: NativeNotProven, Cleanup: end.cleanup, Problems: end.problems,
			Source: d.source.book, Second: d.guard.book, Ended: end.ended}
		for _, step := range d.steps {
			if step.Name == stepRefusal {
				s.Refusal, s.Database = step.Facts["refused"], "no-sign-in-log"
			}
		}
		return s
	})
	if err != nil {
		s.Result = "fail"
	}
	return s, err
}

func (n Native) test(ctx context.Context) error {
	if err := n.version(ctx, n.source); err != nil {
		return err
	}
	for _, p := range []struct {
		name string
		do   func() (map[string]string, error)
	}{
		{"Create one zone without a pull zone", func() (map[string]string, error) { return n.zone(ctx) }},
		{"Start the source in the empty zone, and wait for its first backup", func() (map[string]string, error) { return n.fill(ctx) }},
		{stepControl, func() (map[string]string, error) { return n.control(ctx) }},
		{"Stop the source", func() (map[string]string, error) { return nil, n.stopUnit(ctx, n.source) }},
		{stepNative, func() (map[string]string, error) { return n.start(ctx, n.guard) }},
		{stepRefusal, func() (map[string]string, error) { return n.refusal(ctx, n.guard, refusals, quietLooks) }},
	} {
		if err := n.step(p.name, p.do); err != nil {
			return err
		}
	}
	return nil
}

// control proves that the same search finds a creation and a start in a log that has
// them. Without it, their absence in the other log means nothing.
func (n Native) control(ctx context.Context) (facts map[string]string, err error) {
	err = n.until(ctx, n.Time.Ready, "control in the log of the source", func() error {
		facts = map[string]string{}
		for _, word := range []string{codeCreating, codeReady} {
			found, err := n.search(ctx, n.source, word)
			if err != nil {
				return err
			}
			if found[word] == 0 {
				return platform.Plain("the log does not show " + word + " yet")
			}
			facts[word] = strconv.Itoa(found[word])
		}
		// So a refusal can only come from the second app.
		for _, word := range refusals {
			if found, err := n.search(ctx, n.source, word); err != nil {
				return err
			} else if found[word] > 0 {
				return stop("the source itself refused with " + word)
			}
		}
		return nil
	})
	return facts, err
}

// start deploys an app one time. The image must end there, so nobody knows if
// the CLI reports a success. Its error is only a fact: the app itself is the proof.
func (d *Driver) start(ctx context.Context, u *unit) (map[string]string, error) {
	r := u.book.App
	defer os.RemoveAll(filepath.Join(u.dir, appDir))
	// Except for the name, these are the settings of the source.
	if err := d.write(u, false); err != nil {
		return nil, err
	}
	if there, err := d.find(ctx, u, r); err != nil {
		return nil, err
	} else if there {
		return nil, stop("a resource already has the name " + r.Name)
	}
	r.State, r.Began = reliability.Creating, time.Now().UTC()
	if err := u.save(); err != nil {
		return nil, err
	}
	answer := "success"
	failed := d.change(ctx, u, appDir, d.deployArgs())
	if failed != nil {
		answer = "error"
	}
	facts := map[string]string{}
	err := d.until(ctx, d.Time.Ready, "sign of "+r.Name, func() error {
		there, err := d.find(ctx, u, r)
		if err == nil && !there {
			err = platform.Plain("it is not in the list")
		}
		if err == nil {
			facts, err = d.exact(ctx, u)
		}
		return err
	})
	if err != nil {
		return nil, errors.Join(err, failed)
	}
	facts["app"], facts["volume"], facts["deploy_answer"] = r.ID, r.Volume, answer
	return facts, nil
}

// exact proves an app that is not the source: ID, name, digest, registry, one volume that
// is not the one of the source, and no endpoint. The image ends again and again, so the
// status and the number of instances are only facts.
func (d *Driver) exact(ctx context.Context, u *unit) (map[string]string, error) {
	r := u.book.App
	out, err := d.read(ctx, u, platform.ListEndpoints)
	if err != nil {
		return nil, err
	}
	var endpoints []jsontext.Value
	if json.Unmarshal(out, &endpoints) != nil || endpoints == nil || len(endpoints) > 0 {
		return nil, stop("there is no proof that the second app has no endpoint")
	}
	if out, err = d.read(ctx, u, platform.ShowApp); err != nil {
		return nil, err
	}
	var app struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Status     string `json:"status"`
		Containers []struct {
			Name     string `json:"name"`
			Digest   string `json:"imageDigest"`
			Registry string `json:"imageRegistryId"`
		} `json:"containerTemplates"`
		Instances []jsontext.Value `json:"containerInstances"`
	}
	if json.Unmarshal(out, &app) != nil {
		return nil, platform.Plain("apps show does not have the known form")
	}
	if app.ID != r.ID || app.Name != r.Name {
		return nil, stop("the platform shows a different app")
	}
	_, digest, _ := strings.Cut(d.config.Image, "@")
	if len(app.Containers) != 1 || app.Containers[0].Name != database || app.Containers[0].Digest != digest || app.Containers[0].Registry != d.config.Registry {
		return nil, platform.Plain("the second app does not have exactly the image and the registry of the run")
	}
	if out, err = d.read(ctx, u, platform.ListVolumes); err != nil {
		return nil, err
	}
	list, err := volumes(r, out)
	if err != nil {
		return nil, err
	}
	if len(list) != 1 || !identity.MatchString(list[0].ID) {
		return nil, platform.Plain("the second app has no volume with a known ID yet")
	}
	if list[0].ID == d.source.book.App.Volume {
		return nil, stop("the second app has the volume of the source")
	}
	if r.Volume == "" {
		r.Volume = list[0].ID
		if err := u.save(); err != nil {
			return nil, err
		}
	}
	if !plain.MatchString(app.Status) {
		app.Status = "unknown"
	}
	return map[string]string{"status": app.Status, "instances": strconv.Itoa(len(app.Instances))}, nil
}

// refusal looks at the log until it shows the refusal, and then several times more. One
// sign of a database ends the test at once.
func (d *Driver) refusal(ctx context.Context, u *unit, want []string, looks int) (map[string]string, error) {
	began, quiet := time.Now(), 0
	facts := map[string]string{}
	err := d.until(ctx, d.Time.Ready, "stable refusal in the log", func() error {
		last := quiet
		quiet = 0 // A failed look proves nothing.
		for _, word := range signs {
			found, err := d.search(ctx, u, word)
			if err != nil {
				return err
			}
			if found[word] > 0 {
				return stop("THE IMAGE CREATED, RESTORED, OR OPENED A DATABASE: " + word)
			}
		}
		var code []string
		for _, word := range want {
			found, err := d.search(ctx, u, word)
			if err != nil {
				return err
			}
			if found[word] > 0 {
				code = append(code, word)
				facts["lines"] = strconv.Itoa(found[word])
			}
		}
		all, err := d.search(ctx, u, anyRefusal)
		if err != nil {
			return err
		}
		var other []string
		for c := range all {
			if !slices.Contains(want, c) {
				other = append(other, c)
			}
		}
		slices.Sort(other)
		facts["other_refusals"] = "none"
		if len(other) > 0 {
			facts["other_refusals"] = strings.Join(other, ".")
		}
		if len(code) != 1 {
			return platform.Plain("the log does not show exactly one of " + strings.Join(want, " and ") + ". Other refusals: " + facts["other_refusals"])
		}
		if last == 0 && facts["refused"] == "" {
			facts["seconds_to_first_line"] = strconv.Itoa(int(time.Since(began).Seconds()))
		}
		facts["refused"] = code[0]
		if quiet = last + 1; quiet < looks {
			return platform.Plain("more looks are necessary")
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	facts["quiet_looks"] = strconv.Itoa(quiet)
	// Still the same private app and volume, after all looks.
	var end map[string]string
	err = d.until(ctx, d.Time.Ready, "last look at the second app", func() (err error) {
		end, err = d.exact(ctx, u)
		return err
	})
	if err != nil {
		return nil, err
	}
	facts["status"], facts["instances"] = end["status"], end["instances"]
	return facts, nil
}

func (d *Driver) logArgs(u *unit, word string) []string {
	return append([]string{"api", "GET", "/mc/apps/" + u.book.App.ID + "/logs?search=" + word + "&limit=" + strconv.Itoa(logLimit)}, d.tail()...)
}

// logs asks for the log of exactly this app. The answer can have secrets, so only codes
// and an approval leave the callers.
func (d *Driver) logs(ctx context.Context, u *unit, word string) ([]byte, error) {
	r := u.book.App
	if !slices.Contains(searches, word) && !slices.Contains(restoreSearches, word) || r.State != reliability.Owned || !identity.MatchString(r.ID) {
		return nil, stop("the search is not permitted at this moment of the run")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	args := d.logArgs(u, word)
	d.Log("bunny " + strings.Join(args, " "))
	ctx, cancel := context.WithTimeout(ctx, d.Time.Call)
	defer cancel()
	reply, err := d.CLI.Run(ctx, filepath.Join(u.dir, emptyDir), args)
	if err != nil {
		return nil, fmt.Errorf("log: %w", err)
	}
	if reply.Code != 0 {
		return nil, platform.Plain(fmt.Sprintf("log: the CLI ended with the code %d", reply.Code))
	}
	return reply.Out, nil
}

// search returns how many entries of the log have each code.
func (d *Driver) search(ctx context.Context, u *unit, word string) (map[string]int, error) {
	answer, err := d.logs(ctx, u, word)
	if err != nil {
		return nil, err
	}
	return codes(answer, word)
}

// items returns the entries of an answer. An answer without a list is an error, and never
// a zero.
func items(answer []byte) ([]any, error) {
	var body struct {
		Items *[]any `json:"items"`
	}
	if json.Unmarshal(answer, &body) != nil || body.Items == nil {
		return nil, platform.Plain("log: the answer has no list with the name items")
	}
	return *body.Items, nil
}

// codes counts the entries for each code. An answer that can be cut is an error.
func codes(answer []byte, word string) (map[string]int, error) {
	list, err := items(answer)
	if err != nil {
		return nil, err
	}
	found := map[string]int{}
	hits := 0
	for _, item := range list {
		seen := map[string]bool{}
		texts(item, func(s string) {
			for _, m := range logLine.FindAllStringSubmatch(s, -1) {
				if word == m[2] || word == anyRefusal && m[1] == anyRefusal {
					seen[m[2]] = true
				}
			}
		})
		for c := range seen {
			found[c]++
			hits++
		}
	}
	if hits == 0 && len(list) >= logLimit {
		return nil, platform.Plain("log: the answer is full of other lines, so it can hide " + word)
	}
	return found, nil
}

func texts(v any, use func(string)) {
	switch v := v.(type) {
	case string:
		use(v)
	case []any:
		for _, x := range v {
			texts(x, use)
		}
	case map[string]any:
		for _, x := range v {
			texts(x, use)
		}
	}
}

// NativePlan returns the dry run as text. It starts nothing, and writes nothing.
func NativePlan(c Config) (string, error) {
	if err := c.Check(); err != nil {
		return "", err
	}
	part := c.parts(2)
	source, guard := newUnit("", "RUN1", "", part[0]), newUnit("", "RUN2", "", part[1])
	text, err := c.settings(guard.book.App.Name, s3Host, source.book.Zone.Name, named(placeName("RUN1")), false)
	if err != nil {
		return "", err
	}
	guard.book.App.ID = "ID"
	var b strings.Builder
	fmt.Fprintf(&b, "Dry run. Nothing starts, and nothing is saved. RUN1 and RUN2 are random texts.\n\nOwned by the run:\n")
	fmt.Fprintf(&b, "- zone %s\n- app  %s (source, stops before the next app exists)\n- app  %s (second app, new volume)\n\n",
		source.book.Zone.Name, source.book.App.Name, guard.book.App.Name)
	fmt.Fprintf(&b, "Searches in the log of the second app, %d looks after the refusal:\n", quietLooks)
	for _, word := range searches {
		want := "must have no line"
		switch {
		case slices.Contains(refusals, word):
			want = "exactly one of these two must have a line"
		case word == anyRefusal:
			want = "only records other codes"
		}
		fmt.Fprintf(&b, "- %s: %s\n", strings.Join((&Driver{config: c}).logArgs(guard, word)[:3], " "), want)
	}
	fmt.Fprintf(&b, "\nLimits: %d minutes, then the cleanup. %.2f USD for this run, and %.2f USD for the runs outside.\n\nbunny.jsonc of the second app. The source has only a different name:\n%s\n\nNot proven by a pass:\n- %s\n",
		c.Minutes, c.Allowance, *c.Outside, text, strings.Join(NativeNotProven, "\n- "))
	return b.String(), nil
}
