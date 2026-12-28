package base

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Console returns the command that starts a script in a container of an app, without the script.
func (s *Session[C]) Console(r *Resource, container string) []string {
	return []string{"apps", "console", "--id", r.ID, "--pod", r.Pod, "--container", container, "--profile", s.Book.Config.Account(), "--", "bash", "-c"}
}

// Inside runs a script in a container, and returns its output. ended is the proof of the marks that
// the script does not run any more. Without it, out is the output until there. The error never has
// the output.
func (s *Session[C]) Inside(ctx context.Context, r *Resource, container string, marks Marks, limit time.Duration, label, script string) (out string, ended bool, err error) {
	head := s.Console(r, container)
	reply, err := s.Call(ctx, EmptyDir, limit, append(head, marks.Frame(script)), strings.Join(head, " ")+" <"+label+">")
	if err != nil {
		return "", false, fmt.Errorf("%s: %w", label, err)
	}
	out, code, ended := marks.Read(reply)
	if !ended {
		return marks.Partial(reply), false, platform.Plain(label + ": the command did not end normally")
	}
	if code != "0" {
		return out, true, platform.Plain(label + ": the command failed with the code " + code)
	}
	return out, true, nil
}

// LogArgs returns the command that reads the log of an app. query is the part after the question mark.
func (s *Session[C]) LogArgs(r *Resource, query string) []string {
	return []string{"api", "GET", "/mc/apps/" + r.ID + "/logs?" + query, "--profile", s.Book.Config.Account(), "--output", "json"}
}

// ReadLog returns the answer of the platform. It can have secrets, and the tool decides what it means.
func (s *Session[C]) ReadLog(ctx context.Context, r *Resource, query string) ([]byte, error) {
	args := s.LogArgs(r, query)
	reply, err := s.Call(ctx, EmptyDir, s.Time.Call, args, strings.Join(args, " "))
	if err != nil {
		return nil, err
	}
	if reply.Code != 0 {
		return nil, platform.Plain(fmt.Sprintf("the CLI ended with the code %d", reply.Code))
	}
	return reply.Out, nil
}
