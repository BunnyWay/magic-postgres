package restore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// These answers have the format of pgBackRest 2.60.2. The tests in test/restore
// use the real tool.
const (
	catalogInfo = `[{"archive":[{"database":{"id":1,"repo-key":1},"id":"19-1","max":"00000002000000000000000B","min":"000000010000000000000008"}],"backup":[` +
		`{"archive":{"start":"000000010000000000000009","stop":"000000010000000000000009"},"database":{"id":1,"repo-key":1},"error":false,"label":"20261224-165547F","lsn":{"start":"0/00900028","stop":"0/00900128"},"timestamp":{"start":1798131347,"stop":1798131348},"type":"full"},` +
		`{"archive":{"start":"00000001000000000000000A","stop":"00000001000000000000000B"},"database":{"id":1,"repo-key":1},"error":false,"label":"20261224-165547F_20261224-165549I","lsn":{"start":"0/00A00028","stop":"0/00B00050"},"timestamp":{"start":1798131349,"stop":1798131350},"type":"incr"}],` +
		`"db":[{"id":1,"repo-key":1,"system-id":7722915325630316574,"version":"19"}],"name":"main","status":{"code":0,"message":"ok"}}]`
	catalogFolder = "archive/main/19-1/0000000100000000/"
	catalogFiles  = `{".":{"type":"path"},"archive/main/19-1/00000002.history":{"type":"file","size":41,"time":1798131400},` +
		`"` + catalogFolder + `000000010000000000000009-6b206769f4ca6b3fd76c30cb3faff4a1d9b06100.gz":{"type":"file","size":1226,"time":1798131348},` +
		`"` + catalogFolder + `00000001000000000000000A-a508bd38e96bc5cea8c98e21ea4c9acb32c8dc86":{"type":"file","size":1290,"time":1798131349},` +
		`"` + catalogFolder + `00000001000000000000000B-fb8b2466d04723b2928616abf4a4f939f902e825.gz":{"type":"file","size":0,"time":1798131350},` +
		`"` + catalogFolder + `00000001000000000000000B.partial-fb8b2466d04723b2928616abf4a4f939f902e825.gz":{"type":"file","size":10,"time":1798131350},` +
		`"` + catalogFolder + `000000010000000000000009.00000028.backup":{"type":"file","size":374,"time":1798131348},` +
		`"archive/main/18-9/0000000100000000/0000000100000000000000FF-fb8b2466d04723b2928616abf4a4f939f902e825.gz":{"type":"file","size":10,"time":1798131350},` +
		`"archive/main/archive.info":{"type":"file","size":255,"time":1798131350}}`
	catalogHistory = "1\t0/A80000\tno recovery target specified\n"
)

func catalog(answers map[string]Answer) Catalog {
	return Catalog{Where: shop, Stanza: "main",
		Run: func(_ context.Context, args ...string) Answer { return answers[args[0]] },
		Judge: func(info, files Answer) (State, map[string]bool) {
			return Usable, map[string]bool{"20261224-165547F": true}
		}}
}

func TestCatalogLook(t *testing.T) {
	answers := func() map[string]Answer {
		return map[string]Answer{"info": {Stdout: []byte(catalogInfo)}, "repo-ls": {Stdout: []byte(catalogFiles)}, "repo-get": {Stdout: []byte(catalogHistory)}}
	}
	a, err := catalog(answers()).Look(t.Context())
	if err != nil || a.State != Usable || a.SystemID != 7722915325630316574 || a.Major != "19" || len(a.Backups) != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	if b := a.Backups[0]; !b.Good || b.First != "000000010000000000000009" || b.StartLSN != 0x900028 || b.StopLSN != 0x900128 || !b.Stop.Equal(time.Unix(1798131348, 0)) {
		t.Errorf("%+v", b)
	}
	if a.Backups[1].Good {
		t.Error("nobody said that the second backup is good")
	}
	slices.SortFunc(a.Files, func(x, y File) int { return strings.Compare(x.Name, y.Name) })
	if len(a.Files) != 2 || a.Files[0].Name != "000000010000000000000009" || a.Files[1].Name != "00000001000000000000000A" || !a.Files[1].At.Equal(time.Unix(1798131349, 0)) {
		t.Errorf("%+v", a.Files)
	}
	if h := a.Histories; len(h) != 1 || h[0].Name != "00000002.history" || string(h[0].Content) != catalogHistory || !h[0].At.Equal(time.Unix(1798131400, 0)) {
		t.Errorf("%+v", h)
	}

	for title, change := range map[string]func(map[string]Answer, *Catalog){
		"no info":    func(a map[string]Answer, _ *Catalog) { a["info"] = Answer{Exit: 103} },
		"no list":    func(a map[string]Answer, _ *Catalog) { a["repo-ls"] = Answer{Exit: 103} },
		"no history": func(a map[string]Answer, _ *Catalog) { a["repo-get"] = Answer{Exit: 103} },
		"error with exit 0": func(a map[string]Answer, _ *Catalog) {
			a["info"] = Answer{Stdout: a["info"].Stdout, Stderr: []byte("ERROR: [1]")}
		},
		"wrong list": func(a map[string]Answer, _ *Catalog) { a["repo-ls"] = Answer{Stdout: []byte("[]")} },
		"no time": func(a map[string]Answer, _ *Catalog) {
			a["repo-ls"] = Answer{Stdout: []byte(strings.ReplaceAll(catalogFiles, `,"time":1798131348`, ""))}
		},
		"unknown": func(_ map[string]Answer, c *Catalog) {
			c.Judge = func(Answer, Answer) (State, map[string]bool) { return Unknown, nil }
		},
		"no judge": func(_ map[string]Answer, c *Catalog) { c.Judge = nil },
	} {
		list := answers()
		c := catalog(list)
		change(list, &c)
		if a, err := c.Look(t.Context()); reasonOf(err) != ReasonUnreadable {
			t.Errorf("%s: %+v %v", title, a, err)
		}
	}
	// An empty place has no database, and this is not an error.
	empty := catalog(map[string]Answer{"info": {Stdout: []byte("[]")}, "repo-ls": {Stdout: []byte("{}")}})
	empty.Judge = func(Answer, Answer) (State, map[string]bool) { return Empty, nil }
	if a, err := empty.Look(t.Context()); err != nil || a.State != Empty {
		t.Errorf("%+v %v", a, err)
	}
}

func TestCatalogDescribe(t *testing.T) {
	var got []string
	c := catalog(nil)
	c.Run = func(_ context.Context, args ...string) Answer { got = args; return Answer{Exit: 1} }
	if _, err := c.Describe(t.Context(), "20261224-165547F"); reasonOf(err) != ReasonUnreadable || !slices.Contains(got, "--set=20261224-165547F") {
		t.Errorf("%v %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := catalog(nil).Look(ctx); !errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}
