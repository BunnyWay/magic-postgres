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

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// This file selects the region of each run from the setting platform.Regions. The tools only get the result.

// roundFile has the regions of the round, for each later start with the same root folder.
const roundFile = "regions.json"

// ParseRegions reads the regions with a comma between them. It can only select from the setting. Their order has no effect.
func ParseRegions(text string) (list []base.Place, err error) {
	for name := range strings.SplitSeq(text, ",") {
		list = append(list, base.Place(name))
	}
	if err := checkRegions(list); err != nil {
		return nil, err
	}
	return listed(list), nil
}

func checkRegions(list []base.Place) error {
	for i, p := range list {
		if _, err := p.New(); err != nil || slices.Contains(list[:i], p) {
			return fmt.Errorf("the regions are some of %s, and each one only one time", names(platform.RegionNames()))
		}
	}
	return nil
}

// listed returns the regions that the setting has, in its order.
func listed(list []base.Place) []base.Place {
	return slices.DeleteFunc(platform.RegionNames(), func(p base.Place) bool { return !slices.Contains(list, p) })
}

func names(list []base.Place) string {
	var all []string
	for _, p := range list {
		all = append(all, p.Code())
	}
	return strings.Join(all, ", ")
}

// second is the region of the second computer: the next one of the setting after the region of the
// run. It is the same one only if the setting has no other.
func second(region base.Place) base.Place {
	all := platform.RegionNames()
	return all[(slices.Index(all, region)+1)%len(all)]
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
	return slices.ContainsFunc([]string{"{common}", "{start}", "{region}", "{readme}"}, func(s string) bool { return strings.Contains(r.Command, s) })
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
		want := region
		switch path {
		case "other_region":
			want = second(region)
			if want == region {
				problems = append(problems, "the second replica needs a different region")
			}
		case "zone_region":
			zone, err := region.New()
			if err != nil {
				problems = append(problems, "the region of the zone is unknown")
			}
			want = zone
		}
		// Each app of a list must have its region, so the numbers are the same.
		apps, found := find(doc, strings.TrimSuffix(path, ".region")), find(doc, path)
		if path == "region" && len(found) == 0 && !slices.Contains(platform.RegionNames(), region) {
			continue // An older run without a choice of its region. Its evidence does not have the field.
		}
		if len(found) == 0 || len(found) != len(apps) || slices.ContainsFunc(found, func(v any) bool { return v != string(want) }) {
			problems = append(problems, fmt.Sprintf("%s is not %s", path, want))
		}
	}
	return problems
}

// moves tells if the person selects one region for new attempts of single runs. All other runs
// keep their regions.
func (c Config) moves() bool {
	return len(c.Regions) == 1 && len(c.Only) > 0 && !slices.ContainsFunc(c.Only, func(s string) bool { return !strings.Contains(s, "/") })
}

// round returns the regions for new attempts in this root folder. An older root folder can have
// regions that the setting does not have now. They get no new attempt.
func (c Config) round() ([]base.Place, error) {
	text, err := os.ReadFile(filepath.Join(c.Root, roundFile))
	if errors.Is(err, os.ErrNotExist) {
		if len(c.Regions) == 0 || c.moves() {
			return platform.RegionNames(), nil
		}
		return listed(c.Regions), nil
	}
	var saved []base.Place
	if err != nil || json.Unmarshal(text, &saved) != nil || len(saved) == 0 || slices.ContainsFunc(saved, func(p base.Place) bool { return p == "" || p.Check() != nil }) {
		return nil, errors.New(roundFile + " is damaged, so the regions of this root folder are unknown")
	}
	if saved = listed(saved); len(saved) == 0 {
		saved = platform.RegionNames()
	}
	if len(c.Regions) > 0 && !c.moves() && !slices.Equal(listed(c.Regions), saved) {
		return nil, fmt.Errorf("new runs of this root folder are in %s. Use the same regions or a new root folder, or select single runs with -only TEST/RUN and one region", names(saved))
	}
	return saved, nil
}

// keep writes the regions of the round before its first run.
func (c Config) keep() error {
	if c.moves() {
		return nil
	}
	unlock, err := lock(filepath.Join(c.Root, "lock"), true)
	if err != nil {
		return err
	}
	defer unlock.Close()
	file := filepath.Join(c.Root, roundFile)
	round, err := c.round() // A different process can be the first one.
	if err != nil {
		return err
	}
	if _, err := os.Lstat(file); err == nil {
		return nil
	}
	text, err := json.Marshal(round)
	if err != nil {
		return err
	}
	fresh := filepath.Join(c.Root, ".new-"+roundFile)
	return errors.Join(os.WriteFile(fresh, append(text, '\n'), 0o600), os.Rename(fresh, file))
}

// choice is the region for the next attempt of a run.
type choice struct {
	// region is the one of the record for a pass, and for an attempt that continues. A new
	// attempt has a region of the setting, or a problem.
	region base.Place
	// asked is a run in the region that the person selected for it. again starts it also after a pass.
	asked, again bool
	problem      error
}

// choose returns the region of each run, always from the complete list. So -only changes nothing.
func (c Config) choose(runs []*Run) (map[*Run]choice, error) {
	round, err := c.round()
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
		record := last != nil && (last.Result == passed || c.continues(r, last))
		if last == nil && len(list) > 0 {
			last = list[len(list)-1]
		}
		var used []base.Place
		for _, key := range r.uses() {
			if by[key] != nil {
				used = append(used, all[by[key]].region)
			}
		}
		again := last != nil && slices.Contains(platform.RegionNames(), last.Region) // A new attempt stays in the region of the last one.
		switch {
		case x.asked:
			x.region = c.Regions[0]
			x.again = last != nil && last.Region.Code() != x.region.Code()
			x.problem = occupied(list, x.region)
		case record:
			x.region = last.Region
		case again:
			x.region = last.Region
		case len(used) > 0:
			x.region = used[0]
		default:
			x.region = turns[r]
		}
		if x.asked || !record {
			if slices.ContainsFunc(used, func(p base.Place) bool { return p.Code() != x.region.Code() }) && x.problem == nil {
				x.problem = fmt.Errorf("its region is %s, and it uses the evidence of %s, and they are in different regions. Start it with -only %s and one region", x.region.Code(), strings.Join(r.uses(), " and "), r.Key)
			}
			if _, err := x.region.New(); err != nil && x.problem == nil {
				x.problem = fmt.Errorf("it uses the evidence of %s from %s, and a new run is only in %s. Start it with -only %s and one region", strings.Join(r.uses(), " and "), x.region.Code(), names(platform.RegionNames()), r.Key)
			}
		}
		all[r] = x
	}
	return all, nil
}

// turns gives the regions of the round in turn. All runs that share evidence get one region.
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
	all, of := map[*Run]base.Place{}, map[*Run]base.Place{}
	for _, r := range runs {
		if of[group[r]] == "" {
			of[group[r]] = round[len(of)%len(round)]
		}
		all[r] = of[group[r]]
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
