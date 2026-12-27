package retention

import (
	"crypto/md5"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// TestLive is the rehearsal in a real zone of bunny.net. Only "retention run" starts it,
// because this command makes the zone, and removes it also after a time limit.
func TestLive(t *testing.T) {
	file := os.Getenv("RETENTION_LIVE")
	if file == "" {
		t.Skip("needs a zone of bunny.net: use the command retention run")
	}
	zone, err := Bunny(base.Place(os.Getenv("BUNNY_S3_REGION")), os.Getenv("BUNNY_S3_ZONE"), os.Getenv("BUNNY_S3_KEY"))
	if err != nil {
		t.Fatal(err)
	}
	image := os.Getenv("RETENTION_TEST_IMAGE")
	a, inside := newAuthority(t), program(t)
	passphrase := ""
	if os.Getenv("RETENTION_ENCRYPTED") != "" {
		passphrase = testPassphrase
	}
	// The default of BACKUP_DAYS. The full backup of day -26 has no incremental one.
	history := []int{-34, -30, -26, -18, -16, -14, -12, -10, -8, -6, -4, -2, 0}
	f, content := makeHistory(t, a, image, inside, docker.Volume(t), history, 14, -18, passphrase)
	if err := f.Check(time.Now()); err != nil {
		t.Fatal(err)
	}
	if b := f.Backups; strings.Contains(b[2].Label, "_") || strings.Contains(b[3].Label, "_") {
		t.Fatalf("the full backup %s is not alone", b[2].Label)
	}
	f.Moments = append(f.Moments, firstKept(t, f, 5, "-34 -30 -26 -18 -16 -14"))
	s := selectedNow(t, f)
	t.Logf("fixture: %d files, %d to delete, %d to keep, base %s, old %v", len(f.Objects), len(s.Delete), len(s.Keep), s.Base.Label, s.Old)

	out := Live{Fixture: f.ID, Image: image}
	save := func() {
		out.Trouble = zone.Trouble()
		text, err := json.Marshal(out, jsontext.WithIndent("  "))
		if err == nil {
			err = os.WriteFile(file, text, 0o600)
		}
		if err != nil {
			t.Error(err)
		}
	}
	t.Run("list after a deletion", func(t *testing.T) {
		defer save()
		out.Lists = listsAfterDeletion(t, zone)
	})
	// The two points of TestRehearsal.
	for _, x := range []struct {
		name string
		dies int
		ends bool
	}{
		{"before the new list of backups", 3, false},
		{"after the new list of backups", 5, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			p := Point{Name: x.name, Kept: len(s.Keep)}
			defer func() { out.Points = append(out.Points, p); save() }()
			r := rehearsal{t: t, authority: a, image: image, inside: inside, fixture: f, selection: s, zone: zone, volume: docker.Volume(t)}
			// A failed point can leave files.
			if err := zone.Remove(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			if err := zone.Upload(t.Context(), f, content); err != nil {
				t.Fatal(err)
			}
			if !out.GateRefuses {
				r.gateRefuses()
				out.GateRefuses = true
			}
			r.live(&p, x.dies, x.ends)
			if err := zone.Remove(t.Context(), f); err != nil {
				t.Fatal(err)
			}
			p.Passed = !t.Failed()
		})
	}
}

// listsAfterDeletion reads the list directly after each of 20 deletions of two files.
func listsAfterDeletion(t *testing.T, z *Zone) (l Lists) {
	for ; l.Total < 20; l.Total++ {
		folder := fmt.Sprintf("behaviour/list-%d/", l.Total)
		for _, name := range []string{"1", "2"} {
			if _, err := z.Do(t.Context(), http.StatusOK, http.MethodPut, folder+name, nil, []byte("x")); err != nil {
				t.Fatal(err)
			}
		}
		body := deletion(folder+"1", folder+"2")
		sum := md5.Sum(body)
		if _, err := z.Do(t.Context(), http.StatusOK, http.MethodPost, "", url.Values{"delete": {""}}, body, "Content-MD5", base64.StdEncoding.EncodeToString(sum[:])); err != nil {
			t.Fatal(err)
		}
		found, err := z.List(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		_, one := found[folder+"1"]
		_, two := found[folder+"2"]
		if one || two {
			l.Stale++
		}
		if _, ok := found[folder]; ok {
			l.Markers++
		}
	}
	if err := z.RemoveBehaviour(t.Context()); err != nil {
		t.Fatal(err)
	}
	return l
}

func selectedNow(t *testing.T, f Fixture) Selection {
	t.Helper()
	s, err := f.Select(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func (r *rehearsal) liveGate() *Gate {
	g := r.gate()
	g.Upstream = r.zone
	return g
}

// gateRefuses sends the deletion of a kept file. The next comparison of the zone also
// proves that the file is still there.
func (r *rehearsal) gateRefuses() {
	r.t.Helper()
	g, answer := r.liveGate(), httptest.NewRecorder()
	q := httptest.NewRequest(http.MethodDelete, "https://"+host+"/"+testZone+"/"+r.fixture.Root()+r.selection.Keep[0].Key, nil)
	q.Header.Set("X-Amz-Date", time.Now().UTC().Format("20060102T150405Z"))
	g.ServeHTTP(answer, q)
	if answer.Code != http.StatusForbidden || g.Refused() == "" {
		r.t.Fatalf("the gate permits the deletion of a kept file: %d", answer.Code)
	}
	if _, err := r.zone.Audit(r.t.Context(), r.fixture, r.selection, false); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rehearsal) liveRestores(p *Point, when string) {
	r.t.Helper()
	for _, m := range r.fixture.Moments {
		restore(r.t, r.authority, r.image, r.fixture, r.selection, r.zone, m)
		if r.t.Failed() {
			r.t.FailNow()
		}
		p.Restored = append(p.Restored, m.Name+" "+when)
	}
}

func (r *rehearsal) live(p *Point, dies int, ends bool) {
	t, f, s := r.t, r.fixture, r.selection
	p.Old[0] = len(s.Delete)
	var c *docker.Container
	killed := make(chan error, 1)
	g := r.liveGate()
	g.Before = func(n int, _ []string) bool {
		if n == dies {
			killed <- exec.Command("docker", "kill", c.ID).Run()
		}
		return n < dies
	}
	c = r.expirer(g)
	c.Put(data+".backup/journal.json", string(f.Journal), "postgres")
	out, err := c.Exec("/inside", "expire", data, f.Phrase(testZone))
	p.Requests[0] = g.Deletions()
	select {
	case kill := <-killed:
		if err == nil || kill != nil || g.Refused() != "" {
			t.Fatalf("no correct interruption: %v, %v, gate %q: %s", err, kill, g.Refused(), out)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("no interruption: %v, %d requests to delete, gate %q: %s", err, g.Deletions(), g.Refused(), out)
	}
	if p.Old[1], err = r.zone.Audit(t.Context(), f, s, false); err != nil {
		t.Fatal("after the interruption: ", err)
	}
	if p.Old[1] == 0 || p.Old[1] == p.Old[0] {
		t.Fatalf("%d of %d old files are there, so the interruption was not in the middle", p.Old[1], p.Old[0])
	}
	t.Logf("after the interruption, %d of %d old files are there", p.Old[1], p.Old[0])
	r.liveRestores(p, "after the interruption")

	g = r.liveGate()
	out, err = r.expirer(g).Exec("/inside", "expire", data, f.Phrase(testZone))
	p.Next, p.Requests[1] = out, g.Deletions()
	t.Log("the next deletion says: ", out)
	if err != nil || g.Refused() != "" {
		t.Fatalf("the next deletion gives: %v, gate %q", err, g.Refused())
	}
	deleted, kept := strings.Contains(out, message.BackupsDeleted.Code+" "), strings.Contains(out, message.BackupsKept.Code+" ")
	// The comparison is first, so an unexpected refusal has it too.
	if p.Old[2], err = r.zone.Audit(t.Context(), f, s, deleted && !kept); err != nil {
		t.Fatal("after the next deletion: ", err)
	}
	if deleted != ends || kept == ends || kept && !strings.Contains(out, "wants to delete something different") {
		t.Fatalf("UNEXPECTED result of the product, but all kept files are the same, with %d old files before and %d now: %s", p.Old[1], p.Old[2], out)
	}
	if !ends && (p.Old[2] != p.Old[1] || g.Deletions() != 0) {
		t.Fatalf("the product refuses, but deletes: %d old files before, %d now", p.Old[1], p.Old[2])
	}
	r.liveRestores(p, "after the next deletion")
}
