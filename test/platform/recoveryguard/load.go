package recoveryguard

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/load"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/outage"
)

// The group "load" restarts the source during writes, and restores all rows on a new
// volume. The writer and the comparison are the shared check load.

const (
	// restartOrders need 90 seconds, because the platform stops the container up to 23
	// seconds after the command.
	restartOrders = 4500
	// These searches find the lines of serverLine.
	wordStarts = "starting PostgreSQL"
	wordAsked  = "shutdown request"
	wordEnded  = "database system"
	wordCut    = "terminating connection"
)

const isShutDown = "database system is shut down"

var serverLine = regexp.MustCompile(`(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) UTC \[(\d+)\] LOG: +(?:(starting PostgreSQL) |received fast (shutdown request)|(` + isShutDown + `))|` +
	`(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+) UTC \[(\d+)\] FATAL: +(terminating connection) due to administrator command`)

// event is a start or a stop of a Postgres server in the log, or a session that Postgres ended.
type event struct {
	at        time.Time
	pid, word string
}

// loadMarks are around each script of the load. The test account knows these scripts by this word.
const loadMarks = base.Marks("reliability")

// orders gives the container of an app to the shared check of the load.
func (r *Restore) orders(u *unit) load.Database {
	long := func(ctx context.Context, limit time.Duration, label, script string) (string, error) {
		return r.long(ctx, u, limit, loadMarks, label, script)
	}
	text := func(ctx context.Context, label, script string) (string, error) {
		out, err := long(ctx, u.Time.Call, label, script)
		if err != nil {
			return "", err
		}
		return out, nil
	}
	return load.Database{Time: u.Time, Log: u.Log, Long: long, Database: outage.Database{Text: text,
		Values: func(ctx context.Context, label, script string) (map[string]string, error) {
			out, err := text(ctx, label, script)
			if err != nil {
				return nil, err
			}
			return r.values(label, out)
		},
		Until: func(ctx context.Context, what string, look func() (bool, error)) error {
			return u.Until(ctx, u.Time.Ready, what, look)
		}}}
}

func (r *Restore) newLoad() *load.Load {
	u := r.source
	r.app.Store(new(*u.Book.App))
	u.found = func(app base.Resource) { r.app.Store(&app) }
	return load.New(u.Book.Run, r.orders(u), func(ctx context.Context, label, script string) (map[string]string, error) {
		book := *u.Book
		book.App = r.app.Load()
		return r.orders(r.open(u.dir, &book)).Values(ctx, label, script)
	}, filepath.Join(u.dir, load.OrdersFile))
}

// restartUnderLoad restarts the source during one batch of orders. The number of its orders
// proves that the restart cut the batch. The writer sends them one after the other. So each
// order that a look saw is still there only if the numbers have no gap, and do not go back.
func (r *Restore) restartUnderLoad(ctx context.Context, work *load.Load) (map[string]string, error) {
	last, err := work.Last()
	if err != nil {
		return nil, err
	}
	server, err := r.facts(ctx, r.source, 3*rowsEach)
	if err != nil {
		return nil, err
	}
	started, err := strconv.ParseInt(server["started"], 10, 64)
	if err != nil {
		return nil, platform.Plain("the start time of the database is not known")
	}
	var facts map[string]string
	var seen int64
	var process string
	archive, err := work.Watch(ctx, func() error {
		writing, end := context.WithCancel(ctx)
		defer end()
		var broken error
		var writer sync.WaitGroup
		writer.Go(func() { _, broken = work.Orders(writing, restartOrders) })
		err := r.source.until(ctx, r.Time.Ready, "first order of the batch", func() error {
			n, newest, err := work.Count(ctx, last)
			if seen = newest; err == nil && n == 0 {
				err = platform.Plain("the batch has no order yet")
			}
			if err != nil {
				return err
			}
			if process, err = work.Writer(ctx); err == nil && process == "none" {
				err = stop("the restart was not during the writes: the writer ended first, so this case is not proven")
			}
			return err
		})
		if err == nil {
			facts, err = r.normalStart(ctx, r.source, 3*rowsEach, "on", r.restartArgs(r.source), "")
		}
		if err != nil {
			end()
		}
		writer.Wait()
		return errors.Join(err, broken)
	})
	if err != nil {
		return nil, err
	}
	maps.Copy(facts, archive)
	n, newest, err := work.Count(ctx, last)
	if err != nil {
		return nil, err
	}
	if newest < seen || int64(n) != newest-last {
		return nil, stop(fmt.Sprintf("ROWS ARE LOST: after the restart, the batch has %d orders up to the number %d. It began after %d, and %d was there before", n, newest, last, seen))
	}
	if n >= restartOrders {
		return nil, stop("the restart was not during the writes, so this case is not proven")
	}
	facts["orders_before_the_stop"] = strconv.Itoa(n)
	return facts, r.source.until(ctx, r.Time.Ready, "clean stop in the log", func() error {
		list, err := r.events(ctx, r.source)
		if err != nil {
			return err
		}
		took, err := cleanStop(list, time.UnixMicro(started), process)
		if err == nil {
			facts["stop_seconds"] = seconds(took)
		}
		return err
	})
}

// events returns the starts and stops of all Postgres servers in the log of the app, and the
// sessions that they ended.
func (r *Restore) events(ctx context.Context, u *unit) ([]event, error) {
	found := map[event]bool{}
	for _, word := range []string{wordStarts, wordAsked, wordEnded, wordCut} {
		answer, err := r.logs(ctx, u, word)
		if err != nil {
			return nil, err
		}
		err = applog.Texts(answer, func(s string) {
			for _, m := range serverLine.FindAllStringSubmatch(s, -1) {
				if at, err := time.Parse("2006-01-02 15:04:05.999999", m[1]+m[6]); err == nil {
					found[event{at, m[2] + m[7], m[3] + m[4] + m[5] + m[8]}] = true
				}
			}
		})
		if err != nil {
			return nil, err
		}
	}
	return slices.SortedFunc(maps.Keys(found), func(a, b event) int { return a.at.Compare(b.at) }), nil
}

// cleanStop returns how long the stop of the server with this start time took. Each start of
// the image also stops a private server. So the request and the end must have the process of
// the server, and must come before the next start. Postgres must also end the session of the
// writer between them. This line is missing if the writer ended before, for any reason.
func cleanStop(list []event, started time.Time, writer string) (time.Duration, error) {
	var servers, cuts []event
	for _, e := range list {
		if e.word == wordCut {
			cuts = append(cuts, e)
		} else {
			servers = append(servers, e)
		}
	}
	next := slices.IndexFunc(servers, func(e event) bool { return e.at.After(started) })
	if next < 1 || servers[next-1].word != wordStarts {
		return 0, platform.Plain("the log does not show the start and the stop of the server yet")
	}
	pid, later := servers[next-1].pid, servers[next:]
	if len(later) < 3 || later[0].word != wordAsked || later[0].pid != pid || later[1].word != isShutDown || later[1].pid != pid || later[2].word != wordStarts {
		return 0, platform.Plain("the log does not show a complete stop of the server that had the writes")
	}
	asked, ended := later[0].at, later[1].at
	if !slices.ContainsFunc(cuts, func(e event) bool { return e.pid == writer && !e.at.Before(asked) && !e.at.After(ended) }) {
		return 0, platform.Plain("the log does not show that this stop ended the writer. Without this line, the writer ended first")
	}
	return ended.Sub(asked), nil
}
