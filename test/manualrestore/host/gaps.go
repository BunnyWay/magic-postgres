package host

import "strings"

// Blockers stop a real run before the first command. The list is empty: the live
// checks of README.md passed with the CLI 0.22.0. Add a line if a check fails later.
var Blockers []string

// Guarded are unknown facts. If one of them is different, the run stops with
// an error, and cleans up.
var Guarded = []string{
	"Profile: if it has its own api_url. The driver never opens the login of the CLI, so the operator must know this.",
	"Zone: only the list can prove its deletion, and nobody knows if the list has pages.",
	"Credentials: the values in the file .env. The driver wants the address and the name of the region of the zone, and the name of the zone.",
	"Stop: if containerInstances of a stopped app is always an empty list. The live check saw inactive, no instance, and attachedInstancesCount 0. The driver wants all three, several times.",
	"Stop: the small drill does not read the log, so MP215 is not checked. The unchanged list of the backups in recover.sh is the second proof.",
	"Jobs: if a restart of the container keeps the pod. The driver then finds no job.sh, and stops the run. It never starts the job again.",
	"Cleanup: if the 404 for a deleted app always has the recorded text. With a different one, the cleanup ends as incomplete.",
	"Image: the driver compares the name, the digest and the registry ID, but does not ask the registry who can read the image.",
	"Times: all limits are assumptions.",
}

// GapText returns all gaps for a person.
func GapText() string {
	blocks := "Nothing blocks a real run."
	if len(Blockers) > 0 {
		blocks = "Blocks a real run:\n- " + strings.Join(Blockers, "\n- ")
	}
	return blocks + "\n\nUnknown, and the run stops if it is different:\n- " + strings.Join(Guarded, "\n- ") + "\n"
}
