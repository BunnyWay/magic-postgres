package live

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// This file selects the region of each run. The tools only get the result.

// roundFile has the regions of the round, for each later start with the same root folder.
const roundFile = "regions.json"

// ParseRegions reads "DE,PL,ES". Their order has no effect.
func ParseRegions(text string) (list []base.Place, err error) {
	for name := range strings.SplitSeq(text, ",") {
		list = append(list, base.Place(name))
	}
	return ordered(list), checkRegions(list)
}

func checkRegions(list []base.Place) error {
	for i, p := range list {
		if p == "" || p.Check() != nil || slices.Contains(list[:i], p) {
			return fmt.Errorf("the regions are some of %s, and each one only one time", names(base.Places))
		}
	}
	return nil
}

// ordered gives the regions the order of base.Places.
func ordered(list []base.Place) []base.Place {
	return slices.SortedFunc(slices.Values(list), func(a, b base.Place) int {
		return slices.Index(base.Places, a) - slices.Index(base.Places, b)
	})
}

func names(list []base.Place) string {
	var all []string
	for _, p := range list {
		all = append(all, p.Code())
	}
	return strings.Join(all, ", ")
}

// common returns the regions that are in both lists.
func common(a, b []base.Place) []base.Place {
	return slices.DeleteFunc(slices.Clone(a), func(p base.Place) bool { return !slices.Contains(b, p) })
}

var evidenceOf = regexp.MustCompile(`\{evidence:([a-z0-9/-]+)\}`)

// uses returns the runs that give this run their evidence. It has their region.
func (r *Run) uses() (keys []string) {
	for _, m := range evidenceOf.FindAllStringSubmatch(r.Command, -1) {
		keys = append(keys, m[1])
	}
	return keys
}

// takes tells if the command gives the region to its tool.
func (r *Run) takes() bool {
	return slices.ContainsFunc([]string{"{common}", "{start}", "{region}"}, func(s string) bool { return strings.Contains(r.Command, s) })
}

// regionProblem finds an error of the list.
func (r *Run) regionProblem() string {
	switch all := len(r.Regions) == len(base.Places); {
	case !slices.Contains(r.Regions, base.Region) || checkRegions(r.Regions) != nil:
		return "it must permit DE, and only known regions"
	case all == (r.RegionLimit != ""):
		return "it needs a reason for its regions, but only if it does not permit all"
	case len(r.Regions) > 1 && r.Command != "" && (!r.takes() || len(r.RegionIn) == 0):
		return "with more than one region, its command must take the region, and its evidence must name it"
	}
	return ""
}

// placed proves that the evidence names the selected region at each path of the list.
func (r *Run) placed(text []byte, region base.Place) (problems []string) {
	if region == "" || !r.takes() {
		return nil
	}
	var doc any
	if json.Unmarshal(text, &doc) != nil {
		return []string{"the evidence is not readable"}
	}
	for _, path := range r.RegionIn {
		// Each app of a list must have its region, so the numbers are the same.
		apps, found := find(doc, strings.TrimSuffix(path, ".region")), find(doc, path)
		if len(found) == 0 || len(found) != len(apps) || slices.ContainsFunc(found, func(v any) bool { return v != string(region) }) {
			problems = append(problems, fmt.Sprintf("%s is not %s", path, region))
		}
	}
	return problems
}

// moves tells if the person selects one region for new attempts of single runs. All other runs
// keep their regions.
func (c Config) moves() bool {
	return len(c.Regions) == 1 && len(c.Only) > 0 && !slices.ContainsFunc(c.Only, func(s string) bool { return !strings.Contains(s, "/") })
}

// round returns the regions of this root folder. Nothing means that each run is in DE.
func (c Config) round(runs []*Run) ([]base.Place, error) {
	text, err := os.ReadFile(filepath.Join(c.Root, roundFile))
	var saved []base.Place
	switch {
	case errors.Is(err, os.ErrNotExist):
		if len(c.Regions) == 0 || c.moves() {
			return nil, nil
		}
		for _, r := range runs {
			list, err := c.attempts(r.Key)
			if err != nil {
				return nil, err
			}
			if slices.ContainsFunc(list, func(a *Attempt) bool { return a.Region == "" }) {
				saved = []base.Place{base.Region} // An earlier start had no option.
			}
		}
		if saved == nil {
			return c.Regions, nil
		}
	case err != nil || json.Unmarshal(text, &saved) != nil || len(saved) == 0 || checkRegions(saved) != nil:
		return nil, errors.New(roundFile + " is damaged, so the regions of this root folder are unknown")
	}
	if len(c.Regions) > 0 && !c.moves() && !slices.Equal(ordered(c.Regions), saved) {
		return nil, fmt.Errorf("the runs of this root folder are in %s. Use the same regions or a new root folder, or select single runs with -only TEST/RUN and one region", names(saved))
	}
	return saved, nil
}

// keep writes the regions of the round before its first run.
func (c Config) keep(runs []*Run) error {
	if len(c.Regions) == 0 || c.moves() {
		return nil
	}
	unlock, err := lock(filepath.Join(c.Root, "lock"), true)
	if err != nil {
		return err
	}
	defer unlock.Close()
	round, err := c.round(runs) // A different process can be the first one.
	if err != nil {
		return err
	}
	text, err := json.Marshal(ordered(round))
	if err != nil {
		return err
	}
	fresh := filepath.Join(c.Root, ".new-"+roundFile)
	return errors.Join(os.WriteFile(fresh, append(text, '\n'), 0o600), os.Rename(fresh, filepath.Join(c.Root, roundFile)))
}

