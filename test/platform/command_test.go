package platform

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func help(t *testing.T, name string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join("testdata", "help", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

var testTarget = Resource{ID: "id1", Name: "name1", App: "app1"}

// TestCommandsAreInTheHelp compares each command with the recorded help of the
// installed CLI. So nobody can invent an option.
func TestCommandsAreInTheHelp(t *testing.T) {
	if version, _, _ := strings.Cut(help(t, "version"), " "); version != HelpVersion {
		t.Errorf("the help is from %s, and HelpVersion is %s", version, HelpVersion)
	}
	for _, op := range append(slices.Clone(Ops), ListEndpoints, GetApp) {
		c, err := testSpec(Sidecar).Command(op, testTarget)
		if err != nil {
			t.Fatal(err)
		}
		command, _ := strings.CutSuffix(string(op), " GET") // The method is an argument.
		text := help(t, strings.ReplaceAll(command, " ", "-"))
		usage, _, _ := strings.Cut(text, "\n")
		if !strings.HasPrefix(usage+" ", "bunny "+command+" ") {
			t.Errorf("%s: the help is for %q", op, usage)
		}
		words, args := strings.Fields(command), c.Args()
		if !slices.Equal(args[:len(words)], words) {
			t.Errorf("%s: wrong arguments %q", op, args)
		}
		positional := 0
		for i := len(words); i < len(args); i++ {
			if !strings.HasPrefix(args[i], "--") {
				positional++
				continue
			}
			option := regexp.MustCompile(`(?m)^ +(-\w, +)?` + regexp.QuoteMeta(args[i]) + ` `)
			// The help has --no-link only in the text of --link.
			if !option.MatchString(text) && !(args[i] == "--no-link" && strings.Contains(text, "--no-link to skip without prompting")) {
				t.Errorf("%s: the help has no option %s", op, args[i])
			}
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
				i++ // the value of the option
			}
		}
		if allowed := strings.Count(usage, "[") + strings.Count(usage, "<"); positional > allowed {
			t.Errorf("%s: %d positional arguments, and the help has %d", op, positional, allowed)
		}
		if i := slices.Index(args, "--profile"); i < 0 || args[i+1] != "magic-test" {
			t.Errorf("%s: no explicit profile in %q", op, args)
		}
		if op.changes() && op != DeployApp && !slices.Contains(args, "--force") {
			t.Errorf("%s: a prompt can stop it", op)
		}
		for _, never := range []string{"--api-key", "--verbose", "--allow-split-volumes", "--registry", "--dockerfile", "--pull-zone"} {
			if slices.Contains(args, never) {
				t.Errorf("%s: uses %s", op, never)
			}
		}
	}
}

// TestCommandRefusesStrangeValues shows that no value becomes an option.
func TestCommandRefusesStrangeValues(t *testing.T) {
	for _, bad := range []string{"", "--force", "-f", "a b", "a;b", "$(x)", "a\n", "a/../b", "?", strings.Repeat("a", 100)} {
		for op, target := range map[Op]Resource{
			DeleteApp:    {ID: bad, Name: "n"},
			DeleteZone:   {ID: bad, Name: "n"},
			CreateZone:   {Name: bad},
			DeployApp:    {Name: bad},
			RemoveVolume: {ID: "v", App: bad},
			ListVolumes:  {App: bad},
		} {
			if c, err := testSpec(Sidecar).Command(op, target); err == nil {
				t.Errorf("%s accepts %q: %q", op, bad, c.Args())
			}
		}
	}
	if _, err := testSpec(Sidecar).Command("apps console", testTarget); err == nil {
		t.Error("an unknown command is accepted")
	}
}

func TestCommandIsImmutable(t *testing.T) {
	c, err := testSpec(Sidecar).Command(DeleteApp, testTarget)
	if err != nil {
		t.Fatal(err)
	}
	c.Args()[0] = "x"
	if c.Args()[0] != "apps" {
		t.Error("a caller can change the command")
	}
}

// TestEachCommandHasAGap shows that no command counts as ready for a real
// account. Remove this test only together with the live wiring.
func TestEachCommandHasAGap(t *testing.T) {
	for _, op := range Ops {
		if len(op.Gaps()) == 0 {
			t.Errorf("%s has no gap", op)
		}
	}
}

// TestMissingAnswers shows that the missing work names the fields for each
// command with an unknown answer, and only for those.
func TestMissingAnswers(t *testing.T) {
	for _, op := range Ops {
		_, known := listFields[op]
		named := slices.ContainsFunc(op.Gaps(), func(s string) bool { return strings.HasPrefix(s, "The answer: ") })
		if known == named {
			t.Errorf("%s: known=%v, and named as missing=%v", op, known, named)
		}
	}
}
