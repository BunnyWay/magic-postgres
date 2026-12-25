package restore

import "testing"

// TestReplayLogReady shows when the program can ask Postgres. After the end of
// the replay, Postgres still writes a checkpoint, and this can take long. Each
// question before its end gives one FATAL line in the log.
func TestReplayLogReady(t *testing.T) {
	const line = "2026-12-24 12:00:00.000 UTC [7] LOG:  "
	asks := 0
	l := ReplayLog{onEnd: func() { asks++ }}
	l.Write([]byte(line + "archive recovery complete\n" + line + "checkpoint starting: end-of-recovery immediate wait\n"))
	if asks != 0 {
		t.Error("the program asks before Postgres is ready")
	}
	if !l.Evidence().Complete {
		t.Error("the end of the replay is not in the evidence")
	}
	l.Write([]byte(line + "database system is ready to accept connections\n"))
	l.Write([]byte(line + "database system is ready to accept connections\n"))
	if asks != 1 {
		t.Errorf("%d signals, want 1", asks)
	}
	// Without the end of the replay, "ready" proves nothing.
	asks = 0
	l = ReplayLog{onEnd: func() { asks++ }}
	l.Write([]byte(line + "database system is ready to accept connections\n"))
	if asks != 1 || l.Evidence().Complete {
		t.Errorf("%d signals, %+v", asks, l.Evidence())
	}
}
