package platform

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// HelpVersion is the version of the Bunny CLI in testdata/help. A test compares
// each command with this help. To record it again, use testdata/record-help.sh.
const HelpVersion = "0.25.1"

// Kind is the type of a resource.
type Kind string

const (
	App    Kind = "app"
	Zone   Kind = "zone"
	Volume Kind = "volume"
)

// Resource is one item in a list of the platform.
type Resource struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// App is the ID of the app of a volume.
	App string `json:"app,omitempty"`
}

// Op is one command of the Bunny CLI. No other command exists for a run.
type Op string

const (
	ListApps     Op = "apps list"
	ShowApp      Op = "apps show"
	ListVolumes  Op = "apps volumes list"
	ListZones    Op = "storage zones list"
	CreateZone   Op = "storage zones create"
	DeployApp    Op = "apps deploy"
	UndeployApp  Op = "apps undeploy"
	RemoveVolume Op = "apps volumes remove"
	DeleteApp    Op = "apps delete"
	DeleteZone   Op = "storage zones delete"
)

// These two only read, and are only for Compare and Absent. They are not in Ops, and
// no run uses them.
const (
	ListEndpoints Op = "apps endpoints list"
	// GetApp is one request for the exact app. ShowApp makes two, so its error does
	// not say which one failed.
	GetApp Op = "api GET"
)

// Ops has all commands of a run.
var Ops = []Op{ListApps, ShowApp, ListVolumes, ListZones, CreateZone, DeployApp, UndeployApp, RemoveVolume, DeleteApp, DeleteZone}

func (op Op) changes() bool {
	return !slices.Contains([]Op{ListApps, ShowApp, GetApp, ListVolumes, ListEndpoints, ListZones}, op)
}

// Gap is something that nobody recorded from the CLI or from the platform. A
// command with a gap never changes a real account.
type Gap struct {
	Ops     []Op
	Missing string
}

// seenLess has the commands without a record of the update notice.
var seenLess = slices.DeleteFunc(slices.Clone(Ops), func(op Op) bool { return op == ListApps || op == ListZones })

// Gaps is the work before a real run.
var Gaps = []Gap{
	{[]Op{CreateZone}, "The answer: Id, Name, and Region of the new zone, and if it also has passwords."},
	{[]Op{DeployApp}, "The answer: a success has id, deployed, image, and endpoints. Unknown is if it can have the name, if other text is on stdout, and what a partial failure returns after the app exists."},
	{[]Op{ListVolumes}, "The answer: an empty list is weak: the CLI also shows it for an answer without volumes, the API has no error for an unknown app, and a next page is lost."},
	{[]Op{ShowApp}, "The answer: the fields for the runtime, and for the CPU and memory limits."},
	{[]Op{ListEndpoints}, "The form of an endpoint. Only the empty list was seen, so a public app is refused."},
	{[]Op{GetApp}, "The answer: the raw text for an app, and for a missing one. The canary recorded only the status 404. The form is from the source of the CLI and the description of the API."},
	{[]Op{UndeployApp}, "The answer: a success has id and undeployed, but the stop comes later. Unknown is how long it takes, and the error for an unknown app."},
	{[]Op{RemoveVolume}, "The answer: ID of the volume, if it is already gone, and the error for a volume that is in use or unknown."},
	{[]Op{DeleteApp}, "The answer: a success has id and deleted, but the deletion comes later. Unknown is how long it takes, and the error for an unknown app."},
	{[]Op{DeleteZone}, "The answer: Id and Name of the zone, if it is already gone, and the error for an unknown one."},
	{Ops, "Exit codes, and what happens if the profile does not exist. A fall back to a different account is not acceptable. An unknown command prints the help, and ends with 0."},
	{Ops, "A way to prove which account the profile uses, and that it is not a trial account. The answer of whoami is unknown."},
	{seenLess, "If the update notice goes to stdout, like with --version. It did not in the two lists. The parser refuses it."},
	{[]Op{ListApps, ListVolumes, ListZones}, "If the list is complete, or only the first page. A partial list never proves an absence."},
	{[]Op{CreateZone, DeployApp}, "Permitted names: length, characters, and if the platform changes them."},
	{[]Op{CreateZone}, "If --force without --pull-zone really creates no pull zone."},
	{[]Op{DeployApp}, "If the platform accepts the templates. It accepted a file without backups, secrets, and a public port."},
	{[]Op{DeployApp}, "If the CLI takes the image, --name, and --region together with a complete file. The command config proves only that all of them are equal."},
	{[]Op{DeployApp}, "The CPU and memory limits, because the templates have none. The file has no field for the grace period."},
	{[]Op{DeployApp}, "If the CLI finds .env beside the file for --config. If a secret is not there, the CLI sends its name as the value, so templates/check.sh must run first."},
	{[]Op{ListVolumes, RemoveVolume}, "If a volume can be removed while the app exists. Also, it keeps the name of the configuration, postgres-data, but the plan of a run expects the name of the app with -data. So a real volume counts as not planned."},
	{[]Op{UndeployApp}, "What it stops, and if the volume still costs money after it."},
	{[]Op{DeleteApp}, "If it always deletes the volumes. After the canary, their list was empty."},
	{[]Op{DeleteZone}, "The argument is a name or an ID. Prove that an ID never selects a zone with this name."},
}

