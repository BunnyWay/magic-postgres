package reliability

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// past is the zone with backups from past days, and what the stand-in for the package retention made.
type past struct {
	store   *s3.Server
	made    history.Fixture
	killed  bool // The backups are from after an interrupted deletion.
	removed []string
}

func (f *fake) connect(region base.Place, zone, key string) (_ *files.Zone, err error) {
	if region != f.Place {
		return nil, errors.New("the tool looks for the zone in a different region")
	}
	if f.store, err = s3.Start(zone, key, ""); err != nil {
		return nil, err
	}
	z, err := files.Local(fmt.Sprintf("127.0.0.1:%d", f.store.Port), zone, key, s3.Region, f.store.CA)
	if err == nil {
		z.HTTP.Transport = quick{z.HTTP.Transport, zone, key}
	}
	return z, err
}

// quick sends each conditional write without its condition. The stand-in of S3 waits for the condition, and
// hundreds of runs upload all files. TestRealImage keeps the condition.
type quick struct {
	next      http.RoundTripper
	zone, key string
}

func (q quick) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Header.Get("If-None-Match") != "" {
		body, err := r.GetBody()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(body)
		if err != nil {
			return nil, err
		}
		r = r.Clone(r.Context())
		r.Header = http.Header{}
		s3.Sign(r, data, q.zone, q.key, s3.Region)
	}
	return q.next.RoundTrip(r)
}

// retention stands in for the tests of the package retention in the run of d.
func (f *fake) retention(d *Driver) func(context.Context, string, ...string) (string, error) {
	return func(ctx context.Context, name string, _ ...string) (string, error) {
		if name == "TestMoments" {
			out := ""
			for i, m := range history.MomentNames {
				if i > 0 || f.Fault != "moment missing" {
					out += "    --- PASS: TestMoments/" + strings.ReplaceAll(m, " ", "_") + " (1.00s)\n"
				}
			}
			return out, ctx.Err()
		}
		var content map[string][]byte
		f.made, content = history.Example(time.Now())
		// The example has only the change files that a backup itself needs. A real one also has files between them.
		for _, b := range f.made.Backups {
			key := history.Archive + "19-1/" + b.First[:16] + "/" + b.First[:23] + string(b.First[23]+1) + "-" + strings.Repeat("b", 40) + ".gz"
			content[key] = []byte("content of " + key)
			f.made.Objects = append(f.made.Objects, history.NewObject(key, content[key]))
		}
		if f.killed = name == "TestInterruptedHistory"; f.killed {
			i := slices.IndexFunc(f.made.Objects, func(o history.Object) bool { return strings.HasSuffix(o.Key, "I/backup.manifest") })
			f.made.Objects = slices.Delete(f.made.Objects, i, i+1)
		}
		dir := filepath.Join(d.dir, historyDir)
		if err := f.made.Save(dir, content); err != nil {
			return "", err
		}
		return "", os.WriteFile(filepath.Join(dir, history.VolumeKey), []byte("volume"), 0o600)
	}
}

var loss = regexp.MustCompile(` repo-rm (\S+) `)

// old is the start of the image on a database with old backups. It does what the image does with these
// backups, and with a file that its command deletes. It does not know the case.
func (f *fake) old(a *fakeApp, script string) bool {
	root, volume := f.made.Root(), []byte("volume")
	if f.Fault == "volume cut" {
		volume = volume[1:]
	}
	got, _ := f.store.Read(history.VolumeKey)
	env := a.Containers[database].Env
	if !strings.Contains(script, fmt.Sprintf(" = %x ]", sha256.Sum256(volume))) || string(got) != "volume" || env["BACKUP_NAME"] != f.made.Name || env["BACKUP_PASSPHRASE"] != "" {
		return false
	}
	s, err := f.made.Select(time.Now())
	if err != nil {
		return false
	}
	switch f.Fault {
	case "kept file changed":
		f.store.Write(root+s.Keep[5].Key, []byte("changed"))
	case "kept file gone":
		f.store.Delete(root + s.Keep[5].Key)
	case "catalog changed", "copy of the catalog changed":
		f.store.Write(root+s.Info[map[bool]int{true: 1}[f.Fault != "catalog changed"]], []byte("changed"))
	case "old backup returns":
		f.store.Write(root+"backup/main/"+s.Old[0]+"/new", []byte("x"))
	}
	say := func(code, event, reason string) {
		if f.Fault == "other reason" {
			reason = "S3 does not answer"
		}
		if f.reason = reason; f.Fault != "no "+code {
			a.say("WARNING " + code)
		}
		if event != "" && f.Fault != "no "+event {
			f.event(event, code)
		}
	}
	// deletes removes the old files before this name of a backup, and of a change file.
	deletes := func(label, first string) {
		for i, o := range s.Delete {
			_, name, _ := strings.Cut(o.Key, "0000000100000000/")
			older := strings.HasPrefix(o.Key, history.Backups) && o.Key < history.Backups+label || name != "" && name < first
			if older && (i > 0 || f.Fault != "old file stays") {
				f.store.Delete(root + o.Key)
			}
		}
	}
	all := func() { deletes(s.Base.Label, s.Base.First) }
	a.say("INFO MP201")
	if lost := loss.FindStringSubmatch(strings.Join(a.Containers[database].Command, " ")); lost != nil {
		if f.Fault != "file not lost" {
			f.store.Delete(root + lost[1])
			a.write(keptFileGone)
		}
		deletes(s.Old[2], f.made.Backups[2].First)
		for _, name := range s.Info {
			if f.Fault != "catalog not changed" {
				f.store.Write(root+name, []byte(strings.Join(s.Old[2:], " ")))
			}
		}
		switch f.Fault {
		case "deletion goes on":
			all()
		case "second backup cut":
			f.store.Delete(root + history.Backups + s.Old[2] + "/bundle/1")
		case "change file of the second backup gone":
			i := slices.IndexFunc(s.Delete, func(o history.Object) bool { return strings.Contains(o.Key, "/"+f.made.Backups[2].First+"-") })
			f.store.Delete(root + s.Delete[i].Key)
		}
		reason := "change files are missing in S3"
		for _, b := range f.made.Backups {
			if strings.Contains(lost[1], "/"+b.First+"-") {
				reason = "the backup " + b.Label + " is not good: change files are missing"
			}
		}
		say(codeWrong, "deletion_wrong", reason)
		return true
	}
	if f.killed || f.Fault == "refusal" {
		if f.Fault == "deletion in spite of the refusal" {
			all()
		}
		say(codeKept, "backups_kept", "the backup tool wants to delete something different")
		return true
	}
	all()
	for _, label := range s.Old {
		if !strings.Contains(label, "_") && (label != s.Old[0] || f.Fault != "one message missing") {
			say(codeDeleted, "", "")
		}
	}
	if f.Fault == "event of a deletion" {
		f.event("deletion_wrong", codeWrong)
	}
	return true
}

