package alerts

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

var now = time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)

func event(name string, m message.Message, facts map[string]string) message.Event {
	return message.Event{Time: now, Name: name, Code: m.Code, Level: m.Level, What: m.What, Facts: facts}
}

// TestBody fixes the names of the fields. Customers depend on them.
func TestBody(t *testing.T) {
	e := event("backup_failed", message.BackupFailed, map[string]string{"reason": "S3 does not answer", "next": "2026-12-24T01:03:03Z"})
	e.Time = e.Time.In(time.FixedZone("", 3600))
	got, ok := body(e, "ID", new(secrets))
	want := `{"id":"ID","time":"2026-12-24T01:02:03Z","event":"backup_failed","code":"MP309","level":"WARNING",` +
		`"message":"The image could not make or confirm a backup. It tries again later.",` +
		`"facts":{"next":"2026-12-24T01:03:03Z","reason":"S3 does not answer"}}`
	if !ok || string(got) != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// TestBodyText proves that the text and the level come from the catalogue. So a
// caller cannot put a secret there.
func TestBodyText(t *testing.T) {
	e := event("backup_failed", message.BackupFailed, nil)
	e.What, e.Level = "the key is hunter2", "hunter2"
	got, ok := body(e, "ID", new(secrets))
	if !ok || strings.Contains(string(got), "hunter2") || !strings.Contains(string(got), message.BackupFailed.What) {
		t.Errorf("got %s", got)
	}
}

func TestBodyRefuses(t *testing.T) {
	for text, change := range map[string]func(*message.Event){
		"an unknown code": func(e *message.Event) { e.Code = "MP999" },
		"no code":         func(e *message.Event) { e.Code = "" },
		"no name":         func(e *message.Event) { e.Name = "" },
		"a wrong name":    func(e *message.Event) { e.Name = "https://key@s3" },
		"a long name":     func(e *message.Event) { e.Name = strings.Repeat("a", 65) },
	} {
		e := event("backup_failed", message.BackupFailed, nil)
		change(&e)
		if got, ok := body(e, "ID", new(secrets)); ok {
			t.Errorf("%s: got %s", text, got)
		}
	}
}

func facts(t *testing.T, s *secrets, in map[string]string) map[string]string {
	t.Helper()
	content, ok := body(event("backup_failed", message.BackupFailed, in), "ID", s)
	var out struct{ Facts map[string]string }
	if err := json.Unmarshal(content, &out); !ok || err != nil {
		t.Fatalf("%s: %v", content, err)
	}
	return out.Facts
}

// TestFacts has each fact that a part of the image sends today.
func TestFacts(t *testing.T) {
	good := map[string]string{
		"files": "3", "bytes": "3145728", "free": "0", "total": "10737418240", "waiting": "42",
		"oldest": "2026-12-24T01:02:03Z", "next": "2026-12-24T01:02:03Z", "found": "2026-12-24T01:02:03Z", "until": "2026-12-24T01:02:03Z",
		"since": "unknown", "from": "000000010000000000000001", "to": "0000000100000000000000FF",
		"backup": "20261224-010203F_20261224-020304I", "type": "incr",
		"reason": "The new full backup 20261224-010203F has damaged files.",
	}
	if got := facts(t, new(secrets), good); !maps.Equal(got, good) {
		t.Errorf("got  %v\nwant %v", got, good)
	}
	// A value with a wrong form stays away, and so does an unknown fact.
	bad := map[string]string{
		"files": "-1", "bytes": "hunter2", "free": "1e9", "total": strings.Repeat("9", 40), "waiting": "",
		"oldest": "hunter2", "next": "2026-12-24", "found": "unknown hunter2",
		"from": "hunter2", "to": "0000000100000000000000fg", "backup": "../hunter2", "type": "hunter2",
		"password": "hunter2", "REASON": "hunter2", "url": "https://s3",
	}
	if got := facts(t, new(secrets), bad); len(got) != 0 {
		t.Errorf("got %v, want nothing", got)
	}
}

// TestReason has the only free text. If it can have a secret, the customer must
// read the log.
func TestReason(t *testing.T) {
	s := new(secrets)
	s.add("", "  ", "p@ss/w rd+1", "-----BEGIN PRIVATE KEY-----\nMIIabcdefgh\n-----END PRIVATE KEY-----\n")
	reason := func(text string) string { return facts(t, s, map[string]string{"reason": text})["reason"] }
	for _, text := range []string{
		"the key p@ss/w rd+1 is wrong",
		"GET /?key=p%40ss%2Fw+rd%2B1",
		"GET /p@ss%2Fw%20rd+1",
		"a line with MIIabcdefgh inside",
		"see https://example.com/a",
		"postgres://postgres:x@localhost",
		"-----BEGIN CERTIFICATE-----",
		"two\nlines", "a\x00b", "a\x1b[31mb", "\xff\xfe", "",
		strings.Repeat("a", 301),
	} {
		if got := reason(text); got != hidden {
			t.Errorf("%q: got %q", text, got)
		}
	}
	for _, text := range []string{"S3 refuses the key", "the backup tool reports the error 103", strings.Repeat("a", 300)} {
		if got := reason(text); got != text {
			t.Errorf("%q: got %q", text, got)
		}
	}
}

// TestSecretInFact finds a secret in each fact, also if it looks like a number.
func TestSecretInFact(t *testing.T) {
	s := new(secrets)
	s.add("12345678")
	if got := facts(t, s, map[string]string{"files": "12345678", "bytes": "7"}); !maps.Equal(got, map[string]string{"bytes": "7"}) {
		t.Errorf("got %v", got)
	}
}

func TestBodySmall(t *testing.T) {
	in := map[string]string{}
	for key := range forms {
		in[key] = strings.Repeat("9", 1<<16)
	}
	if got, ok := body(event("backup_failed", message.BackupFailed, in), "ID", new(secrets)); !ok || len(got) > 4096 {
		t.Errorf("got %d bytes", len(got))
	}
}
