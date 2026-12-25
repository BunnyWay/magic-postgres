package supervisor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/control"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

var ownPlace = restore.Place{Endpoint: "de-s3.storage.bunnycdn.com", Bucket: "zone", Name: "shop"}

// zone is S3 with one good backup. It only answers questions.
type zone struct {
	t       *testing.T
	archive restore.Archive
	record  []byte
	err     error
}

func (p *zone) Place() restore.Place { return ownPlace }
func (p *zone) Look(context.Context) (restore.Archive, error) {
	return p.archive, p.err
}
func (p *zone) Describe(_ context.Context, label string) (restore.Contents, error) {
	return restore.Contents{Label: label, Size: 1 << 20}, p.err
}
func (p *zone) Read(context.Context) ([]byte, error) {
	if p.record == nil {
		return nil, fs.ErrNotExist
	}
	return p.record, nil
}
func (p *zone) Write(context.Context, []byte) error {
	p.t.Error("the image writes to S3 without an approval")
	return nil
}

// lost is a start with an empty volume and a backup.
func lost(t *testing.T, environ ...string) (*supervisor, *restore.Engine, *zone, *bytes.Buffer) {
	t.Helper()
	log := new(bytes.Buffer)
	s := &supervisor{log: log}
	environ = append([]string{folder, "S3_ENDPOINT=" + ownPlace.Endpoint, "S3_BUCKET=zone", "S3_SECRET_KEY=key-1", "BACKUP_NAME=shop"}, environ...)
	if err := s.settings(environ, nil); err != nil {
		t.Fatal(err)
	}
	volume := t.TempDir()
	s.volume = volume
	now := time.Now().Add(-time.Hour)
	name := func(n int) string { return fmt.Sprintf("0000000100000000%08X", n) }
	p := &zone{t: t, archive: restore.Archive{State: restore.Usable, SystemID: 7, Major: "19",
		Files: []restore.File{{Name: name(2), At: now}, {Name: name(3), At: now}},
		Backups: []restore.Backup{{Label: "20261224-120200F", First: name(2), Last: name(2),
			StartLSN: 2<<20 + 0x28, StopLSN: 2<<20 + 0x128, Stop: now, Good: true}}}}
	e := &restore.Engine{Volume: restore.Volume{Root: volume, Data: filepath.Join(volume, "19/docker"), Own: func(string) error { return nil }},
		Major: "19", App: s.app, Own: p, Receipts: p}
	return s, e, p, log
}

// refusal is the message of a start that ended.
func refusal(t *testing.T, err error) *problem {
	t.Helper()
	var p *problem
	if !errors.As(err, &p) {
		t.Fatalf("no refusal: %v", err)
	}
	if p.message.Level != message.Refusal {
		t.Errorf("%s is not a refusal", p.message.Code)
	}
	return p
}

