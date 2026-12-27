package update

import "github.com/BunnyWay/magic-postgres/test/platform/checks/facts"

// These are short names for the shared check of the facts. The tool recoveryguard still uses
// them. They go away when it uses the shared check itself.
const (
	ExtensionScript = facts.InstallScript
	FactsScript     = facts.Script
)

var (
	FactNames   = facts.Names
	CheckFacts  = facts.Check
	WriteScript = facts.WriteScript
	Sum         = facts.Sum
)
