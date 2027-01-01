package live

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// Row is one run in the table.
type Row struct {
	Run *Run
	// Last is the newest attempt with exactly these images, this registry and this text. Nil is no result.
	Last *Attempt
	// Tries are all attempts with these images.
	Tries []*Attempt
	// Skipped is a run that the operator did not select, and that has no attempt with this digest.
	Skipped bool
	// Failed has the regions of the setting where the newest result is a failure, if the last attempt is
	// in a different region. Its pass is no pass for them.
	Failed []base.Place
	// Note tells why there is no pass.
	Note string
}

func (r Row) result() string {
	switch {
	case r.Last != nil:
		return r.Last.Result
	case r.Skipped:
		return "not selected"
	}
	return "missing"
}

// regions names the region of each attempt. With more than one attempt, it also has each result.
func (r Row) regions() string {
	var all []string
	for _, a := range r.Tries {
		text := a.Region.Code()
		if len(r.Tries) > 1 {
			text += " " + a.Result
		}
		all = append(all, text)
	}
	return strings.Join(all, ", ")
}

// failures returns the regions of the setting where the newest result is a failure, without the
// region of the last attempt. An attempt without a result, for example an interrupted one, changes nothing.
func failures(list []*Attempt) (failures []base.Place) {
	newest := map[string]string{}
	for _, a := range list {
		if a.Result == passed || a.Result == failed {
			newest[a.Region.Code()] = a.Result
		}
	}
	for _, p := range platform.RegionNames() {
		if newest[string(p)] == failed && list[len(list)-1].Region.Code() != string(p) {
			failures = append(failures, p)
		}
	}
	return failures
}

// Report is the table of one image.
type Report struct {
	Config Config
	Rows   []Row
	// USD is the allowance of all attempts with this image. Together they are one round.
	USD float64
	// Waiting has the runs that the person moved to a different region, and that did not start there.
	Waiting []string
	// Left has attempts without the proof that their resources are gone.
	Left []string
}

// Verdict is pass only if each selected run passed with exactly this digest, and if
// nothing is left. A missing result is never a pass, and also not a pass in the region from
// before a move. A pass in one region does not replace a failure in a different one.
func (r Report) Verdict() string {
	verdict := passed
	for _, row := range r.Rows {
		if row.result() == failed {
			return failed
		}
		if (row.result() != passed || len(row.Failed) > 0) && !row.Skipped {
			verdict = "open"
		}
	}
	if (len(r.Left) > 0 || len(r.Waiting) > 0) && verdict == passed || len(r.Rows) == 0 {
		return "open"
	}
	return verdict
}

// open is the cost of the selected runs without a pass. The cost of an attempt that continues
// is already in USD.
func (r Report) open(chosen []*Run) (sum float64) {
	for _, row := range r.Rows {
		if row.result() != passed && slices.Contains(chosen, row.Run) && r.Config.selects(row.Run) && !(row.Last != nil && r.Config.continues(row.Run, row.Last)) {
			sum += row.Run.USD
		}
	}
	return sum
}

// Table reads all results. It starts nothing.
func (c Config) Table(runs []*Run) (Report, error) {
	report := Report{Config: c}
	for _, r := range runs {
		list, err := c.attempts(r.Key)
		if err != nil {
			return Report{}, err
		}
		row := Row{Run: r, Last: c.latest(r, list)}
		row.Skipped = c.Restore80GB != nil && !c.selects(r)
		other := false
		for _, a := range list {
			if digest(a.Image) == digest(c.Image) {
				row.Skipped = false // An attempt counts, also with a later answer "no".
				report.USD += a.USD
			}
			if a.Gone == "" {
				report.Left = append(report.Left, fmt.Sprintf("%s, %s", r.Key, a.dir))
			}
			if c.latest(r, []*Attempt{a}) != nil {
				row.Tries = append(row.Tries, a)
			} else {
				other = true
			}
		}
		row.Failed = failures(row.Tries)
		_, unreadable := c.text(r)
		switch {
		case row.Last != nil && c.continues(r, row.Last):
			row.Note = "if no command works on it now, its resources stay, and cost money. The same command continues it"
		case row.Last != nil && row.Last.Result != passed:
			row.Note = strings.Join(row.Last.Problems, "; ")
		case row.Last == nil && r.previous() && c.Previous == "":
			row.Note = "it needs the previous image, and -previous is not there"
		case row.Last == nil && r.Key == large && c.Restore80GB == nil:
			row.Note = "nobody selected it or left it out, and -restore-80gb is not there"
		case unreadable != nil:
			row.Note = unreadable.Error()
		case row.Last == nil && other && r.public():
			row.Note = "the only results are for different images or a different registry, or for a different text of the README or guide"
		case row.Last == nil && other:
			row.Note = "the only results are for different images or a different registry, or do not have all proofs of this list"
		}
		report.Rows = append(report.Rows, row)
	}
	var err error
	report.Waiting, err = c.waiting(runs)
	return report, err
}

// answer is the line with the reason for the sizes of the restore.
func (c Config) answer() string {
	if c.Restore80GB == nil {
		return ""
	}
	return fmt.Sprintf("Restore of 80 GB: **%s**. Reason: %s\n\n", map[bool]string{true: "yes", false: "no"}[c.Restore80GB.Yes], c.Restore80GB.Reason)
}

