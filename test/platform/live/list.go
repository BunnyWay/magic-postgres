// Package live starts all live tests of a release on one candidate image. tests.json is
// the list. Each test is an existing tool, or has steps for a person. This package only
// starts the tools, reads their evidence, and makes one table. The guide is
// test/platform/README.md.
package live

import (
	"bytes"
	_ "embed"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

//go:embed tests.json
var data []byte

// Test is one line of the list of a release.
type Test struct {
	Name  string `json:"name"`
	Gate  int    `json:"gate"` // The number in docs/release-gates.md.
	About string `json:"about"`
	Runs  []*Run `json:"runs"`
}

// Run is one part of a test, with its own evidence. It has a command, or steps by hand.
type Run struct {
	// Key is TEST/NAME.
	Key   string `json:"-"`
	Gate  int    `json:"-"`
	Name  string `json:"name"`
	About string `json:"about,omitzero"`
	// Cases are the names in the evidence ledger.
	Cases []string `json:"cases"`
	// Minutes is the usual time. USD is the allowance, and never a measured cost.
	Minutes int     `json:"minutes"`
	USD     float64 `json:"usd"`
	// Needs are runs that must pass first. After are runs that must only end first.
	Needs []string `json:"needs,omitzero"`
	After []string `json:"after,omitzero"`
	// Option is the option of the command that permits this run.
	Option string `json:"option,omitzero"`
	// OnlyIfLarger is a run with values that decide if this one is necessary.
	OnlyIfLarger string `json:"only_if_larger,omitzero"`

	// Command and Cleanup are split at spaces, and then get their values. No shell reads them.
	Command string `json:"command,omitzero"`
	Cleanup string `json:"cleanup,omitzero"`
	// File is the evidence below {runs}. Expect has the necessary value of each path in it.
	File   string            `json:"file,omitzero"`
	Expect map[string]string `json:"expect,omitzero"`
	// Gone is the path in Expect that proves that all resources are gone.
	Gone string `json:"gone,omitzero"`

	ByHand []string `json:"by_hand,omitzero"`
	// Missing is what a command for the steps by hand still needs.
	Missing string `json:"missing,omitzero"`

	Values []Value `json:"values,omitzero"`
}

// Value is one measured number. It is Path / Per * Factor. A star in Path takes the
// largest of all.
type Value struct {
	Name   string  `json:"name"`
	Path   string  `json:"path,omitzero"`
	Per    string  `json:"per,omitzero"`
	Factor float64 `json:"factor,omitzero"`
	// Max is the limit for a pass. LargerAbove makes the run with OnlyIfLarger necessary.
	Max         *float64 `json:"max,omitzero"`
	LargerAbove *float64 `json:"larger_above,omitzero"`
}

// List returns the runs in the order of tests.json.
func List() ([]*Run, error) { return parse(data) }

var (
	places = []string{"image", "previous", "usd", "outside", "bin", "repo", "folder", "runs", "dir", "cli", "home", "common", "program", "start"}
	place  = regexp.MustCompile(`\{([a-z]+)(?::([a-z0-9/-]+))?\}`)
)

func parse(text []byte) (runs []*Run, err error) {
	var tests []Test
	if err := json.Unmarshal(text, &tests, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("tests.json: %w", err)
	}
	known := map[string]*Run{}
	for _, t := range tests {
		for _, r := range t.Runs {
			r.Key, r.Gate = t.Name+"/"+r.Name, t.Gate
			if problem := r.problem(known); problem != "" {
				return nil, fmt.Errorf("tests.json: %s: %s", r.Key, problem)
			}
			known[r.Key] = r
			runs = append(runs, r)
		}
	}
	return runs, nil
}

func (r *Run) problem(known map[string]*Run) string {
	if known[r.Key] != nil || r.Name == "" || r.Minutes <= 0 || r.USD < 0 || r.Gate < 1 || r.Gate > 6 {
		return "it needs a new name, a gate, a time and a cost"
	}
	for _, key := range slices.Concat(r.Needs, r.After) {
		if known[key] == nil || known[key].Command == "" {
			return key + " must be an earlier run with a command"
		}
	}
	if key := r.OnlyIfLarger; key != "" && (known[key] == nil || !slices.ContainsFunc(known[key].Values, func(v Value) bool { return v.LargerAbove != nil })) {
		return key + " has no value that decides about it"
	}
	switch {
	case (r.Command == "") == (len(r.ByHand) == 0):
		return "it needs a command, or steps by hand"
	case r.Command == "" && r.Missing == "":
		return "it does not say what is missing for a command"
	case r.Command == "":
		return ""
	case r.Cleanup == "" || r.File == "" || r.USD == 0:
		return "a command needs a cleanup, a cost, and its evidence"
	case r.Gone == "" || r.Expect[r.Gone] == "" || r.Expect["result"] != "pass" && r.Expect["loss.result"] != "pass":
		return "the evidence must have a result, and the proof that all is gone"
	case !slices.ContainsFunc(slices.Collect(maps.Values(r.Expect)), func(v string) bool { return v == "{image}" || v == "{previous}" }):
		return "the evidence must have the image"
	}
	for _, m := range place.FindAllStringSubmatch(r.Command+r.Cleanup, -1) {
		if m[1] == "evidence" && slices.Contains(r.Needs, m[2]) || m[2] == "" && slices.Contains(places, m[1]) {
			continue
		}
		return "unknown value " + m[0]
	}
	return ""
}

// previous tells if the result depends on the previous image.
func (r *Run) previous() bool {
	return strings.Contains(r.Command, "{previous}")
}

// Measured is one number of the evidence.
type Measured struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// over returns the names of the values above a limit.
func (r *Run) over(got []Measured, limit func(Value) *float64) (names []string) {
	for _, v := range r.Values {
		for _, m := range got {
			if max := limit(v); m.Name == v.Name && max != nil && !(m.Value <= *max) {
				names = append(names, fmt.Sprintf("%s %s, limit %s", m.Name, short(m.Value), short(*max)))
			}
		}
	}
	return names
}

func forPass(v Value) *float64   { return v.Max }
func forLarger(v Value) *float64 { return v.LargerAbove }

func short(f float64) string {
	return strconv.FormatFloat(f, 'f', map[bool]int{true: 0, false: 3}[f == float64(int64(f))], 64)
}

// read compares one evidence file with the list. A problem names only the path, and
// never the text of the file.
func (r *Run) read(text []byte, image, previous string) (got []Measured, gone bool, problems []string) {
	var doc any
	if json.Unmarshal(bytes.TrimSpace(text), &doc) != nil {
		return nil, false, []string{"the evidence is not readable"}
	}
	for _, path := range slices.Sorted(maps.Keys(r.Expect)) {
		want, found := r.Expect[path], find(doc, path)
		good := len(found) == 1
		switch {
		case !good:
		case want == "{image}" || want == "{previous}":
			// The digest counts. The name in front of it can have a different tag.
			full := map[string]string{"{image}": image, "{previous}": previous}[want]
			have, _ := found[0].(string)
			if good = digest(have) != "" && digest(have) == digest(full); !good {
				problems = append(problems, path+" has a different digest")
				continue
			}
		default:
			good = fmt.Sprint(found[0]) == want
		}
		if !good {
			problems = append(problems, fmt.Sprintf("%s is not %s", path, want))
		} else if path == r.Gone {
			gone = true
		}
	}
	for _, v := range r.Values {
		value, ok := largest(find(doc, v.Path))
		if v.Per != "" && ok {
			per, known := largest(find(doc, v.Per))
			value, ok = value/per, known && per > 0
		}
		if v.Factor != 0 {
			value *= v.Factor
		}
		if ok {
			got = append(got, Measured{v.Name, value})
		} else if v.Max != nil || v.LargerAbove != nil {
			problems = append(problems, v.Name+" is not in the evidence")
		}
	}
	return got, gone, append(problems, r.over(got, forPass)...)
}

// find returns all values at a path such as changes.*.seconds.
func find(doc any, path string) []any {
	if path == "" {
		return []any{doc}
	}
	name, rest, _ := strings.Cut(path, ".")
	switch d := doc.(type) {
	case map[string]any:
		if next, ok := d[name]; ok {
			return find(next, rest)
		}
	case []any:
		var all []any
		for _, next := range d {
			if name == "*" {
				all = append(all, find(next, rest)...)
			}
		}
		return all
	}
	return nil
}

// largest reads numbers, also as a text such as 1024B.
func largest(found []any) (value float64, ok bool) {
	for _, f := range found {
		n, err := strconv.ParseFloat(strings.TrimSuffix(fmt.Sprint(f), "B"), 64)
		if err == nil && (!ok || n > value) {
			value, ok = n, true
		}
	}
	return value, ok
}

// digest returns sha256:..., or nothing. The retention tool leaves out the tag.
func digest(image string) string {
	name, sum, _ := strings.Cut(image, "@")
	if d := (platform.Spec{Image: image}).Digest(); d != "" {
		return d
	}
	return platform.Spec{Image: name + ":none@" + sum}.Digest()
}