// TestDeletionKilled kills the run while a local test works. Its containers stay, and the ledger has
// nothing on the platform. The cleanup must still remove them, also after an error.
func TestDeletionKilled(t *testing.T) {
	f := newFake()
	d, c := driver(f), config(Events+" "+Track(AfterRestore))
	d.Test = func(context.Context, string, ...string) (string, error) { panic("killed") }
	dir, book, err := reserve(root(t), c, d.Class)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() { recover() }()
		d.open(dir, book)
		d.test(t.Context())
	}()
	bad := errors.New("no answer")
	again := driver(f)
	again.RemoveDocker = func(run string) error { f.removed = append(f.removed, run); return bad }
	free, err := base.Lock(dir, "busy")
	if err != nil {
		t.Fatal(err)
	}
	if again.Cleanup(t.Context(), dir) == nil || len(f.removed) > 0 {
		t.Error("the cleanup touches a run that still works")
	}
	free()
	if err := again.Cleanup(t.Context(), dir); !errors.Is(err, bad) {
		t.Errorf("the problem is not in the result: %v", err)
	}
	bad = nil
	for range 2 { // The second one has nothing to do.
		if err := again.Cleanup(t.Context(), dir); err != nil {
			t.Error(err)
		}
	}
	if !slices.Equal(f.removed, []string{book.Run, book.Run}) {
		t.Errorf("removed %q for the run %s", f.removed, book.Run)
	}
	clean(t, f, again)
}

// TestDeletionNeedsRepository has no folder with the tests that make the backups.
func TestDeletionNeedsRepository(t *testing.T) {
	d, dir := driver(newFake()), root(t)
	d.Repo = ""
	if _, err := d.Run(t.Context(), dir, config(Events+" "+Track(LostFile))); err == nil || !strings.Contains(err.Error(), "folder of the repository") {
		t.Errorf("got %v", err)
	}
	if made, _ := os.ReadDir(dir); len(made) > 0 {
		t.Errorf("it made %v", made)
	}
}

// TestDeletionLeavesDocker does a good run, but its containers on this computer stay. The saved result
// must say so.
func TestDeletionLeavesDocker(t *testing.T) {
	f := newFake()
	d := driver(f)
	d.RemoveDocker = func(string) error { return errors.New("no answer") }
	s, err := d.Run(t.Context(), root(t), config(Events+" "+Track(AfterInterruption)))
	if err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Errorf("the problem is not in the error: %v", err)
	}
	var saved Summary
	text, _ := os.ReadFile(filepath.Join(d.dir, evidenceDir, "summary.json"))
	if err := json.Unmarshal(text, &saved); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Summary{s, saved} {
		if s.Result != "fail" || s.Cleanup != "incomplete" || !strings.Contains(s.Problems, "no answer") {
			t.Errorf("%s, cleanup %s: %q", s.Result, s.Cleanup, s.Problems)
		}
	}
	d.RemoveDocker = func(string) error { return nil }
	if err := d.Cleanup(t.Context(), d.dir); err != nil {
		t.Error(err)
	}
	clean(t, f, d)
}
