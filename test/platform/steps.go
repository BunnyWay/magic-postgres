package platform

import (
	"fmt"
	"slices"
	"strings"
)

// Line returns the command as text for a person.
func (c Command) Line() string { return line(c.args) }

func line(args []string) string {
	words := []string{"bunny"}
	for _, a := range args {
		if !strings.HasPrefix(a, "--") {
			a = quote(a)
		}
		words = append(words, a)
	}
	return strings.Join(words, " ")
}

// Steps returns the plan of a run as text. It has names and IDs that do not
// exist yet, so nobody can use it as a script.
func (s Spec) Steps() (steps []string) {
	app := Resource{ID: "<ID of the app>", Name: "<run>-db"}
	volume := Resource{ID: "<ID of the volume>", App: app.ID}
	zone := Resource{ID: "<ID of the zone>", Name: "<run>-backup"}
	call := func(why string, op Op, r Resource) {
		args, _ := s.args(op, r)
		steps = append(steps, fmt.Sprintf("%s\n    %s", why, line(args)))
	}
	say := func(format string, args ...any) { steps = append(steps, fmt.Sprintf(format, args...)) }

	say("Verify the image: read the manifest, compare its digest, and prove that the package is private")
	call("List what exists already. The run never changes it", ListApps, app)
	call("The same for the zones", ListZones, zone)
	say("Check the cost of all runs again, directly before each creation: the bill, or the allocations")
	call("Save the name, then create the zone", CreateZone, zone)
	call("Read it back", ListZones, zone)
	say("Save the names of the app, complete a file from the folder templates, and compare it with the plan. The command is config")
	call("Then create the app with its volume", DeployApp, app)
	call("Read the app back", ListApps, app)
	call("Read the volume back", ListVolumes, volume)
	call("Compare the image, and record the limits", ShowApp, app)
	if s.Template == Scale {
		say("Run the scale test. The command handoff shows its steps")
	}
	for _, c := range Cases(s.Template) {
		say("Case %s", c)
	}
	say("Clean up, also after a failure. Compare the ID and the name in a new list before each deletion")
	call("Stop the app", UndeployApp, app)
	call("Delete the volume", RemoveVolume, volume)
	call("Delete the app", DeleteApp, app)
	call("Delete the zone", DeleteZone, zone)
	say("Wait %v, and list everything again. Close the run only if nothing is left", settle)
	say("Record the bill, if the run started with one")
	return steps
}

// Unknown returns the work before a real run, one line for each gap.
func Unknown() (list []string) {
	for _, g := range Gaps {
		where := "all commands"
		if len(g.Ops) < len(Ops) {
			var names []string
			for _, op := range g.Ops {
				names = append(names, string(op))
			}
			where = strings.Join(names, ", ")
		}
		list = append(list, where+": "+g.Missing)
	}
	return slices.Concat(list, OtherGaps)
}
