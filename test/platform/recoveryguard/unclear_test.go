package recoveryguard

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/files"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

// unclearRun simulates an app that refuses an incomplete backup.
func unclearRun(t *testing.T, broken string) (*fake, *Restore) {
	f, log := newFake(), ""
	var store *s3.Server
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
	f.started = func(a *fakeApp) {
		say := func(m message.Message) { log += m.Text() + "\n" }
		place := objects + a.db().Env["BACKUP_NAME"] + "/repo/"
		key := ""
		for k := range store.Objects() {
			if strings.HasPrefix(k, place) && !strings.HasSuffix(k, "/") {
				key = k
			}
		}
		if key == "" || a.db().Env["BACKUPS"] != "on" || a.db().Env[approvalName] != "" || a.db().Command != nil {
			say(message.Creating)
			return
		}
		switch broken {
		case "no code":
			return
		case "other code":
			say(message.BackupUnreadable)
			return
		case "file changes":
			store.Write(key, []byte(strings.ToUpper(unclearText))) // The size stays the same.
		case "file is gone":
			store.Delete(key)
		case "new file in the place":
			store.Write(place+"archive/main/archive.info", []byte("x"))
		case "new place":
			store.Write(objects+"other/repo/archive/main/archive.info", []byte("x"))
		case "file outside of all places":
			// A comparison before the stop misses the last write.
			f.stopped = func(*fakeApp) { store.Write("other", []byte("x")) }
		}
		say(message.BackupUnclear)
		if broken == "creates a database" {
			say(message.Creating)
		}
	}
	r := &Restore{Driver: driver(f), Group: groupUnclear, Files: 1}
	r.Connect = func(region base.Place, zone, key string) (*files.Zone, error) {
		if region != f.Place {
			t.Errorf("the tool looks for the zone in %s, and it is in %s", region, f.Place)
		}
		z, err := files.Local(fmt.Sprintf("127.0.0.1:%d", store.Port), zone, key, s3.Region, store.CA)
		if err == nil && broken == "upload without a file" {
			send := z.HTTP.Transport
			z.HTTP.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if r.Method == http.MethodPut {
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
				}
				return send.RoundTrip(r)
			})
		}
		return z, err
	}
	return f, r
}

// TestUnclear breaks one fact at a time. Each one must fail the run, and leave nothing.
func TestUnclear(t *testing.T) {
	for broken, want := range map[string]string{
		"":                           "",
		"lost answer":                "",
		"no code":                    "exactly one of MP307. Other refusals: none",
		"other code":                 "exactly one of MP307. Other refusals: MP304",
		"creates a database":         "OPENED A DATABASE: MP202",
		"file changes":               "S3 CHANGED",
		"file is gone":               "S3 CHANGED",
		"new file in the place":      "S3 CHANGED",
		"new place":                  "S3 CHANGED",
		"file outside of all places": "S3 CHANGED",
		"upload without a file":      "does not show the file of the run",
	} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			f, r := unclearRun(t, broken)
			if slices.Contains([]string{"no code", "other code"}, broken) {
				r.Time.Ready = short
			}
			if broken == "lost answer" {
				f.Lose = "apps deploy"
			}
			s, err := r.Run(t.Context(), root(t), config())
			if want != "" {
				if err == nil || s.Result != "fail" || !strings.Contains(err.Error(), want) {
					t.Errorf("%s %v", s.Result, err)
				}
			} else if err != nil || s.Result != "pass" || len(s.Passed) != 4 || s.Passed[3].Facts["files_unchanged"] != "8" ||
				s.Passed[2].Facts["refused"] != codeUnclear || f.Lose != "" ||
				(s.Passed[2].Facts["deploy_answer"] == "error") != (broken == "lost answer") {
				t.Errorf("%+v %v", s, err)
			}
			clean(t, f, r.Driver)
		})
	}
}
