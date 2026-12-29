package host

import (
	"context"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// These parts are in the package base. The command and the tests of the drill use the names with a
// capital letter.
type (
	Reply   = base.Reply
	CLI     = base.CLI
	Process = base.Process
	Timing  = base.Timing
	fatal   = base.Fatal
)

var (
	Normal   = base.Normal
	Recorded = base.Recorded
)

// marks is the word of the drill around the output of each script.
const marks = base.Marks("drill")

var stop, framed, packed, typed, randomHex = base.Stop, marks.Frame, base.Packed, base.Typed, base.RandomHex

// account is the profile of the CLI, and all that the base needs from the configuration.
type account string

func (account) Check() error      { return nil }
func (a account) Account() string { return string(a) }
func (account) Parts() base.Parts { return base.Parts{Zone: true, Volume: volumeName} }

// record gives the ledger of the drill to the base. The cleanup of the drill is its own, so the
// base never uses Before and Closed.
type record struct{ d *Driver }

func (r record) Save() error { return r.d.book.save(r.d.Dir) }
func (r record) All() (list []*base.Resource) {
	for _, x := range r.d.book.all() {
		list = append(list, &x.Resource)
	}
	return list
}
func (record) Before(context.Context, *base.Resource)       {}
func (record) Closed(context.Context, *base.Resource) error { return nil }

// noted gives each answer to the gate, because a change needs a new list.
type noted struct {
	base.CLI
	gate *gate
}

func (n noted) Run(ctx context.Context, dir string, args []string) (Reply, error) {
	reply, err := n.CLI.Run(ctx, dir, args)
	if err == nil {
		n.gate.note(args, reply)
	}
	return reply, err
}

// connect makes the gate, and the parts of the base, which ask it before each command.
func (d *Driver) connect(closed bool) {
	d.gate = newGate(d.Dir, closed)
	class := base.ClassPlatform
	if d.Simulated {
		class = "simulated"
	}
	d.shared = &base.Session[account]{
		Runner: base.Runner{CLI: noted{d.CLI, d.gate}, Dir: d.Dir, Permit: d.gate.permit, Log: d.Log},
		Book:   &base.Ledger[account]{Config: account(d.Config.Profile), App: &d.book.Source.Resource, Zone: &d.book.Zone.Resource},
		Class:  class, Time: d.Time, Shape: d.Shape, Own: record{d},
	}
}
