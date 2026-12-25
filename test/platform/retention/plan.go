package retention

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// zonePattern keeps the test away from the zones of all other runs.
var zonePattern = regexp.MustCompile(`^mpg-ret-[a-z0-9]{12}\z`)

// inventoryAge is how old the list of zones can be.
const inventoryAge = 15 * time.Minute

// Need is one proof that is missing for the deletion of old backups in the product.
type Need struct{ ID, What string }

// Missing has the open proofs. The product deletes without them. Remove an entry only
// together with the code and the test that prove it.
var Missing = []Need{
	{"R4", "All behaviour tests of test/s3 pass in a real zone. Three do not: Bunny sends its list without an XML namespace, so TestList and TestEmptyFolderStays cannot read it. TestConditionalWriteIsNoLock sometimes has only one winner."},
	{"R6", "The product itself deletes on Magic Containers after BACKUP_DAYS real days, with its real clock. The fixture cannot prove this."},
	{"R7", "A deletion while Postgres sends change files, and a restart directly after a deletion."},
	{"R8", "Two containers with the same place in S3. Nothing stops the second deletion."},
	{"R9", "Encrypted backups, more than 1000 files, more than one timeline, and the size of a real customer."},
}

// Spec is what the operator selects. It has no field for a secret.
type Spec struct {
	// Fixture is the folder of a fixture.
	Fixture string `json:"fixture"`
	// Zone is the name of a zone that does not exist yet.
	Zone string `json:"zone"`
	// Inventory has all zones of the account.
	Inventory Inventory `json:"inventory"`
}

// Inventory has only names, because the answer of the CLI has passwords.
type Inventory struct {
	At    time.Time `json:"at"`
	Zones []string  `json:"zones"`
}

// Plan checks all inputs, and returns the dry run. It connects to nothing, and
// writes nothing.
func Plan(path string, now time.Time) (string, error) {
	text, err := readFile(path)
	if err != nil {
		return "", err
	}
	var s Spec
	if err := json.Unmarshal(text, &s, json.RejectUnknownMembers(true)); err != nil {
		return "", errors.New("the specification does not have the known form")
	}
	if !zonePattern.MatchString(s.Zone) {
		return "", errors.New("zone: the name must be mpg-ret- and 12 small letters or numbers")
	}
	if age := now.Sub(s.Inventory.At); s.Inventory.Zones == nil || age < 0 || age > inventoryAge {
		return "", fmt.Errorf("inventory: the list of all zones is missing, or older than %s", inventoryAge)
	}
	for _, name := range s.Inventory.Zones {
		if strings.EqualFold(name, s.Zone) {
			return "", errors.New("zone: it exists already, so it is not a new sandbox")
		}
	}
	f, _, err := Load(s.Fixture)
	if err != nil {
		return "", err
	}
	if err := f.Check(now); err != nil {
		return "", err
	}
	selection, err := f.Select(now)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	line := func(format string, values ...any) { fmt.Fprintf(&b, format+"\n", values...) }
	line("Dry run. Nothing starts, and nothing is saved.\n")
	line("Place: %s/%s", s.Zone, f.Root())
	line("Image: %s", f.Image)
	line("Fixture: %s, with %d files. Usable until %s.", f.ID, len(f.Objects), f.Deadline().Add(-spare).UTC().Format(time.RFC3339))
	line("Delete: %d files, with the backups %s.", len(selection.Delete), strings.Join(selection.Old, ", "))
	line("Keep: %d files without a change. The oldest backup is %s.", len(selection.Keep), selection.Base.Label)
	line("Restore after the interruption, and again after the end:")
	for _, m := range f.Moments {
		target := m.Target
		if target == "" {
			target = "the last change"
		}
		line("- %s: %s, with the rows %s", m.Name, target, m.Rows)
	}
	line("Permission of the test program: %q\n", f.Phrase(s.Zone))
	b.WriteString(Blocked())
	return b.String(), nil
}

// Blocked lists what is missing.
func Blocked() string {
	var b strings.Builder
	fmt.Fprintln(&b, "BLOCKED as a proof for customers. Missing:")
	for _, n := range Missing {
		fmt.Fprintf(&b, "- %s %s\n", n.ID, n.What)
	}
	return b.String()
}