func content(t *testing.T, folder string) (names []string) {
	t.Helper()
	err := filepath.WalkDir(folder, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			names = append(names, filepath.Base(path))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

const appID = "BUNNYNET_MC_APPID=app-1"

// offered returns the setting in the log.
func offered(t *testing.T, log string) string {
	t.Helper()
	_, rest, ok := strings.Cut(log, "RESTORE_APPROVAL=")
	if !ok {
		t.Fatalf("no approval in:\n%s", log)
	}
	return strings.TrimSuffix(strings.Fields(rest)[0], ".")
}

// TestOfferText has what an operator reads before the decision.
func TestOfferText(t *testing.T) {
	offer := func(record []byte) string {
		s, e, p, log := lost(t, appID)
		p.record = record
		if p := refusal(t, s.unapproved(t.Context(), e, request(s.values, ownPlace), message.ApprovalNeeded, nil)); p.message != message.ApprovalNeeded {
			t.Errorf("got %s", p.message.Code)
		}
		if text := offered(t, log.String()); !strings.HasPrefix(text, "app-1/shop/") {
			t.Errorf("the approval is %q", text)
		}
		if got := content(t, e.Volume.Root); len(got) != 1 || got[0] != "docker.recovery.json" {
			t.Errorf("the volume has %v", got)
		}
		return log.String()
	}
	text := offer(nil)
	for _, part := range []string{"WARNING MP416", "stop the old instance", "one time", "only one volume"} {
		if !strings.Contains(text, part) {
			t.Errorf("%q is not in:\n%s", part, text)
		}
	}
	if strings.Contains(text, "earlier recovery") {
		t.Errorf("nothing is open:\n%s", text)
	}
	const id = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	digest := strings.Repeat("a", 64)
	text = offer([]byte(`{"version":1,"place":"zone/shop","consumed":[],"open":{"id":"` + id + `","request":"` + digest + `","approval":"` + digest +
		`","kind":"recovery","source":"zone/shop","at":"2026-12-24T10:00:00Z"}}`))
	for _, part := range []string{"An earlier recovery did not end", id, "2026-12-24T10:00:00Z", "This approval gives it up"} {
		if !strings.Contains(text, part) {
			t.Errorf("%q is not in:\n%s", part, text)
		}
	}
}

// TestNoOffer has starts where nobody can give an approval. The refusal stays,
// tells why, and writes nothing.
func TestNoOffer(t *testing.T) {
	for name, c := range map[string]struct {
		environ []string
		change  func(*supervisor, *zone)
		detail  string
	}{
		"no app":       {nil, func(*supervisor, *zone) {}, settings.AppID},
		"two apps":     {[]string{appID, "BUNNYNET_MC_APPID=app-2"}, func(*supervisor, *zone) {}, settings.AppID},
		"no volume":    {[]string{appID}, func(s *supervisor, _ *zone) { s.volume = "" }, "no volume"},
		"S3 fails":     {[]string{appID}, func(_ *supervisor, p *zone) { p.err = errors.New("do-not-print") }, "cannot be read"},
		"unclear data": {[]string{appID}, func(_ *supervisor, p *zone) { p.archive.SystemID = 0 }, "different database"},
	} {
		s, e, p, log := lost(t, c.environ...)
		c.change(s, p)
		got := refusal(t, s.unapproved(t.Context(), e, restore.Request{}, message.ApprovalNeeded, []string{"first"}))
		text := strings.Join(got.details, "\n")
		if got.message != message.ApprovalNeeded || !strings.HasPrefix(text, "first\n") || !strings.Contains(text, "no approval") || !strings.Contains(text, c.detail) || strings.Contains(text, "do-not-print") {
			t.Errorf("%s: %s %s", name, got.message.Code, text)
		}
		if strings.Contains(log.String(), "MP416") || len(content(t, e.Volume.Root)) > 0 {
			t.Errorf("%s: the image offers an approval:\n%s", name, log)
		}
	}
}

// TestSettingsNeedApproval has AUTO_RESTORE and a moment. The image still asks
// for the decision of an operator.
func TestSettingsNeedApproval(t *testing.T) {
	for title, environ := range map[string][]string{
		"newest data": {appID},
		"turned on":   {appID, "AUTO_RESTORE=on"},
		"moment":      {appID, "RESTORE_TO=2020-01-01T10:00:00Z"},
	} {
		s, e, _, log := lost(t, environ...)
		e.AutoRestore = s.values.Get(settings.AutoRestore) == "on"
		if !e.AutoRestore {
			t.Fatalf("%s: AUTO_RESTORE is off", title)
		}
		p := refusal(t, s.unapproved(t.Context(), e, request(s.values, ownPlace), message.ApprovalNeeded, nil))
		if p.message != message.ApprovalNeeded {
			t.Errorf("%s: %s", title, p.message.Code)
		}
		if title == "moment" {
			// No backup is this old, so there is nothing to approve.
			if text := strings.Join(p.details, "\n"); !strings.Contains(text, "no backup is old enough") || strings.Contains(log.String(), "MP416") {
				t.Errorf("%s: %s\n%s", title, text, log)
			}
			continue
		}
		if text := offered(t, log.String()); !strings.HasPrefix(text, "app-1/shop/") {
			t.Errorf("%s:\n%s", title, log)
		}
		if got := content(t, e.Volume.Root); len(got) != 1 || got[0] != "docker.recovery.json" {
			t.Errorf("%s: the volume has %v", title, got)
		}
	}
	// An approval cannot help if a change file is missing. The facts can.
	s, e, p, log := lost(t, appID)
	last := p.archive.Files[len(p.archive.Files)-1]
	last.Name = "000000010000000000000005"
	p.archive.Files = append(p.archive.Files, last)
	e.Pause = func(context.Context, time.Duration) error { return nil }
	if p := refusal(t, s.unapproved(t.Context(), e, restore.Request{}, message.ApprovalNeeded, nil)); p.message != message.RestoreGap || strings.Contains(log.String(), "MP416") {
		t.Errorf("gap: %s\n%s", p.message.Code, log)
	}
}

// TestApprovalRequest has the way of the setting to the engine.
func TestApprovalRequest(t *testing.T) {
	want := restore.Approval{App: "app-1", Name: "shop", ID: "ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
	s, _, _, log := lost(t, appID, "RESTORE_APPROVAL="+want.String())
	r := request(s.values, ownPlace)
	if r.Approval == nil || *r.Approval != want || r.Source != nil || !r.Target.IsZero() {
		t.Errorf("%+v", r)
	}
	if s.app != "app-1" {
		t.Errorf("the app is %q", s.app)
	}
	if strings.Contains(log.String(), "MP103") {
		t.Errorf("log:\n%s", log)
	}
	for _, reason := range []restore.Reason{restore.ReasonApproval, restore.ReasonApprovalEnd, restore.ReasonConflict} {
		if p := refusal(t, notRestored(&restore.Problem{Reason: reason})); p.message != message.ApprovalWrong {
			t.Errorf("%s: %s", reason, p.message.Code)
		}
	}
}

// TestApprovalStatus shows what the setting does, also when nobody removes it.
func TestApprovalStatus(t *testing.T) {
	for want, environ := range map[control.Approval][]string{
		control.ApprovalNone:   {appID},
		control.ApprovalUnused: {appID, "RESTORE_APPROVAL=app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
	} {
		s, _, _, _ := lost(t, environ...)
		at := socketFolder(t)
		end := s.operate(t.Context(), nil)
		s.listen(at)
		a, err := control.Ask(t.Context(), at, control.CommandStatus)
		if err != nil || a.Status.Approval != want || a.Status.Gates.Restore != control.GateOn {
			t.Errorf("want %s: %+v %v", want, a.Status, err)
		}
		end()
	}
}
