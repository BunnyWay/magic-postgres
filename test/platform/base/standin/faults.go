package standin

import "testing"

// Fault is a fault that can happen to each tool.
type Fault struct {
	Name string
	// Zone is true if only a run with a zone can have it.
	Zone bool
	// Own is true if the account cannot plant it: a test of the tool stops or repeats the run.
	Own bool

	lose string // The command that works, but has no answer.
}

// Faults is the only list of the common faults. A new row reaches each tool with Each.
var Faults = []Fault{
	{Name: "public"},
	{Name: "pull zone", Zone: true},
	{Name: "second app"}, // The second deployment creates it.
	{Name: "other name of the app"},
	{Name: "other name of the zone", Zone: true},
	{Name: "volume stays attached"}, // After a stop.
	{Name: "lost creation of the app", lose: "apps deploy"},
	{Name: "lost creation of the zone", lose: "storage zones create", Zone: true},
	{Name: "lost stop", lose: "apps undeploy"},
	{Name: "lost deletion of the app", lose: "apps delete"},
	{Name: "lost deletion of the zone", lose: "storage zones delete", Zone: true},
	{Name: "app stays"},
	{Name: "zone stays", Zone: true},
	{Name: "404 for a different app"},
	{Name: "volume stays"},  // After the deletion of its app.
	{Name: "second volume"}, // It has the name of the first one.
	{Name: "new volume"},    // The second deployment replaces the first one.
	{Name: "stop at each command", Own: true},
	{Name: "killed, then cleanup", Own: true},
	{Name: "too many open runs", Own: true},
	{Name: "foreign names"}, // A foreign app and zone, whose names begin with the ones of the run.
	{Name: "secret in an answer"},
	{Name: "other version"}, // Of the CLI.
}

// Plant puts the fault into the account.
func (f Fault) Plant(c *Account) {
	if f.lose != "" {
		c.Lose = f.lose
	} else {
		c.Fault = f.Name
	}
}

// Each does one test for each row of Faults. table has what the tool expects for a row, or its
// reason why the row does not apply. A row that is missing there is an error, so a tool cannot
// forget a new one.
func Each[E any](t *testing.T, table map[string]E, do func(*testing.T, Fault, E)) {
	known := map[string]bool{}
	for _, f := range Faults {
		known[f.Name] = true
		if e, ok := table[f.Name]; !ok {
			t.Errorf("the tool says nothing about the common fault %q", f.Name)
		} else {
			t.Run(f.Name, func(t *testing.T) { do(t, f, e) })
		}
	}
	for name := range table {
		if !known[name] {
			t.Errorf("%q is no common fault", name)
		}
	}
}
