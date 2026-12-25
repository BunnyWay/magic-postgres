package message

import (
	"encoding/json"
	"time"
)

// Event is a message for a program, and not for a person. The alerts will send
// it. Names and facts never change their meaning. They must not have secrets.
type Event struct {
	Time  time.Time         `json:"time"`
	Name  string            `json:"event"`
	Code  string            `json:"code"`
	Level Level             `json:"level"`
	What  string            `json:"message"`
	Facts map[string]string `json:"facts,omitempty"`
}

// Line is one line of the log, with the event as JSON.
func (e Event) Line() string {
	// Texts and a time always have a JSON form.
	content, _ := json.Marshal(e)
	return Mark + " " + string(content) + "\n"
}