// Text is the table for a person.
func (r Report) Text() string {
	r.Rows = slices.SortedStableFunc(slices.Values(r.Rows), func(a, b Row) int { return strings.Compare(a.Run.Key, b.Run.Key) })
	var b strings.Builder
	fmt.Fprintf(&b, "# Live tests of %s\n\nCommit `%s`. Verdict: **%s**. Allowance of this round: %s USD.\n\n", digest(r.Config.Image), r.Config.Commit, r.Verdict(), short(r.USD))
	b.WriteString(r.Config.answer())
	b.WriteString("| Test | Gate | Result | Measured | Digest | Region | Ended (UTC) | Minutes | Resources gone | Evidence |\n|---|---|---|---|---|---|---|---|---|---|\n")
	for _, row := range r.Rows {
		sum, ended, minutes, gone, evidence, values := "", "", "", "", "", []string{}
		if a := row.Last; a != nil {
			image := a.Image
			if !slices.Contains(slices.Collect(maps.Values(row.Run.Expect)), "{image}") && row.Run.Command != "" {
				image = a.Previous // The proof of the previous image, for the update.
			}
			sum, evidence, gone = strings.TrimPrefix(digest(image), "sha256:")[:12], a.Evidence, "NOT PROVEN"
			if a.Gone != "" {
				gone = "yes, " + a.Gone
			}
			if !a.Ended.IsZero() {
				ended = a.Ended.UTC().Format("2006-01-02 15:04")
				if row.Run.Command != "" {
					minutes = short(a.Ended.Sub(a.Began).Round(time.Minute).Minutes())
				}
			}
			for _, v := range a.Values {
				values = append(values, v.Name+" "+short(v.Value))
			}
		}
		result, more := row.result(), []string{}
		if len(row.Tries) > 1 {
			more = append(more, fmt.Sprintf("attempt %d", len(row.Tries)))
		}
		if row.Last != nil && row.Last.Continued > 0 {
			more = append(more, fmt.Sprintf("continued: %d", row.Last.Continued))
		}
		if len(more) > 0 {
			result += " (" + strings.Join(more, ", ") + ")"
		}
		if rel, err := filepath.Rel(r.Config.Root, evidence); err == nil && !strings.HasPrefix(rel, "..") {
			evidence = rel
		}
		fmt.Fprintf(&b, "| %s | %d | %s | %s | %s | %s | %s | %s | %s | %s |\n", row.Run.Key, row.Run.Gate, result, strings.Join(values, ", "), sum, row.regions(), ended, minutes, gone, evidence)
	}
	for _, left := range r.Left {
		fmt.Fprintf(&b, "\n**Resources can be left:** %s\n", left)
	}
	for _, key := range r.Waiting {
		fmt.Fprintf(&b, "\n**Not started in %s:** %s\n", names(r.Config.Regions), key)
	}
	for _, row := range r.Rows {
		if len(row.Failed) > 0 {
			fmt.Fprintf(&b, "\n**Failed in %s, and no pass there:** %s\n", names(row.Failed), row.Run.Key)
		}
	}
	b.WriteString("\n")
	for _, row := range r.Rows {
		if row.result() == passed || row.Skipped {
			continue
		}
		fmt.Fprintf(&b, "- **%s: %s.** %s\n", row.Run.Key, row.result(), row.Note)
		if len(row.Run.ByHand) > 0 && row.Last == nil {
			fmt.Fprintf(&b, "  By hand. Then use `record`. Missing for a command: %s\n", row.Run.Missing)
			for n, step := range row.Run.ByHand {
				fmt.Fprintf(&b, "  %d. %s\n", n+1, step)
			}
		}
	}
	return b.String()
}

// Plan shows what a start would do. It starts nothing.
func (c Config) Plan(runs []*Run) (string, error) {
	report, err := c.Table(runs)
	if err != nil {
		return "", err
	}
	chosen, _, err := c.selected(runs)
	if err != nil {
		return "", err
	}
	regions, err := c.choose(runs)
	if err != nil {
		return "", err
	}
	if err := report.possible(chosen, regions); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("Starts nothing. The time is the usual one, and the cost is an allowance.\n\n" + c.answer() + "| Test | State | Minutes | USD | After | How | Region |\n|---|---|---|---|---|---|---|\n")
	end, longest := map[string]int{}, 0
	for _, row := range report.Rows {
		r := row.Run
		if !slices.Contains(chosen, r) || !c.selects(r) {
			continue
		}
		how, state := "command", row.result()
		if len(r.ByHand) > 0 {
			how = "by hand"
		}
		if state == passed && regions[r].again {
			state += ", starts again"
		}
		begin := 0
		for _, key := range r.Needs {
			begin = max(begin, end[key])
		}
		if end[r.Key] = begin + r.Minutes; len(r.ByHand) == 0 {
			longest = max(longest, end[r.Key])
		}
		fmt.Fprintf(&b, "| %s | %s | %d | %s | %s | %s | %s |\n", r.Key, state, r.Minutes, short(r.USD), strings.Join(r.Needs, ", "), how, regions[r].region.Code())
	}
	round, err := c.round()
	if err != nil {
		return "", err
	}
	var places []string
	for _, p := range round {
		zone, err := p.New()
		if err != nil {
			return "", err
		}
		places = append(places, fmt.Sprintf("%s (zone in %s)", p, zone))
	}
	fmt.Fprintf(&b, "\nRegions for new attempts: %s.\n", strings.Join(places, ", "))
	fmt.Fprintf(&b, "\nOpen: %s USD. This round has %s USD already, and its limit is %d USD. The commands need %d minutes at least.\n",
		short(report.open(chosen)+report.repeated(chosen, regions)), short(report.USD), platform.RoundLimit, longest)
	return b.String(), nil
}