// OtherGaps is work that belongs to no command.
var OtherGaps = []string{
	"Only for a measured cost: no command of the CLI shows it, and the delay of the billing is unknown. In a shared account, the bill also has the resources of other people. A run without a bill does not need it.",
	"The size of the backups: the image deletes a backup only after BACKUP_DAYS, so only the end of the run and the deletion of the zone limit the storage.",
	"The answer of storage zones credentials: the S3 address and the key for .env. It is a secret, so no list and no error may have it.",
	"The answer of apps registries list: the ID and the name of the registry for the file.",
	"The registry: a program that reads the manifest without a login.",
	"The cases: a program that runs each one on the app, and saves its output.",
}

// Gaps returns what is unknown about a command.
func (op Op) Gaps() (missing []string) {
	for _, g := range Gaps {
		if slices.Contains(g.Ops, op) {
			missing = append(missing, g.Missing)
		}
	}
	return missing
}

// Command is one complete call. Only Spec.Command makes one, so no text of a
// person becomes a command.
type Command struct {
	op   Op
	args []string
	file []byte
}

// Op returns the command without its values.
func (c Command) Op() Op { return c.op }

// Args returns the arguments after the name of the program. No shell reads them.
func (c Command) Args() []string { return slices.Clone(c.args) }

// File returns the checked configFile of a DeployApp, or nothing. The live wiring
// must write exactly these bytes, so nobody can change the file after the check.
func (c Command) File() []byte { return slices.Clone(c.file) }

// WithFile returns the same command with the checked file.
func (c Command) WithFile(file []byte) Command {
	c.file = slices.Clone(file)
	return c
}

// Command makes a call for one resource.
func (s Spec) Command(op Op, r Resource) (Command, error) {
	args, values := s.args(op, r)
	if args == nil {
		return Command{}, fmt.Errorf("unknown command %q", op)
	}
	for _, v := range values {
		if !word.MatchString(v) {
			return Command{}, fmt.Errorf("%s: %q is not a name or an ID", op, v)
		}
	}
	if op == DeployApp && s.Digest() == "" {
		return Command{}, fmt.Errorf("%s: the image has no digest", op)
	}
	return Command{op: op, args: args}, nil
}

const (
	// configFile is in an empty folder, where the live wiring starts the CLI. So
	// the CLI finds no other bunny.jsonc and no linked app.
	configFile = "bunny.jsonc"
	// Container is the name of the container with Postgres.
	Container = "db"
)

// Args returns the arguments without a check, for a text with values that do not exist
// yet. Only Command makes a call.
func (s Spec) Args(op Op, r Resource) []string {
	args, _ := s.args(op, r)
	return args
}

// args returns the arguments, and those of them that need a check.
func (s Spec) args(op Op, r Resource) (args, values []string) {
	args = strings.Fields(string(op))
	value := func(option, v string) {
		if option != "" {
			args = append(args, option)
		}
		args, values = append(args, v), append(values, v)
	}
	switch op {
	case ListApps, ListZones:
	case ShowApp:
		value("--id", r.ID)
	case GetApp:
		// The path has no other text, and the CLI sends no body with GET.
		args, values = append(args, "/mc/apps/"+r.ID), append(values, r.ID)
	case ListVolumes, ListEndpoints:
		value("--id", r.App)
	case CreateZone:
		value("", r.Name)
		value("--region", s.StorageRegion)
		value("--tier", s.StorageTier)
		args = append(args, "--s3", "--no-link", "--force")
	case DeployApp:
		args = append(args, s.Image)
		value("--name", r.Name)
		value("--region", s.Region)
		args = append(args, "--container", Container, "--config", configFile)
	case UndeployApp, DeleteApp:
		value("--id", r.ID)
		args = append(args, "--force")
	case RemoveVolume:
		value("", r.ID)
		value("--id", r.App)
		args = append(args, "--force")
	case DeleteZone:
		value("", r.ID)
		args = append(args, "--force")
	default:
		return nil, nil
	}
	value("--profile", s.Profile)
	return append(args, "--output", "json"), values
}

// Plain is an error with only our own text, so everybody can see it. It never
// has the text of another program.
type Plain string

func (p Plain) Error() string { return string(p) }

// CLI runs a command and returns the answer in our own form. An implementation
// must not put the output of the CLI into an error, because it can contain a
// secret: see Plain. The package fake implements it for simulations, and the
// package bunny only for the two lists of the account.
type CLI interface {
	Run(ctx context.Context, c Command) (Answer, error)
}

// Answer is what a command returned. Each command fills only its own part.
type Answer struct {
	// Resources is a list, or the created resource.
	Resources []Resource
	// Complete tells that the list has all resources of the account or the app.
	// An implementation sets it only with a proof.
	Complete bool
	// Unknown is the reason why nobody knows if the list is complete. It has only
	// text of the implementation.
	Unknown string
	Facts   Facts
}

// Facts is what the platform says about an app. An empty field is unknown.
type Facts struct {
	App     string    `json:"app"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Image   string    `json:"image"`
	Region  string    `json:"region"`
	Runtime string    `json:"runtime"`
	CPU     string    `json:"cpu"`
	Memory  string    `json:"memory"`
	Volume  string    `json:"volume"`
}
