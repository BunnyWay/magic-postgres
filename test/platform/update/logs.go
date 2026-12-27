package update

import (
	"context"
	"encoding/json/v2"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

// logLimit is the most lines that one request asks for.
const logLimit = "100"

// needles are the only texts that a request looks for. The first one is the search
// word, and the second one is the text that a line must have.
var needles = [4][2]string{
	{"MP201", "[magic] INFO MP201:"},
	{"MP215", "[magic] INFO MP215:"},
	{"properly", "was not properly shut down"},
	{"MP208", "[magic] REFUSED MP208:"},
}

// Event is one of the needles in the log, without its text. The platform gives the time
// and the pod.
type Event struct {
	At  time.Time `json:"at"`
	Pod string    `json:"pod"`
	// Late is the time until the platform had the line.
	Late float64 `json:"late_seconds"`
	What string  `json:"what"`
}

// events knows only the form of a real answer. In each other form, it finds nothing.
func events(answer []byte, needle [2]string) (list []Event) {
	var page struct {
		Items []struct {
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				Log  string    `json:"log"`
				Time time.Time `json:"time"`
			} `json:"message"`
			Labels struct {
				Pod string `json:"pod"`
			} `json:"labels"`
		} `json:"items"`
	}
	if json.Unmarshal(answer, &page) != nil {
		return nil
	}
	for _, x := range page.Items {
		if strings.Contains(x.Message.Log, needle[1]) && !x.Message.Time.IsZero() && platform.IsWord(x.Labels.Pod) {
			list = append(list, Event{x.Message.Time, x.Labels.Pod, x.Timestamp.Sub(x.Message.Time).Seconds(), needle[0]})
		}
	}
	return list
}

// timed gives each change the time from the start of its container to MP201.
func timed(changes []Change, list []Event) {
	for i := range changes {
		c := &changes[i]
		for _, e := range list {
			if s := e.At.Sub(time.Unix(c.After.Container, 0)).Seconds(); e.What == "MP201" && e.Pod == c.After.Pod && s >= 0 {
				c.Start = s
				break
			}
		}
	}
}

// LogCount has only numbers, because a log can have passwords. It never decides
// about pass or fail: a line can be late or missing.
type LogCount struct {
	After string `json:"after"`
	// State is "counted" only if the log has exactly the expected starts. Without
	// them, a zero means nothing.
	State    string `json:"state"`
	Expected int    `json:"expected_starts"`
	Starts   int    `json:"starts"`
	Stops    int    `json:"clean_stops"`
	Repairs  int    `json:"unclean_stops"`
	Refusals int    `json:"refused_starts"`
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
	return []string{"api", "GET", "/mc/apps/" + d.Book.App.ID + "/logs?search=" + word + "&limit=" + logLimit,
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
		var list []Event
		for i, into := range []*int{&c.Starts, &c.Stops, &c.Repairs, &c.Refusals} {
			args := d.logArgs(needles[i][0])
			reply, err := d.Call(ctx, base.EmptyDir, d.Time.Call, args, strings.Join(args, " "))
			if err != nil || reply.Code != 0 {
				c.State = "no answer"
				break
			}
			if *into, err = count(reply.Out, needles[i][1]); err != nil {
				c.State = "unknown form"
				break
			}
			list = append(list, events(reply.Out, needles[i])...)
		}
		if len(list) >= len(d.result.Events) { // A bad answer does not remove events.
			slices.SortFunc(list, func(a, b Event) int { return a.At.Compare(b.At) })
			d.result.Events = list
			timed(d.result.Changes, list)
		}
		if c.State == "unclear" && c.Starts == starts {
			c.State = "counted"
			break
		}
	}
	d.result.Logs = append(d.result.Logs, c)
}
