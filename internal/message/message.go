// Package message holds every text that the image tells the customer.
//
// Each message says what happened, what it means for the data, and what to do
// next. Each line starts with Mark, so that a customer can separate our
// messages from those of Postgres.
package message

import (
	"fmt"
	"strings"
)

// Mark starts each line that the image writes to the log.
const Mark = "[magic]"

// Unchanged is what each refusal says about the data. A refusal must be true
// to it: a part that already changed the volume must not use Refusal.
const Unchanged = "The existing data did not change."

// Level is the importance of a message.
type Level string

const (
	Info    Level = "INFO"
	Warning Level = "WARNING"
	Error   Level = "ERROR"
	// Refusal means that the database does not start.
	Refusal Level = "REFUSED"
)

// Message is one entry of the catalogue.
type Message struct {
	// Code never changes and is never used again for a different message.
	Code  string
	Level Level
	// What happened.
	What string
	// Data says what it means for the data. A refusal leaves it empty,
	// because all refusals say the same.
	Data string
	// Next says what to do next.
	Next string
}

// Codes have three digits. The first digit names the part:
// 1 settings, 2 start, 3 backup, 4 restore, 5 ownership, 6 access, 7 alerts.
var (
	SettingsWrong = add(Message{
		Code: "MP101", Level: Refusal,
		What: "The database does not start, because some settings are wrong.",
		Next: "Correct the settings below, then deploy again.",
	})
	SettingUnknown = add(Message{
		Code: "MP102", Level: Warning,
		What: "Some settings have an unknown name. The image ignores them.",
		Data: "This has no effect on the data.",
		Next: "Correct or remove the names below.",
	})
)

// All lists the catalogue, for the documentation and the tests.
var All []Message

func add(m Message) Message {
	if m.Level == Refusal {
		m.Data = Unchanged
	}
	All = append(All, m)
	return m
}

// Text returns the log lines of a message. Details are facts of this one
// event, for example the names of the wrong settings. They must not contain
// secrets.
func (m Message) Text(details ...string) string {
	var b strings.Builder
	line := func(format string, args ...any) {
		// A line break inside a detail must not create a line without a mark.
		text := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
		b.WriteString(Mark + " " + text + "\n")
	}
	line("%s %s: %s", m.Level, m.Code, m.What)
	for _, d := range details {
		line("- %s", d)
	}
	line("Data: %s", m.Data)
	line("Next: %s", m.Next)
	return b.String()
}
