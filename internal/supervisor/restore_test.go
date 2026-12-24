package supervisor

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

func TestRestoreFolderIsNotTheDatabase(t *testing.T) {
	for _, data := range []string{"/var/lib/postgresql/19/docker.restoring", "/var/lib/postgresql/19/docker.restoring/data"} {
		if _, problems := check([]string{"PGDATA=" + data}, nil); problems == "" {
			t.Errorf("%s is accepted", data)
		}
	}
}

func TestRequest(t *testing.T) {
	own := restore.Place{Endpoint: "de-s3.storage.bunnycdn.com", Bucket: "zone", Name: "shop"}
	values := func(environ ...string) settings.Values {
		v, problems, _ := settings.Load(append(environ, "S3_ENDPOINT="+own.Endpoint, "S3_BUCKET=zone-1", "S3_SECRET_KEY=x"))
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return v
	}
	if r := request(values(), own); r.Source != nil || !r.Target.IsZero() {
		t.Errorf("no request: %+v", r)
	}
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	r := request(values("RESTORE_FROM=other", "RESTORE_TO=2026-12-24T11:00:00+01:00"), own)
	if r.Source == nil || *r.Source != (restore.Place{Endpoint: own.Endpoint, Bucket: own.Bucket, Name: "other"}) || !r.Target.Equal(at) {
		t.Errorf("a copy: %+v", r)
	}
	// This names the own place, so AUTO_RESTORE=off permits it.
	if r := request(values("RESTORE_FROM=shop"), own); r.Source == nil || *r.Source != own {
		t.Errorf("own place: %+v", r)
	}
}

// TestGapMessage has all facts that a customer needs to select a moment.
func TestGapMessage(t *testing.T) {
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	g := restore.Gap{Missing: "00000001000000000000003B", Later: 2, Last: "00000001000000000000003D", Safe: "00000001000000000000003A", Received: at}
	refused := func(p *restore.Problem) string {
		var b bytes.Buffer
		s := &supervisor{log: &b}
		err := notRestored(p)
		var known *problem
		if !errors.As(err, &known) {
			t.Fatal(err)
		}
		s.say(known.message, known.details...)
		return b.String()
	}
	has := func(text string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(text, part) {
				t.Errorf("%q is not in:\n%s", part, text)
			}
		}
	}
	text := refused(&restore.Problem{Reason: restore.ReasonGap, Gap: &g})
	has(text, "REFUSED MP415", message.Unchanged, "RESTORE_TO", "first missing change file is "+g.Missing, "2 change files", g.Last, "end of "+g.Safe, "2026-12-24T10:00:00Z")

	// Without a file, a backup or a timeline proves the changes.
	g.Later, g.Last = 0, ""
	text = refused(&restore.Problem{Reason: restore.ReasonTimeline, Gap: &g})
	has(text, "REFUSED MP415", "proves later changes")
	g.Safe = ""
	text = refused(&restore.Problem{Reason: restore.ReasonGap, Gap: &g})
	has(text, "no safe point")
	if strings.Contains(text, "0001-01-01") {
		t.Error(text)
	}
	// Later problems are after the first change on the volume, so a refusal is
	// not true.
	has(refused(&restore.Problem{Reason: restore.ReasonMoved, Detail: "x"}), "ERROR MP408", "the backups changed during the restore: x")
	has(refused(&restore.Problem{Reason: restore.ReasonUnsettled, Published: true}), "ERROR MP409")
}