// Record saves the result of a run by hand. A value above its limit makes it a failure.
func (c Config) Record(runs []*Run, key, result string, values []Measured, evidence, gone string) error {
	i := slices.IndexFunc(runs, func(r *Run) bool { return r.Key == key })
	switch {
	case c.Check() != nil:
		return c.Check()
	case i < 0 || len(runs[i].ByHand) == 0:
		return fmt.Errorf("%q is not a run by hand", key)
	case result != passed && result != failed:
		return errors.New("the result is pass or fail")
	}
	for _, path := range []string{evidence, gone} {
		if info, err := os.Stat(path); err != nil || !filepath.IsAbs(path) || !info.Mode().IsRegular() || info.Size() == 0 {
			return errors.New("-evidence and -gone need absolute paths of files with content")
		}
	}
	r := runs[i]
	for _, m := range values {
		if !slices.ContainsFunc(r.Values, func(v Value) bool { return v.Name == m.Name }) {
			return fmt.Errorf("%s has no value %q", key, m.Name)
		}
	}
	for _, v := range r.Values {
		if result == passed && !slices.ContainsFunc(values, func(m Measured) bool { return m.Name == v.Name }) {
			return fmt.Errorf("the value %s is missing", v.Name)
		}
	}
	regions, err := c.choose(runs)
	if err = errors.Join(err, regions[r].problem); err != nil {
		return err
	}
	now := time.Now().UTC()
	a := &Attempt{Key: key, Region: regions[r].region, Image: c.Image, Commit: c.Commit, Profile: c.Profile, Registry: c.Registry, Began: now, Ended: now, USD: r.USD, Result: result, Gone: gone, Evidence: evidence, Values: values, Problems: r.over(values)}
	if len(a.Problems) > 0 {
		a.Result = failed
	}
	if err := os.MkdirAll(c.Root, 0o700); err != nil {
		return err
	}
	return c.add(runs, a)
}

// legacyImage is the release 19.0-v2. The case legacy updates a database from exactly this image.
const legacyImage = "bunnyway/magic-postgres:19.0-v2@sha256:16f40cdcd0e8e118b7c31c499a3996f2560fad2ad0a8a0713b080f763a8c00d3"

// Evidence combines the release runs from all roots. A root orders its own retries. There is no such
// order between roots, so a run with results in several roots must pass in each of them. This includes
// the results with the other initial image: they can refuse the record, but never give a pass to it.
func (c Config) Evidence(runs []*Run, roots []string) (string, error) {
	results := map[string]*Attempt{}
	last := c.Previous
	for _, root := range roots {
		c.Root, c.Previous = root, last
		if err := c.Check(); err != nil {
			return "", err
		}
		for _, initial := range []string{last, legacyImage} {
			c.Previous = initial
			report, err := c.Table(runs)
			if err != nil {
				return "", err
			}
			if len(report.Left) > 0 {
				return "", errors.New("a live attempt has no proof of cleanup")
			}
			for _, row := range report.Rows {
				a := row.Last
				if a == nil {
					continue
				}
				if a.Commit != c.Commit {
					return "", fmt.Errorf("%s has a different commit", a.Key)
				}
				if a.Result != passed || len(row.Failed) > 0 {
					return "", fmt.Errorf("%s did not pass in all required regions", a.Key)
				}
				// Table checks the contents of the file. Require the exact file of this run.
				files, err := a.find(row.Run.File)
				if err != nil || len(files) != 1 || files[0] != a.Evidence {
					return "", fmt.Errorf("%s needs one evidence file from its tool", a.Key)
				}
				if a.Gone != "evidence" && a.Gone != "cleanup" {
					return "", fmt.Errorf("%s has an unknown proof of cleanup", a.Key)
				}
				// All updates start from the last release, except update/legacy.
				want := last
				if a.Key == "update/legacy" {
					want = legacyImage
				}
				if results[a.Key] == nil && initial == want {
					results[a.Key] = a
				}
			}
		}
	}
	var b strings.Builder
	b.WriteString("run\tcommit\tdigest\tresult\tgone\n")
	for _, r := range runs {
		a := results[r.Key]
		if a == nil {
			return "", fmt.Errorf("%s has no result for this image", r.Key)
		}
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\n", a.Key, a.Commit, digest(a.Image), a.Result, a.Gone)
	}
	return b.String(), nil
}
