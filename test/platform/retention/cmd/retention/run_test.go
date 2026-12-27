package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/retention"
	"github.com/BunnyWay/magic-postgres/test/s3"
)

const password = "key-of-the-new-zone"

var image = "postgres@sha256:" + strings.Repeat("0", 64)

// rig is a run with a CLI in memory, a local S3, and scripts for git, docker, and go.
type rig struct {
	live
	t     *testing.T
	bin   string
	log   strings.Builder
	zones map[string]string // from the ID to the name
	place base.Place        // of the new zone
	calls []string
	// before sees each command of the CLI.
	before func(line string)
	// fault tells if the planted fault was there. The cleanup must not start before it.
	fault func() bool
	// server is the S3 of the new zone. It goes with the zone.
	server *s3.Server
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t, bin: t.TempDir(), zones: map[string]string{"5": "customer-files"}, before: func(string) {}, fault: func() bool { return true }}
	r.live = live{image: image, repo: t.TempDir(), out: &r.log, pause: time.Millisecond}
	r.sandbox = retention.Sandbox{CLI: r, Shape: base.Recorded, Profile: "default", Region: platform.Regions[0].Apps, Dir: filepath.Join(t.TempDir(), "run"), Log: func(s string) { fmt.Fprintln(&r.log, s) },
		Time: base.Timing{Poll: time.Millisecond, Work: time.Minute, Cleanup: time.Minute, Call: time.Minute, Change: time.Minute,
			Ready: 10 * time.Second, Gone: 10 * time.Second, Late: 20 * time.Millisecond, Looks: 3}}
	r.connect = func(region base.Place, name, key string) (*retention.Zone, error) {
		if region != r.place {
			t.Errorf("the tool looks for the zone in %s, and it is in %s", region, r.place)
		}
		server, err := s3.Start(name, key, "")
		if err != nil {
			return nil, err
		}
		r.server = server
		t.Cleanup(server.Close)
		return retention.Local(fmt.Sprintf("127.0.0.1:%d", server.Port), name, key, s3.Region, server.CA)
	}
	six := []string{"1", "2", "3", "4", "5", "6"}
	r.evidence(retention.Live{GateRefuses: true, Points: []retention.Point{
		{Requests: [2]int{3, 0}, Restored: six, Passed: true}, {Requests: [2]int{5, 15}, Restored: six, Passed: true}}})
	var passes strings.Builder
	for _, name := range behaviour {
		passes.WriteString(strings.Repeat("--- PASS: "+name+" (0.00s)\n", repeats))
	}
	r.file("behaviour", passes.String())
	r.file("git", "#!/bin/sh\n[ \"$1\" = status ] || echo revision\n")
	r.file("docker", "#!/bin/sh\n[ \"$1 $2 $3\" != 'image inspect -f' ] || echo sha256:image\n")
	r.file("go", "#!/bin/sh\ncase \"$*\" in\n*./test/s3) cat "+r.bin+"/behaviour ;;\n*) echo \"encrypted=$RETENTION_ENCRYPTED\"; cp "+r.bin+"/live \"$RETENTION_LIVE\"; touch "+r.bin+"/written ;;\nesac\n")
	t.Setenv("PATH", r.bin+":/usr/bin:/bin")
	return r
}

// has tells if a script made this file.
func (r *rig) has(name string) bool {
	_, err := os.Stat(filepath.Join(r.bin, name))
	return err == nil
}

func (r *rig) file(name, text string) {
	if err := os.WriteFile(filepath.Join(r.bin, name), []byte(text), 0o700); err != nil {
		r.t.Fatal(err)
	}
}

// evidence is what the stand-in of TestLive writes.
func (r *rig) evidence(l retention.Live) {
	text, err := json.Marshal(l)
	if err != nil {
		r.t.Fatal(err)
	}
	r.file("live", string(text))
}

