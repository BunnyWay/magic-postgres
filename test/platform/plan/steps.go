package plan

import (
	"fmt"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Line returns the command as text for a person.
func Line(c platform.Command) string { return line(c.Args()) }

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
	app := platform.Resource{ID: "<ID of the app>", Name: "<run>-db"}
	volume := platform.Resource{ID: "<ID of the volume>", App: app.ID}
	zone := platform.Resource{ID: "<ID of the zone>", Name: "<run>-backup"}
	call := func(why string, op platform.Op, r platform.Resource) {
		steps = append(steps, fmt.Sprintf("%s\n    %s", why, line(s.form().Args(op, r))))
	}
	say := func(format string, args ...any) { steps = append(steps, fmt.Sprintf(format, args...)) }

	say("Verify the image: read the manifest, compare its digest, and prove that the package is private")
	call("List what exists already. The run never changes it", platform.ListApps, app)
	call("The same for the zones", platform.ListZones, zone)
	say("Check the cost of the run again, directly before each creation")
	call("Save the name, then create the zone", platform.CreateZone, zone)
	call("Read it back", platform.ListZones, zone)
	say("Save the names of the app, complete a file from the folder templates, and compare it with the plan. The command is config")
	call("Then create the app with its volume", platform.DeployApp, app)
	call("Read the app back", platform.ListApps, app)
	call("Read the volume back", platform.ListVolumes, volume)
	call("Compare the image, and record the limits", platform.ShowApp, app)
	if s.Template == Scale {
		say("Run the scale test. The command handoff shows its steps")
	}
	for _, c := range Cases(s.Template) {
		say("Case %s", c)
	}
	say("Clean up, also after a failure. Compare the ID and the name in a new list before each deletion")
	call("Stop the app", platform.UndeployApp, app)
	call("Delete the volume", platform.RemoveVolume, volume)
	call("Delete the app", platform.DeleteApp, app)
	call("Delete the zone", platform.DeleteZone, zone)
	say("Wait %v, and list everything again. Close the run only if nothing is left", settle)
	say("Record the bill, if the run started with one")
	return steps
}

// Unknown returns the work before a real run, one line for each gap.
func Unknown() (list []string) {
	for _, g := range platform.Gaps {
		where := "all commands"
		if len(g.Ops) < len(platform.Ops) {
			var names []string
			for _, op := range g.Ops {
				names = append(names, string(op))
			}
			where = strings.Join(names, ", ")
		}
		list = append(list, where+": "+g.Missing)
	}
	return slices.Concat(list, platform.OtherGaps)
}
