package recoveryguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// deletionRun has invented backups in the S3 stand-in, and an app that deletes the old ones as
// soon as it has its volume. broken is one wrong fact.
func deletionRun(t *testing.T, broken string) (*fake, *Restore) {
	f, volume := newFake(), []byte("volume")
	var (
		store *s3.Server
		made  history.Fixture
		log   string
	)
	f.Hook = func(call string) {
		if words := strings.Fields(call); strings.HasPrefix(call, "storage zones create") {
			var err error
			if store, err = s3.Start(words[3], fakeKey, ""); err != nil {
				t.Error(err)
				return
			}
			t.Cleanup(store.Close)
		}
	}
	f.logs = func(*fakeApp) string { return log }
	f.exec = func(a *fakeApp, script string) (string, int) {
		if script != framed(fillScript()) || a.db().Env["BACKUP_NAME"] != made.Name || a.db().Env["BACKUP_PASSPHRASE"] != "" {
			return hunter, 1
		}
		got, _ := store.Read(history.VolumeKey)
		sum := sha256.Sum256(got)
		say := func(m message.Message, details ...string) { log += m.Text(details...) }
		say(message.Ready)
		s, err := made.Select(time.Now())
		if err != nil {
			t.Error(err)
		}
		store.Write(made.Root()+"archive/main/19-1/0000000100000000/0000000100000000000000FF-"+strings.Repeat("b", 40)+".gz", []byte("new"))
		switch broken {
		case "refuses", "refuses, and changes":
			if broken != "refuses" {
				store.Write(made.Root()+s.Keep[5].Key, []byte("changed"))
			}
			say(message.BackupsKept, "The reason: the backup tool did not confirm the backups that stay: S3 does not answer.")
			return fmt.Sprintf("%s\nsum=%x\n@guard exit=0\n", begin, sum), 0
		case "kept file changed":
			store.Write(made.Root()+s.Keep[5].Key, []byte("changed"))
		case "kept file gone":
			store.Delete(made.Root() + s.Keep[5].Key)
		case "damage":
			say(message.DeletionWrong)
		case "volume cut":
			sum = sha256.Sum256(got[1:])
		case "old backup returns":
			store.Write(made.Root()+"backup/main/"+s.Old[0]+"/new", []byte("x"))
		}
		for i, o := range s.Delete {
			if i > 0 || broken != "old file stays" {
				store.Delete(made.Root() + o.Key)
			}
		}
		for _, label := range s.Old {
			if !strings.Contains(label, "_") && broken != "one message missing" {
				say(message.BackupsDeleted, "The image deleted "+label+".")
			}
		}
		return fmt.Sprintf("%s\nsum=%s\n@guard exit=0\n", begin, hex.EncodeToString(sum[:])), 0
	}
	d := driver(f)
	if broken == "one message missing" {
		d.Time.Ready = short
	}
	r := &Restore{Driver: d, Group: groupDeletion, Files: 1}
	r.Connect = func(region base.Place, zone, key string) (*files.Zone, error) {
		if region != f.Place {
			t.Errorf("the tool looks for the zone in %s, and it is in %s", region, f.Place)
		}
		return files.Local(fmt.Sprintf("127.0.0.1:%d", store.Port), zone, key, s3.Region, store.CA)
	}
	r.Test = func(ctx context.Context, name string, _ ...string) (string, error) {
		if name == "TestMoments" {
			out := ""
			for i, m := range history.MomentNames {
				if i > 0 || broken != "moment missing" {
					out += "    --- PASS: TestMoments/" + strings.ReplaceAll(m, " ", "_") + " (1.00s)\n"
				}
			}
			return out, ctx.Err()
		}
		var content map[string][]byte
		made, content = history.Example(time.Now())
		dir := filepath.Join(r.source.dir, historyDir)
		if err := made.Save(dir, content); err != nil {
			return "", err
		}
		return "", os.WriteFile(filepath.Join(dir, history.VolumeKey), volume, 0o600)
	}
	return f, r
}

// TestDeletion breaks one fact at a time. Each one must fail the run, and leave nothing.
func TestDeletion(t *testing.T) {
	for broken, want := range map[string]string{
		"":                     "",
		"kept file changed":    "has a different content",
		"kept file gone":       "is gone, but it must stay",
		"old file stays":       "1 old files are still there",
		"old backup returns":   "nobody knows the file",
		"refuses":              "MP318, the backup tool did not confirm the backups that stay: S3 does not answer. 16 of 16 old files stay",
		"refuses, and changes": "16 of 16 old files stay",
		"damage":               "MP319",
		"one message missing":  "0 of 2 deletions",
		"volume cut":           "did not arrive",
		"moment missing":       "nobody restored the moment: oldest",
	} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			f, r := deletionRun(t, broken)
			s, err := r.Run(t.Context(), root(t), config())
			if want == "" && (err != nil || s.Result != "pass" || len(s.Passed) != 8) || want != "" && (err == nil || s.Result != "fail" || !strings.Contains(err.Error(), want)) {
				t.Errorf("%s %v", s.Result, err)
			}
			clean(t, f, r.Driver)
		})
	}
}

// TestDeletionKilled kills the run while a local test works. Its containers stay, and the ledger has
// nothing on the platform. The cleanup command must still remove them, also after an error.
func TestDeletionKilled(t *testing.T) {
	_, r := deletionRun(t, "")
	dir := root(t)
	own := filepath.Join(dir, groupDeletion)
	r.Test = func(context.Context, string, ...string) (string, error) { panic("killed") }
	func() {
		defer func() { recover() }()
		os.Mkdir(own, 0o700)
		if err := r.reserve(own, config(), 1); err != nil {
			t.Fatal(err)
		}
		r.test(t.Context())
	}()
	d, calls, bad := driver(newFake()), []string{}, errors.New("no answer")
	d.RemoveDocker = func(run string) error { calls = append(calls, run); return bad }
	free, err := base.Lock(r.source.dir, "busy")
	if err != nil {
		t.Fatal(err)
	}
	if d.CleanupAll(t.Context(), dir) == nil || len(calls) > 0 {
		t.Error("the cleanup touches a run that still works")
	}
	free()
	if err := d.CleanupAll(t.Context(), dir); !errors.Is(err, bad) {
		t.Errorf("the problem is not in the result: %v", err)
	}
	bad = nil
	for range 2 { // The second one has nothing to do.
		if err := d.CleanupAll(t.Context(), dir); err != nil {
			t.Error(err)
		}
	}
	if run := r.source.Book.Run; !slices.Equal(calls, []string{run, run}) {
		t.Errorf("calls %q for the run %s", calls, run)
	}
}

// TestDeletionInterrupted stops the run at different commands. The cleanup removes everything.
func TestDeletionInterrupted(t *testing.T) {
	var stopped atomic.Int32
	t.Run("at", func(t *testing.T) {
		for at := 1; at < 60; at += 4 {
			t.Run(strconv.Itoa(at), func(t *testing.T) {
				t.Parallel()
				f, r := deletionRun(t, "")
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				n, start := 0, f.Hook
				f.Hook = func(call string) {
					start(call)
					if n++; n == at {
						cancel()
					}
				}
				s, err := r.Run(ctx, root(t), config())
				if err != nil {
					stopped.Add(1)
				}
				if s.Cleanup != "complete" {
					t.Error(err)
				}
				clean(t, f, r.Driver)
			})
		}
	})
	if n := stopped.Load(); n < 5 {
		t.Errorf("only %d runs stopped", n)
	}
}