// Run is the CLI. A stopped command gives no answer. Nothing must stop a command that changes
// something, because nobody knows then if it had its effect.
func (r *rig) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	line := strings.Join(args, " ")
	r.calls = append(r.calls, line)
	r.before(line)
	if ctx.Err() != nil && (strings.HasPrefix(line, "storage zones create ") || strings.HasPrefix(line, "storage zones delete ")) {
		r.t.Errorf("the end of the run cuts %q", line)
		return base.Reply{}, ctx.Err()
	}
	var out string
	switch {
	case line == "--version":
		out = platform.HelpVersion + " linux"
	case strings.HasPrefix(line, "storage zones list "):
		var items []string
		for id, name := range r.zones {
			items = append(items, fmt.Sprintf(`{"Id":%s,"Name":%q,"Region":%q,"Password":%q,"PullZones":[]}`, id, name, r.place.Code(), password))
		}
		out = "[" + strings.Join(items, ",") + "]"
	case strings.HasPrefix(line, "storage zones create "):
		r.zones["77"], r.place = args[3], base.Place(args[5])
	case strings.HasPrefix(line, "storage zones credentials 77 "):
		text := fmt.Sprintf("AWS_ACCESS_KEY_ID=%s\nAWS_SECRET_ACCESS_KEY=%s\nAWS_ENDPOINT_URL=https://%s\nAWS_REGION=%s\n", r.zones["77"], password, r.place.S3Host(), r.place.S3Region())
		if err := os.WriteFile(filepath.Join(dir, ".env"), []byte(text), 0o600); err != nil {
			return base.Reply{}, err
		}
	case strings.HasPrefix(line, "storage zones delete 77 --force "):
		if !r.fault() {
			r.t.Error("the cleanup starts before the planted fault")
		}
		delete(r.zones, "77")
		if r.server != nil {
			r.server.Close()
		}
	default:
		r.t.Errorf("a command that is not planned: %s", line)
	}
	return base.Reply{Out: []byte(out)}, ctx.Err()
}

// clean proves that the zone of the run is gone, that the other zone stays, and that no
// file and no line has the password.
func (r *rig) clean() {
	r.t.Helper()
	if len(r.zones) != 1 || r.zones["5"] == "" {
		r.t.Errorf("zones %v", r.zones)
	}
	if book := r.sandbox.Book; !book.Began.IsZero() && len(book.Absent) != 3 {
		r.t.Errorf("no proof that the zone is gone: %+v", book)
	}
	text := r.log.String()
	err := filepath.WalkDir(r.sandbox.Dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		text += string(data)
		return err
	})
	if err != nil {
		r.t.Error(err)
	}
	if strings.Contains(text, password) {
		r.t.Error("the password is in the log or in a file")
	}
}

// summary reads the saved evidence.
func (r *rig) summary() map[string]any {
	r.t.Helper()
	return object(r.t, filepath.Join(r.sandbox.Dir, "evidence", "summary.json"))
}

