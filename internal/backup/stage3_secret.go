package backup

import (
	"fmt"
	"io"
)

// Secret is a value that must not appear in a log, an error, or JSON. Only a
// conversion to string gives the value. Keep it in an exported field, because
// fmt prints other fields without Format.
type Secret string

const hidden = "(hidden)"

// Format replaces the value for all verbs of fmt.
func (Secret) Format(f fmt.State, _ rune) { io.WriteString(f, hidden) }

// MarshalText replaces the value in JSON and in structured logs.
func (Secret) MarshalText() ([]byte, error) { return []byte(hidden), nil }
