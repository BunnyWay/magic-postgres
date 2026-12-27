package platform

import (
	"fmt"
	"slices"
	"strings"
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

// Op is one command of the Bunny CLI.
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

// These two only read. They are not in Ops.
const (
	ListEndpoints Op = "apps endpoints list"
	// GetApp is one request for the exact app. ShowApp makes two, so its error does
	// not say which one failed.
	GetApp Op = "api GET"
)

// Ops has all commands that list, show, create, or delete a resource.
var Ops = []Op{ListApps, ShowApp, ListVolumes, ListZones, CreateZone, DeployApp, UndeployApp, RemoveVolume, DeleteApp, DeleteZone}

func (op Op) changes() bool {
	return !slices.Contains([]Op{ListApps, ShowApp, GetApp, ListVolumes, ListEndpoints, ListZones}, op)
}

// Command is one complete call. Only Spec.Command makes one, so no text of a
// person becomes a command.
type Command struct {
	args []string
}

// Args returns the arguments after the name of the program. No shell reads them.
func (c Command) Args() []string { return slices.Clone(c.args) }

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
	return Command{args: args}, nil
}

const (
	// configFile is in an empty folder, where a tool starts the CLI. So the
	// CLI finds no other bunny.jsonc and no linked app.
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