func object(t *testing.T, path string) (m map[string]any) {
	t.Helper()
	text, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(text, &m)
	}
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// TestEvidence compares a good run with the recorded evidence of a live run. The live list
// reads its stand-in for this evidence, so both must have the same form.
func TestEvidence(t *testing.T) {
	for folder, encrypted := range map[string]bool{"retention": false, "retention-passphrase": true} {
		t.Run(folder, func(t *testing.T) {
			r := newRig(t)
			r.encrypted = encrypted
			if err := r.run(t.Context()); err != nil {
				t.Fatalf("%v\n%s", err, &r.log)
			}
			r.clean()
			if strings.Contains(r.log.String(), "encrypted=1\n") != encrypted {
				t.Errorf("TestLive gets a wrong RETENTION_ENCRYPTED:\n%s", &r.log)
			}
			got := r.summary()
			// The recorded file does not have these fields.
			for _, name := range []string{"revision", "image_id", "began", "ended", "behaviour", "live", "zone", "zone_ready_seconds", "allowance_usd", "problems"} {
				if _, ok := got[name]; !ok {
					t.Errorf("the evidence has no field %s", name)
				}
				delete(got, name)
			}
			if got["region"] != string(platform.Regions[0].Apps) || got["zone_region"] != string(platform.Regions[0].Zone) {
				t.Errorf("the evidence names %v and %v", got["region"], got["zone_region"])
			}
			delete(got, "region") // The recorded runs did not select a region.
			delete(got, "zone_region")
			if got["image"] != image {
				t.Errorf("image %v", got["image"])
			}
			got["image"] = "IMAGE"
			r2 := got["needs"].(map[string]any)["R2"].(map[string]any)
			r2["detail"] = strings.Replace(r2["detail"].(string), r.sandbox.Book.Name+" with the ID 77:", "mpg-ret-example with the ID 1:", 1)
			if want := object(t, "../../../live/testdata/"+folder+"/summary.json"); !reflect.DeepEqual(got, want) {
				t.Errorf("got  %v\nwant %v", got, want)
			}

			// A later program must read the zone of a run that died.
			book, err := os.ReadFile(filepath.Join(r.sandbox.Dir, "zone.json"))
			if err != nil {
				t.Fatal(err)
			}
			text := regexp.MustCompile(`"20[0-9T:.-]+Z"`).ReplaceAllString(strings.Replace(string(book), r.sandbox.Book.Name, "NAME", 1), "TIME")
			look := "    {\n      \"at\": TIME,\n      \"zones\": 1\n    }"
			if want := "{\n  \"name\": \"NAME\",\n  \"id\": \"77\",\n  \"began\": TIME,\n  \"absent\": [\n" + look + ",\n" + look + ",\n" + look + "\n  ]\n}"; text != want {
				t.Errorf("zone.json is\n%s\nwant\n%s", text, want)
			}
		})
	}
}

// TestSetting has a setting with only one region, and its zone in a different one.
func TestSetting(t *testing.T) {
	before := platform.Regions
	platform.Regions = []platform.Region{{Apps: "XA", Zone: "XB"}}
	t.Cleanup(func() { platform.Regions = before })
	r := newRig(t)
	r.file("go", "#!/bin/sh\ncase \"$*\" in\n*./test/s3) cat "+r.bin+"/behaviour ;;\n*) echo \"$BUNNY_S3_REGION $BUNNY_S3_ENDPOINT\"; cp "+r.bin+"/live \"$RETENTION_LIVE\" ;;\nesac\n")
	if err := r.run(t.Context()); err != nil {
		t.Fatalf("%v\n%s", err, &r.log)
	}
	r.clean()
	if got := r.summary(); r.place != "XB" || got["region"] != "XA" || got["zone_region"] != "XB" || !strings.Contains(r.log.String(), "XB xb-s3.storage.bunnycdn.com\n") {
		t.Errorf("the zone is in %s, and the evidence has %v and %v\n%s", r.place, got["region"], got["zone_region"], &r.log)
	}
	r = newRig(t)
	for _, region := range []base.Place{"DE", ""} {
		r.sandbox.Region = region
		if err := r.run(t.Context()); err == nil || !strings.Contains(err.Error(), "must be one of [XA]") || len(r.calls) > 0 {
			t.Errorf("%q: %v, commands %q", region, err, r.calls)
		}
	}
}

