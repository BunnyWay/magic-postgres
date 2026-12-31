package supervisor

import (
	"bytes"
	"testing"
)

// TestQuiet removes two messages, for each way to cut the log into parts.
func TestQuiet(t *testing.T) {
	const (
		prefix  = "2026-12-25 15:00:00.000 UTC [42] "
		message = prefix + "WARNING:  \"archive_mode\" enabled, yet archiving is not configured\n" + prefix + "DETAIL:  \"archive_command\" is not set.\n"
		standby = prefix + "WARNING:  specified neither \"primary_conninfo\" nor \"restore_command\"\n" +
			prefix + "HINT:  The database server will regularly poll the pg_wal subdirectory to check for files placed there.\n"
		others = prefix + "WARNING:  archiving write-ahead log file \"1\" failed too many times, will try again later\n" +
			prefix + "DETAIL:  \"archive_command\" is not set.\n" +
			prefix + "LOG:  statement: WARNING:  \"archive_mode\" enabled, yet archiving is not configured, or so\n"
		// Postgres can end in the middle of a line.
		end = "PANIC"
	)
	in := message + others + standby + message + message + standby + others + end
	for size := 1; size <= len(in); size++ {
		var log bytes.Buffer
		q := &quiet{log: &log}
		for rest := []byte(in); len(rest) > 0; {
			n, err := q.Write(rest[:min(size, len(rest))])
			if err != nil || n == 0 {
				t.Fatal(n, err)
			}
			rest = rest[n:]
		}
		q.Close()
		if got := log.String(); got != others+others+end {
			t.Fatalf("parts of %d bytes:\n%s", size, got)
		}
	}
}