// choice is the region for the next attempt of a run.
type choice struct {
	// region is empty in a round without the option. That is DE.
	region base.Place
	// asked is a run in the region that the person selected for it. again starts it also after a pass.
	asked, again bool
	problem      error
}

// choose returns the region of each run, always from the complete list. So -only changes nothing.
func (c Config) choose(runs []*Run) (map[*Run]choice, error) {
	round, err := c.round(runs)
	if err != nil {
		return nil, err
	}
	by, asked := map[string]*Run{}, map[*Run]bool{}
	for _, r := range runs {
		by[r.Key] = r
	}
	if c.moves() {
		for _, r := range slices.Backward(runs) { // A run is always after the ones that it uses.
			if asked[r] = asked[r] || slices.Contains(c.Only, r.Key); asked[r] {
				for _, key := range r.uses() {
					if by[key] != nil {
						asked[by[key]] = true
					}
				}
			}
		}
	}
	turns, all := turns(runs, by, round), map[*Run]choice{}
	for _, r := range runs {
		list, err := c.attempts(r.Key)
		if err != nil {
			return nil, err
		}
		x, last := choice{asked: asked[r]}, c.latest(r, list)
		done := last != nil && last.Result == passed
		if last == nil && len(list) > 0 {
			last = list[len(list)-1]
		}
		var used []base.Place
		for _, key := range r.uses() {
			if by[key] != nil {
				used = append(used, all[by[key]].region)
			}
		}
		switch different := func(p base.Place) bool { return p.Code() != x.region.Code() }; {
		case x.asked:
			x.region = c.Regions[0]
			x.again = last != nil && last.Region.Code() != x.region.Code()
			x.problem = occupied(list, x.region)
		case done:
			x.region = last.Region
		case len(used) > 0:
			if x.region = used[0]; last != nil { // The record of a run decides, also if other runs moved.
				x.region = last.Region
			}
			if slices.ContainsFunc(used, different) {
				x.problem = fmt.Errorf("its region is %s, and it uses the evidence of %s, and they are in different regions. Start it with -only %s and one region", x.region.Code(), strings.Join(r.uses(), " and "), r.Key)
			}
		case last != nil:
			x.region = last.Region
		case len(round) > 0:
			if x.region = turns[r]; x.region == "" {
				x.problem = fmt.Errorf("the round has only %s, and this run permits only %s%s", names(round), names(r.Regions), r.limit())
			}
		}
		if x.problem == nil && !slices.Contains(r.Regions, base.Place(x.region.Code())) {
			x.problem = fmt.Errorf("%s is not possible, because this run permits only %s%s", x.region.Code(), names(r.Regions), r.limit())
		}
		all[r] = x
	}
	return all, nil
}

func (r *Run) limit() string {
	if r.RegionLimit == "" {
		return ""
	}
	return ". Reason: " + r.RegionLimit
}

// turns gives the regions of the round in turn. All runs that share evidence get one region. An
// empty region is a run without a possible one.
func turns(runs []*Run, by map[string]*Run, round []base.Place) map[*Run]base.Place {
	group := map[*Run]*Run{}
	for _, r := range runs {
		group[r] = r
	}
	for _, r := range runs {
		for _, key := range r.uses() {
			if by[key] == nil {
				continue
			}
			from, to := group[by[key]], group[r]
			for o, g := range group {
				if g == from {
					group[o] = to
				}
			}
		}
	}
	all, turn := map[*Run]base.Place{}, 0
	done := map[*Run]bool{}
	for _, r := range runs {
		if done[group[r]] {
			continue
		}
		done[group[r]] = true
		possible := ordered(round)
		for _, o := range runs {
			if group[o] == group[r] {
				possible = common(possible, o.Regions)
			}
		}
		if len(possible) == 0 {
			continue
		}
		for _, o := range runs {
			if group[o] == group[r] {
				all[o] = possible[turn%len(possible)]
			}
		}
		if len(possible) > 1 {
			turn++
		}
	}
	return all
}

// occupied refuses a different region while an earlier attempt can still have resources there. An
// attempt that ended gets its cleanup first, and without its proof nothing starts.
func occupied(list []*Attempt, region base.Place) error {
	for _, a := range list {
		if a.Result == running && a.Region.Code() != region.Code() {
			return fmt.Errorf("an attempt in %s can still have resources, so %s is not possible. Start the run one time without -regions", a.Region.Code(), region.Code())
		}
	}
	return nil
}

// waiting returns the runs that the person moved, and that have no attempt in this region yet.
func (c Config) waiting(runs []*Run) (keys []string, err error) {
	if !c.moves() {
		return nil, nil
	}
	regions, err := c.choose(runs)
	for _, r := range runs {
		if regions[r].again {
			keys = append(keys, r.Key)
		}
	}
	return keys, err
}

// possible refuses the selected runs that have no region, before any cost.
func (r Report) possible(chosen []*Run, regions map[*Run]choice) error {
	for _, row := range r.Rows {
		if x := regions[row.Run]; x.problem != nil && slices.Contains(chosen, row.Run) && r.Config.selects(row.Run) && (row.result() != passed || x.again) {
			return fmt.Errorf("nothing started: %s: %w", row.Run.Key, x.problem)
		}
	}
	return nil
}

// repeated is the cost of the runs that passed, and start again in a different region.
func (r Report) repeated(chosen []*Run, regions map[*Run]choice) (sum float64) {
	for _, row := range r.Rows {
		if row.result() == passed && regions[row.Run].again && slices.Contains(chosen, row.Run) && r.Config.selects(row.Run) {
			sum += row.Run.USD
		}
	}
	return sum
}