// TestInterrupted stops the run at each command of the CLI. The cleanup still removes the zone.
func TestInterrupted(t *testing.T) {
	good := newRig(t)
	if err := good.run(t.Context()); err != nil {
		t.Fatal(err)
	}
	cleanup := false
	for i, line := range good.calls {
		cleanup = cleanup || i > 0 && strings.HasPrefix(good.calls[i-1], "storage zones credentials ")
		t.Run(fmt.Sprintf("%d %s", i+1, strings.Join(strings.Fields(line)[:min(3, len(strings.Fields(line)))], " ")), func(t *testing.T) {
			r := newRig(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.before = func(string) {
				if len(r.calls) == i+1 {
					cancel()
				}
			}
			err := r.run(ctx)
			r.clean()
			// A stop during the cleanup changes nothing: the proofs are complete.
			want := "fail"
			if cleanup {
				want = "pass"
			}
			if (err == nil) != cleanup || !cleanup && !errors.Is(err, context.Canceled) || r.summary()["result"] != want {
				t.Errorf("the run gives %v, and the evidence %v", err, r.summary()["result"])
			}
			made := i >= 2 // --version and the first list come before the creation.
			if made != strings.Contains(strings.Join(r.calls, "\n"), "storage zones delete 77 ") {
				t.Errorf("commands %q", r.calls)
			}
		})
	}
}

// TestFrame plants faults after the creation of the zone. The zone goes after each one.
func TestFrame(t *testing.T) {
	t.Run("panic", func(t *testing.T) {
		r := newRig(t)
		planted := false
		r.fault = func() bool { return planted }
		r.connect = func(base.Place, string, string) (*retention.Zone, error) {
			planted = true
			panic("planted")
		}
		func() {
			defer func() {
				if got := recover(); got != "planted" {
					t.Errorf("the run hides the panic: %v", got)
				}
			}()
			r.run(t.Context())
		}()
		r.clean()
		if s := r.summary(); s["result"] != "fail" {
			t.Errorf("got %v", s)
		}
	})

	t.Run("time limit", func(t *testing.T) {
		r := newRig(t)
		r.sandbox.Time.Work = 3 * time.Second
		r.file("go", "#!/bin/sh\ntouch "+r.bin+"/started\nexec sleep 20\n")
		began := time.Now()
		r.fault = func() bool { return r.has("started") && time.Since(began) >= r.sandbox.Time.Work }
		err := r.run(t.Context())
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("got %v", err)
		}
		r.clean()
		if s := r.summary(); s["result"] != "fail" || !strings.Contains(fmt.Sprint(s["problems"]), "context deadline exceeded") {
			t.Errorf("got %v", s)
		}
	})

	t.Run("zone stays", func(t *testing.T) {
		r := newRig(t)
		r.sandbox.Time.Gone = 50 * time.Millisecond
		r.before = func(line string) {
			if strings.Contains(strings.Join(r.calls, "\n"), "storage zones delete ") {
				r.zones["77"] = r.sandbox.Book.Name
			}
		}
		err := r.run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "NOT REMOVED: zone "+r.sandbox.Book.Name+", ID \"77\"") {
			t.Errorf("got %v", err)
		}
		s := r.summary()
		if r2 := s["needs"].(map[string]any)["R2"].(map[string]any); s["result"] != "fail" || r2["result"] != "fail" {
			t.Errorf("got %v", s)
		}
	})

	t.Run("password in the evidence", func(t *testing.T) {
		r := newRig(t)
		r.evidence(retention.Live{Trouble: []string{password}})
		r.fault = func() bool { return r.has("written") }
		err := r.run(t.Context())
		if err == nil || !strings.Contains(err.Error(), "the password is in the evidence, so nothing is saved") || strings.Contains(err.Error(), password) {
			t.Errorf("got %v", err)
		}
		r.clean()
		if _, err := os.Stat(filepath.Join(r.sandbox.Dir, "evidence", "summary.json")); !os.IsNotExist(err) {
			t.Error("the evidence with the password is saved")
		}
	})
}

// TestFolder refuses a folder below settings of the CLI, because the CLI looks there too.
func TestFolder(t *testing.T) {
	for _, name := range []string{".git", ".env", ".bunny", "bunny.jsonc"} {
		r := newRig(t)
		above := t.TempDir()
		if err := errors.Join(os.WriteFile(filepath.Join(above, name), nil, 0o600), os.Mkdir(filepath.Join(above, "runs"), 0o700)); err != nil {
			t.Fatal(err)
		}
		r.sandbox.Dir = filepath.Join(above, "runs", "run")
		if err := r.run(t.Context()); err == nil || !strings.Contains(err.Error(), name) || len(r.calls) > 0 {
			t.Errorf("%s: %v after %q", name, err, r.calls)
		}
	}
}
