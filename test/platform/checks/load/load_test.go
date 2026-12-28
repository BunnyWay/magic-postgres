package load

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/outage"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

func TestLongest(t *testing.T) {
	for name, x := range map[string]struct {
		looks []look
		want  float64
	}{
		"nothing waits":       {[]look{{100, 100, 90}, {110, 110, 90}}, 0},
		"a file waits":        {[]look{{100, 95, 90}, {110, 95, 90}}, 15},
		"an upload between":   {[]look{{100, 100, 90}, {180, 180, 130}}, 30},
		"it waited before":    {[]look{{100, 95, 90}, {180, 180, 130}}, 35},
		"a crash":             {[]look{{100, 100, 90}, {180, 180, 0}}, 80},
		"upload, then a wait": {[]look{{100, 100, 90}, {110, 104, 105}}, 6},
	} {
		if got := longest(x.looks); got != x.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// invented is a database with this answer to each script.
func invented(out string, err error, scripts *[]string) Database {
	return Database{Time: base.Timing{Change: time.Minute}, Log: func(string) {}, Database: outage.Database{
		Until: func(_ context.Context, _ string, look func() (bool, error)) error { _, err := look(); return err },
	}, Long: func(_ context.Context, _ time.Duration, _, script string) (string, error) {
		*scripts = append(*scripts, script)
		return out, err
	}}
}

// TestBatch has a command that failed after some answers. Each complete line is still an answer.
func TestBatch(t *testing.T) {
	var scripts []string
	d := invented("confirmed=11\nconfirmed=12\nconfirmed=99\nconfirmed=1", errors.New("the restart cut it"), &scripts)
	if got := d.Batch(t.Context(), time.Minute, 11, 20, 0); len(got) != 2 || !got[11] || !got[12] {
		t.Errorf("%v", got)
	}
	journal := filepath.Join(t.TempDir(), "orders.jsonl")
	l := New("0123abcd", invented("confirmed=1\nconfirmed=2\n", nil, &scripts), nil, journal)
	if n, err := l.Orders(t.Context(), 200); n != 2 || err != nil {
		t.Errorf("%d %v", n, err)
	}
	// The next batch begins after the unknown orders too.
	if last, err := l.Last(); last != 200 || err != nil {
		t.Errorf("%d %v", last, err)
	}
	// Both tools refuse a longer command. The marks of a tool need less than 100 bytes.
	if err := errors.Join(l.Tables(t.Context(), l.layout), l.bulk(t.Context())); err == nil {
		t.Error("bulk rows without an answer")
	}
	for _, s := range append(scripts, lookScript, writerScript, countScript, besideScript) {
		if n := len(s) + 3*strings.Count(s, "'"); n > 3800 {
			t.Errorf("%d bytes: %.80s", n, s)
		}
	}
}

func TestLook(t *testing.T) {
	good := map[string]string{"at": "100.5", "oldest": "none", "uploaded": "none"}
	for name, change := range map[string]func(map[string]string){
		"":                func(map[string]string) {},
		"no time":         func(m map[string]string) { delete(m, "at") },
		"no number":       func(m map[string]string) { m["oldest"] = "x" },
		"nothing uploads": func(m map[string]string) { delete(m, "uploaded") },
	} {
		got := map[string]string{}
		for k, v := range good {
			got[k] = v
		}
		change(got)
		l := New("0123abcd", Database{}, func(context.Context, string, string) (map[string]string, error) { return got, nil }, "")
		if x, err := l.look(t.Context()); (err == nil) != (name == "") || name == "" && x != (look{100.5, 100.5, 0}) {
			t.Errorf("%s: %v %v", name, x, err)
		}
	}
}

func TestFacts(t *testing.T) {
	if _, err := Facts(scale.Loss{}); err == nil {
		t.Error("a comparison without a confirmed order proves nothing")
	}
	if got, err := Facts(scale.Loss{Confirmed: 3, Uncertain: 2, Missing: 1}); err != nil || got["orders_confirmed"] != "3" || got["orders_unknown"] != "2" || got["orders_missing"] != "1" {
		t.Errorf("%v %v", got, err)
	}
}
