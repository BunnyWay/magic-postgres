package message

import (
	"testing"
	"time"
)

func TestEventLine(t *testing.T) {
	e := Event{Time: time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC), Name: "backup_done", Code: "MP308", Level: Info, What: "a\nb", Facts: map[string]string{"backup": "x"}}
	want := `[magic] {"time":"2026-12-24T01:02:03Z","event":"backup_done","code":"MP308","level":"INFO","message":"a\nb","facts":{"backup":"x"}}` + "\n"
	if got := e.Line(); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
