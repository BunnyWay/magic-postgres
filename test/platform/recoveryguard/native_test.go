package recoveryguard

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
)

// nativeFake adds the logs, and a second app that ends again and again. The form of the
// log is an assumption, so it proves nothing about the platform.
type nativeFake struct {
	*fake
	// broken is one wrong fact about the second app or a log.
	broken string
	// code is the refusal of the image. MP401 is only for an older image.
	code string
	// looks counts the requests for each app: a line is late.
	looks map[string]int
	// command is true if the second app got a command.
	command bool
}

func newNativeFake(broken string) *nativeFake {
	return &nativeFake{fake: newFake(), broken: broken, code: message.ApprovalNeeded.Code, looks: map[string]int{}}
}

func (f *nativeFake) second() *fakeApp {
	for _, a := range f.apps {
		if strings.HasSuffix(a.name, "-persistence") {
			return a
		}
	}
	return nil
}

func (f *nativeFake) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	call := strings.Join(args, " ")
	if strings.HasPrefix(call, "api GET") && strings.Contains(call, "/logs?") {
		if f.hook != nil {
			f.hook(call)
		}
		if ctx.Err() != nil {
			return base.Reply{}, ctx.Err()
		}
		f.calls = append(f.calls, call)
		return f.log(args[2])
	}
	isSecond := strings.HasPrefix(call, "apps deploy") && strings.Contains(strings.Join(f.calls, "\n"), "apps deploy")
	if isSecond && f.broken == "no app" {
		f.calls = append(f.calls, call)
		return base.Reply{Out: []byte(hunter), Code: 1}, nil
	}
	reply, err := f.fake.Run(ctx, dir, args)
	a := f.second()
	if a == nil || err != nil {
		return reply, err
	}
	f.command = f.command || a.db.Command != nil
	switch {
	case isSecond && f.broken == "deploy error":
		reply.Code = 1
	case !strings.Contains(call, "--id "+a.id):
	case strings.HasPrefix(call, "apps show"):
		var v object
		json.Unmarshal(reply.Out, &v)
		v["status"], v["containerInstances"] = "failing", []object{}
		if f.broken == "runs elsewhere" {
			v["overview"] = object{"regions": []object{{"region": "XX", "pods": []object{{"name": "pod-" + a.id}}}}}
		}
		if f.broken == "other image" {
			v["containerTemplates"].([]any)[0].(object)["imageDigest"] = "sha256:0"
		}
		reply.Out, _ = json.Marshal(v)
	case strings.HasPrefix(call, "apps volumes list") && f.broken == "volume elsewhere":
		reply.Out = []byte(strings.Replace(string(reply.Out), `"region":"`+a.region+`"`, `"region":"XX"`, 1))
	case strings.HasPrefix(call, "apps endpoints list") && f.broken == "public second app":
		reply.Out = []byte(`[{"id":"e1"}]`)
	}
	return reply, nil
}

// log answers with the real texts of the image, and with a secret beside them.
func (f *nativeFake) log(path string) (base.Reply, error) {
	id, query, _ := strings.Cut(strings.TrimPrefix(path, "/mc/apps/"), "/logs?search=")
	word, _, _ := strings.Cut(query, "&")
	f.looks[id]++
	a := f.second()
	native := a != nil && a.id == id
	logs := []message.Message{message.Creating, message.Ready}
	if native {
		refused := message.ApprovalNeeded
		refused.Code = f.code
		logs = []message.Message{refused, refused}
		switch late := f.looks[id] > 20; {
		case f.broken == "never":
			logs = nil
		case f.broken == "other refusal":
			logs = []message.Message{message.BackupUnreadable}
		case f.broken == "one more refusal":
			logs = append(logs, message.BackupUnreadable)
		case f.broken == "log of all apps":
			logs = append(logs, message.Creating, message.Ready)
		case late && f.broken == "creates":
			logs = append(logs, message.Creating)
		case late && f.broken == "opens":
			logs = append(logs, message.Ready)
		case late && f.broken == "restores":
			logs = append(logs, message.Restoring)
		case late && f.broken == "both refusals":
			refused.Code = "MP401"
			logs = append(logs, refused)
		}
	} else if f.broken == "blind control" {
		logs = logs[1:]
	} else if f.broken == "source refuses" {
		logs = append(logs, message.ApprovalNeeded)
	}
	items := []object{}
	if f.looks[id] > 6 { // Nothing is there at once.
		for _, m := range logs {
			for line := range strings.Lines(m.Text("detail " + hunter)) {
				if strings.Contains(line, word) {
					items = append(items, object{"message": line, "copy": line, "at": "2026-12-25T10:00:00Z"})
				}
			}
		}
	}
	if native && f.broken == "search without effect" && len(items) == 0 {
		for range applog.Limit {
			items = append(items, object{"message": "[magic] INFO MP215: x"})
		}
	}
	answer := object{"items": items}
	if native && f.broken == "other form" {
		answer = object{"data": items}
	}
	code := 0
	if native && f.broken == "log fails" {
		code = 1
	}
	out, _ := json.Marshal(answer)
	return base.Reply{Out: out, Code: code}, nil
}

func native(f *nativeFake) Native {
	d := driver(f.fake)
	d.CLI = f
	return Native{d}
}

