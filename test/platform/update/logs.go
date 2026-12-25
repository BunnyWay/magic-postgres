package update

import (
	"context"
	"encoding/json/v2"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// logLimit is the most lines that one request asks for.
const logLimit = "100"

// needles are the only texts that a request looks for. The first one is the search
// word, and the second one is the text that a line must have.
var needles = [3][2]string{
	{"MP201", "[magic] INFO MP201:"},
	{"MP215", "[magic] INFO MP215:"},
	{"properly", "was not properly shut down"},
}

// LogCount has only numbers, because a log can have passwords. It never decides
// about pass or fail: nobody recorded the form of the answer.
type LogCount struct {
	After string `json:"after"`
	// State is "counted" only if the log has exactly the expected starts. Without
	// them, a zero means nothing.
	State    string `json:"state"`
	Expected int    `json:"expected_starts"`
	Starts   int    `json:"starts"`
	Stops    int    `json:"clean_stops"`
	Repairs  int    `json:"unclean_stops"`
}

// count returns how many lines in an answer have the text. It looks at all texts in
// the JSON, but keeps nothing of them.
func count(answer []byte, text string) (int, error) {
	unknown := platform.Plain("the log does not have the known form")
	var v any
	if json.Unmarshal(answer, &v) != nil {
		return 0, unknown
	}
	switch v.(type) {
	case []any, map[string]any:
		return lines(v, text), nil
	}
	return 0, unknown // For example null.
}

func lines(v any, text string) (n int) {
	switch v := v.(type) {
	case string:
		for line := range strings.Lines(v) {
			if strings.Contains(line, text) {
				n++
			}
		}
	case []any:
		for _, x := range v {
			n += lines(x, text)
		}
	case map[string]any:
		for _, x := range v {
			n += lines(x, text)
		}
	}
	return n
}

func (d *Driver) logArgs(word string) []string {
	return []string{"api", "GET", "/mc/apps/" + d.book.App.ID + "/logs?search=" + word + "&limit=" + logLimit,
		"--profile", d.spec.Profile, "--output", "json"}
}

// logs counts in the log of exactly this app. A log can be late, so it looks more
// than one time.
func (d *Driver) logs(ctx context.Context, after string, starts int) {
	c := LogCount{After: after, Expected: starts}
	for look := range max(d.Time.Looks, 1) {
		if look > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(d.Time.Poll):
			}
		}
		c.State = "unclear"
		for i, into := range []*int{&c.Starts, &c.Stops, &c.Repairs} {
			args := d.logArgs(needles[i][0])
			reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
			if err != nil || reply.Code != 0 {
				c.State = "no answer"
				break
			}
			if *into, err = count(reply.Out, needles[i][1]); err != nil {
				c.State = "unknown form"
				break
			}
		}
		if c.State == "unclear" && c.Starts == starts {
			c.State = "counted"
			break
		}
	}
	d.result.Logs = append(d.result.Logs, c)
}
