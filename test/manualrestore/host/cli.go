package host

import "github.com/BunnyWay/magic-postgres/test/platform/base"

// These parts are in the package base. Other tools still use the names with a capital letter.
type (
	Reply   = base.Reply
	CLI     = base.CLI
	Process = base.Process
	Timing  = base.Timing
	Shape   = base.Shape
	fatal   = base.Fatal
)

var (
	Normal   = base.Normal
	Recorded = base.Recorded
)

// marks is the word of the drill around the output of each script.
const marks = base.Marks("drill")

var stop, framed, packed, typed, randomHex = base.Stop, marks.Frame, base.Packed, base.Typed, base.RandomHex

// connect makes the gate, and the runner that asks it before each command.
func (d *Driver) connect(closed bool) {
	d.gate = newGate(d.Dir, closed)
	d.runner = &base.Runner{CLI: d.CLI, Dir: d.Dir, Permit: d.gate.permit, Log: d.Log}
}