func TestNative(t *testing.T) {
	for _, x := range []struct{ broken, code, answer, other string }{
		{"", "MP420", "success", "none"},
		{"", "MP401", "success", "none"},
		{"deploy error", "MP420", "error", "none"}, // The app is the proof, and not the CLI.
		{"one more refusal", "MP420", "success", "MP304"},
	} {
		f := newNativeFake(x.broken)
		f.code = x.code
		n := native(f)
		s, err := n.Run(t.Context(), root(t), config())
		if err != nil || s.Result != "pass" || len(s.Passed) != 6 {
			t.Fatalf("%+v: %+v %v", x, s, err)
		}
		clean(t, f.fake, n.Driver)
		saved, _ := os.ReadFile(filepath.Join(n.source.dir, NativeResultFile))
		var back NativeSummary
		if json.Unmarshal(saved, &back) != nil || back.Class != "simulated" || back.Refusal != x.code || back.Database != "no-sign-in-log" ||
			back.Restore != "not-tested" || back.Takeover != "not-tested" || back.Fencing != "not-claimed" || back.Cleanup != "complete" ||
			back.Second.App.State != "gone" || back.Source.App.State != "gone" || back.Source.Zone.State != "gone" {
			t.Errorf("%s", saved)
		}
		start, last := back.Passed[4].Facts, back.Passed[5].Facts
		if start["deploy_answer"] != x.answer || start["volume"] == back.Passed[1].Facts["volume"] || last["refused"] != x.code ||
			last["other_refusals"] != x.other || last["status"] != "failing" || last["instances"] != "0" || last["quiet_looks"] != "6" {
			t.Errorf("%v %v", start, last)
		}
		// The source stops before the second app exists. No command starts anything there.
		all := strings.Join(f.calls, "\n")
		if strings.Count(all, "apps deploy") != 2 || strings.Index(all, "apps undeploy") > strings.LastIndex(all, "apps deploy") ||
			f.command || strings.Contains(all, "apps console --id "+back.Second.App.ID) {
			t.Error("wrong order, a command, or a wrong start")
		}
	}
}

// TestNativeFaults breaks one fact at a time. Each one must fail the run, and leave
// nothing. A missing proof is never a pass.
func TestNativeFaults(t *testing.T) {
	for broken, want := range map[string]string{
		"never":                 "exactly one of MP401 and MP420. Other refusals: none",
		"other refusal":         "Other refusals: MP304",
		"both refusals":         "exactly one",
		"creates":               "OPENED A DATABASE: MP202",
		"opens":                 "OPENED A DATABASE: MP201",
		"restores":              "OPENED A DATABASE: MP406",
		"log of all apps":       "OPENED A DATABASE",
		"blind control":         "does not show MP202",
		"source refuses":        "the source itself refused",
		"search without effect": "can hide",
		"other form":            "no list with the name items",
		"log fails":             "ended with the code 1",
		"no app":                "not in the list",
		"other image":           "exactly the image",
		"public second app":     "no endpoint",
		"same volume":           "volume of the source",
		"runs elsewhere":        "runs in a different region than ",
		"volume elsewhere":      "a volume is in a different region than ",
		"attached":              "still attached",
		"no backup":             "no first backup",
	} {
		t.Run(broken, func(t *testing.T) {
			t.Parallel()
			f := newNativeFake(broken)
			f.fault = broken // The other fake knows some of them.
			n := native(f)
			if slices.Contains([]string{"never", "other refusal", "both refusals", "blind control", "search without effect", "other form", "log fails",
				"no app", "other image", "attached", "no backup", "runs elsewhere", "volume elsewhere"}, broken) {
				n.Time.Ready = short
			}
			s, err := n.Run(t.Context(), root(t), config())
			if err == nil || s.Result != "fail" || s.Refusal != "not-proven" || s.Database != "not-proven" ||
				!strings.Contains(err.Error(), want) || strings.Contains(err.Error(), hunter) {
				t.Fatalf("%s %s %v", s.Result, s.Refusal, err)
			}
			clean(t, f.fake, n.Driver)
		})
	}
}

// TestNativeInterrupted stops the run at each command. The cleanup still removes all.
func TestNativeInterrupted(t *testing.T) {
	f := newNativeFake("")
	if _, err := native(f).Run(t.Context(), root(t), config()); err != nil {
		t.Fatal(err)
	}
	for i := range f.calls {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			f := newNativeFake("")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			count := 0
			f.hook = func(string) {
				if count++; count == i+1 {
					cancel()
				}
			}
			n := native(f)
			n.Run(ctx, root(t), config())
			clean(t, f.fake, n.Driver)
		})
	}
}

func TestNativeCleanup(t *testing.T) {
	for _, fault := range []string{"app stays", "zone stays"} {
		f := newNativeFake("")
		f.fault = fault
		n := native(f)
		n.Time.Gone = short / 5 // It ends three times.
		s, err := n.Run(t.Context(), root(t), config())
		if err == nil || s.Result != "fail" || s.Cleanup != "incomplete" || !strings.Contains(err.Error(), "recoveryguard cleanup -dir") {
			t.Errorf("%s: %s %v", fault, s.Cleanup, err)
		}
		f.fault = ""
		if err := errors.Join(n.Cleanup(t.Context(), n.guard.dir), n.Cleanup(t.Context(), n.source.dir)); err != nil {
			t.Error(err)
		}
		clean(t, f.fake, n.Driver)
	}
}

func TestNativePlan(t *testing.T) {
	text, err := NativePlan(config())
	if err != nil || strings.Contains(text, `"command"`) || strings.Contains(text, "RESTORE_") ||
		!strings.Contains(text, "/mc/apps/ID/logs?search=MP401&limit=100") || !strings.Contains(text, `"endpoints": []`) {
		t.Errorf("%s %v", text, err)
	}
	n := native(newNativeFake(""))
	if err := n.reserve(root(t), config(), 2); err != nil {
		t.Fatal(err)
	}
	if _, err := n.search(t.Context(), n.guard, codeReady); err == nil {
		t.Error("a search before the app exists")
	}
	n.guard.Book.App.State, n.guard.Book.App.ID = "owned", "SIM1"
	if _, err := n.search(t.Context(), n.guard, "password"); err == nil {
		t.Error("a search for a different word")
	}
}
