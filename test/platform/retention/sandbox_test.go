package retention

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	drill "github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

// account is a CLI in memory. It has one zone of somebody else.
type account struct {
	t       *testing.T
	dir     string
	zones   map[string]string // from the ID to the name
	created string
	// lost gives no answer to a creation that works. refuse is the number of deletions that fail.
	lost   bool
	refuse int
}

func (a *account) Run(_ context.Context, dir string, args []string) (drill.Reply, error) {
	line := strings.Join(args, " ")
	switch {
	case line == "--version":
		return drill.Reply{Out: []byte(platform.HelpVersion + " linux\n")}, nil
	case strings.HasPrefix(line, "storage zones list "):
		var items []string
		for id, name := range a.zones {
			items = append(items, fmt.Sprintf(`{"Id":%s,"Name":%q,"Region":"DE","Password":"secret-of-%s"}`, id, name, id))
		}
		return drill.Reply{Out: []byte("[" + strings.Join(items, ",") + "]")}, nil
	case strings.HasPrefix(line, "storage zones create "):
		a.created = args[3]
		a.zones["77"] = a.created
		if a.lost {
			return drill.Reply{}, errors.New("no answer")
		}
	case strings.HasPrefix(line, "storage zones credentials 77 "):
		// Before this, nobody can write a file. So the ID must be on the disk now.
		if text, err := os.ReadFile(filepath.Join(a.dir, bookFile)); err != nil || !strings.Contains(string(text), `"id": "77"`) {
			a.t.Errorf("the ID is not on the disk: %s", text)
		}
		text := fmt.Sprintf("AWS_ACCESS_KEY_ID=%s\nAWS_SECRET_ACCESS_KEY=\"key-77\"\nAWS_ENDPOINT_URL=https://%s\nAWS_REGION=de\n", a.created, Host)
		return drill.Reply{}, os.WriteFile(filepath.Join(dir, ".env"), []byte(text), 0o600)
	case strings.HasPrefix(line, "storage zones delete 77 --force "):
		if a.refuse > 0 {
			a.refuse--
			return drill.Reply{Code: 1}, nil
		}
		delete(a.zones, "77")
	default:
		a.t.Errorf("a command that is not planned: %s", line)
	}
	return drill.Reply{}, nil
}

func TestSandbox(t *testing.T) {
	for _, x := range []struct {
		name            string
		change          func(*account)
		later           func(*account)
		created, remove bool
	}{
		{"normal", func(*account) {}, func(*account) {}, true, true},
		{"creation without an answer", func(a *account) { a.lost = true }, func(*account) {}, false, true},
		{"two deletions fail", func(a *account) { a.refuse = 2 }, func(*account) {}, true, true},
		{"no deletion works", func(a *account) { a.refuse = 1e9 }, func(*account) {}, true, false},
		{"a different zone has the ID", func(*account) {}, func(a *account) { a.zones["77"] = "customer" }, true, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "empty"), 0o700); err != nil {
				t.Fatal(err)
			}
			a := &account{t: t, dir: dir, zones: map[string]string{"5": "customer-files"}}
			x.change(a)
			var log strings.Builder
			limits := drill.Timing{Poll: time.Millisecond, Cleanup: time.Minute, Call: time.Second, Change: time.Second,
				Ready: 500 * time.Millisecond, Gone: 500 * time.Millisecond, Late: 20 * time.Millisecond, Looks: 3}
			s := Sandbox{CLI: a, Time: limits, Shape: drill.Recorded, Profile: "default", Dir: dir, Log: func(s string) { log.WriteString(s) }}
			key, err := s.Create(t.Context())
			if (err == nil && key == "key-77") != x.created {
				t.Fatalf("creation: %q %v", key, err)
			}
			x.later(a)
			// A new process removes the zone, only with the folder, and after a signal.
			dead, cancel := context.WithCancel(t.Context())
			cancel()
			next := Sandbox{CLI: a, Time: limits, Shape: drill.Recorded, Profile: "default", Dir: dir, Log: s.Log}
			if err := next.Load(); err != nil {
				t.Fatal(err)
			}
			err = next.Remove(dead)
			if (err == nil) != x.remove || (len(next.Book.Absent) == 3) != x.remove || (len(a.zones) == 1) != x.remove || a.zones["5"] == "" {
				t.Errorf("removal: %v, %+v, zones %v", err, next.Book, a.zones)
			}
			if strings.Contains(log.String()+fmt.Sprint(err), "key-77") || strings.Contains(log.String()+fmt.Sprint(err), "secret-of") {
				t.Error("a password is in the log")
			}
			if _, err := os.Stat(filepath.Join(dir, "private")); !os.IsNotExist(err) {
				t.Error("the folder with the password stays")
			}
		})
	}
}

// TestGateToZone uses the way of a live run: the gate gets an invented zone and password,
// and the zone behind it wants its own ones.
func TestGateToZone(t *testing.T) {
	f, content := example()
	s := selected(t, f)
	server, z := sandbox(t)
	if err := z.Upload(t.Context(), f, content); err != nil {
		t.Fatal(err)
	}
	send := func(method, key string, header ...string) *httptest.ResponseRecorder {
		g := &Gate{Host: Host, Zone: "invented", Fixture: f, Selection: s, Upstream: z, Expire: true}
		r := httptest.NewRequest(method, "https://"+Host+"/invented/"+f.Root()+key, nil)
		r.Header.Set("X-Amz-Date", time.Now().UTC().Format("20060102T150405Z"))
		r.Header.Set("Authorization", "invented")
		for i := 0; i < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		return w
	}
	// Bunny lists the marker of a folder also while the folder has files.
	server.Write(f.Root()+"backup/main/"+s.Base.Label+"/", nil)
	if _, err := z.Audit(t.Context(), f, s, false); err != nil {
		t.Error(err)
	}
	kept, old := s.Keep[0].Key, s.Delete[0].Key
	if w := send(http.MethodGet, kept, "Range", "bytes=0-6"); w.Code != http.StatusPartialContent || w.Body.String() != "content" {
		t.Errorf("a read gives %d %q", w.Code, w.Body)
	}
	if w := send(http.MethodGet, kept, "X-Amz-New", "1"); w.Code != http.StatusNotImplemented {
		t.Errorf("a header gets lost without an error: %d", w.Code)
	}
	if w := send(http.MethodDelete, kept); w.Code != http.StatusForbidden {
		t.Errorf("the deletion of a kept file gives %d", w.Code)
	}
	if w := send(http.MethodDelete, old); w.Code != http.StatusNoContent {
		t.Errorf("the deletion of an old file gives %d", w.Code)
	}
	// A 404 is trouble only for a file that must be there.
	other := s.Delete[1].Key
	send(http.MethodGet, old)
	server.Delete(f.Root() + other)
	before := len(z.Trouble())
	send(http.MethodGet, other)
	if got := z.Trouble(); before != 0 || len(got) != 1 || !strings.Contains(got[0], other+": 404") {
		t.Errorf("%d before, then %q", before, got)
	}
	_, keptThere := server.Read(f.Root() + kept)
	_, oldThere := server.Read(f.Root() + old)
	if !keptThere || oldThere {
		t.Errorf("kept file: %v, old file: %v", keptThere, oldThere)
	}
}
