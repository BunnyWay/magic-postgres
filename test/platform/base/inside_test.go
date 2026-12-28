package base

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// answers gives one reply to each command, and keeps the last one with its folder and its limit.
type answers struct {
	reply Reply
	err   error
	args  []string
	dir   string
	left  time.Duration
}

func (a *answers) run(ctx context.Context, dir string, args []string) (Reply, error) {
	end, _ := ctx.Deadline()
	a.args, a.dir, a.left = args, dir, time.Until(end)
	return a.reply, a.err
}

func TestInside(t *testing.T) {
	const begin = "login hunter2\r\n@tool begin\r\n"
	broken := errors.New("broken")
	for name, x := range map[string]struct {
		answers
		out   string
		ended bool
		want  string
	}{
		"good":             {answers{reply: Reply{Out: []byte(begin + "a=1\r\n@tool exit=0\r\n")}}, "a=1\n", true, ""},
		"failed":           {answers{reply: Reply{Out: []byte(begin + "a=1\r\n@tool exit=3\r\n"), Code: 3}}, "a=1\n", true, "look: the command failed with the code 3"},
		"no end":           {answers{reply: Reply{Out: []byte(begin + "a=1\r\nhunter")}}, "a=1\nhunter", false, "look: the command did not end normally"},
		"code of the CLI":  {answers{reply: Reply{Out: []byte(begin + "@tool exit=0\r\n"), Code: 1}}, "@tool exit=0\n", false, "look: the command did not end normally"},
		"no marks":         {answers{reply: Reply{Out: []byte("hunter2")}}, "", false, "look: the command did not end normally"},
		"nobody knows why": {answers{err: broken}, "", false, "look: broken"},
	} {
		s := session(t, x.run)
		var log []string
		s.Log = func(line string) { log = append(log, line) }
		out, ended, err := s.Inside(t.Context(), &Resource{ID: "SIM1", Pod: "pod-1"}, "db", "tool", time.Hour, "look", "echo a=1")
		if out != x.out || ended != x.ended || (err == nil) != (x.want == "") || err != nil && err.Error() != x.want || errors.Is(err, broken) != (x.err != nil) {
			t.Errorf("%s: %q %v %v", name, out, ended, err)
		}
		const head = "apps console --id SIM1 --pod pod-1 --container db --profile SIMULATED -- bash -c"
		if got := strings.Join(x.args, " "); got != head+" "+Marks("tool").Frame("echo a=1") || !strings.HasSuffix(x.dir, "/"+EmptyDir) || x.left < 59*time.Minute {
			t.Errorf("%s: %q in %s, limit %v", name, got, x.dir, x.left)
		}
		if !slices.Equal(log, []string{"bunny " + head + " <look>"}) {
			t.Errorf("%s: the log has %q", name, log)
		}
	}
}

func TestReadLog(t *testing.T) {
	broken := errors.New("broken")
	for name, x := range map[string]struct {
		answers
		want string
	}{
		"good":             {answers{reply: Reply{Out: []byte(`{"items":[]}`)}}, ""},
		"refused":          {answers{reply: Reply{Out: []byte("hunter2"), Code: 1}}, "the CLI ended with the code 1"},
		"nobody knows why": {answers{err: broken}, "broken"},
	} {
		s := session(t, x.run)
		out, err := s.ReadLog(t.Context(), &Resource{ID: "SIM1"}, "search=MP201&limit=100")
		if (err == nil) != (x.want == "") || err != nil && (err.Error() != x.want || out != nil) || err == nil && string(out) != string(x.reply.Out) {
			t.Errorf("%s: %q %v", name, out, err)
		}
		if got := strings.Join(x.args, " "); got != "api GET /mc/apps/SIM1/logs?search=MP201&limit=100 --profile SIMULATED --output json" || !strings.HasSuffix(x.dir, "/"+EmptyDir) {
			t.Errorf("%s: %q in %s", name, got, x.dir)
		}
	}
}
