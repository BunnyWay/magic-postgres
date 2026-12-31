package replica

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/applog"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/load"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/outage"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

type result struct {
	Text     string     `json:"text_sha256,omitzero"`
	Result   string     `json:"result"`
	Class    string     `json:"class"`
	Case     string     `json:"case"`
	Image    string     `json:"image"`
	Region   base.Place `json:"region"`
	Replica  base.Place `json:"replica_region"`
	Other    base.Place `json:"other_region,omitzero"`
	Zone     base.Place `json:"zone_region"`
	Bytes    int64      `json:"database_bytes"`
	Seconds  float64    `json:"first_query_s,omitzero"`
	Backup   bool       `json:"backup_while_streaming"`
	Refusals int        `json:"refusals"`
	Cleanup  string     `json:"cleanup"`

	// Only the case faults has these fields. Fresh is the region of the new copy.
	Fresh   base.Place  `json:"new_copy_region,omitzero"`
	NewCopy bool        `json:"new_copy,omitzero"`
	Used    float64     `json:"primary_used_percent,omitzero"`
	Steps   []base.Step `json:"steps,omitempty"`
	Failed  *base.Step  `json:"failed_step,omitzero"`
}

func (a *app) codes(ctx context.Context, code string) (int, error) {
	out, err := a.ReadLog(ctx, a.Book.App, search(code))
	if err != nil {
		return 0, err
	}
	counts, err := applog.Codes(out, code)
	return counts[code], err
}

func (a *app) waitCode(ctx context.Context, code string, before int) error {
	return a.Until(ctx, a.Time.Ready, code, func() (bool, error) {
		n, err := a.codes(ctx, code)
		return n > before, err
	})
}

var (
	running   = regexp.MustCompile(`(?m)^Database +running$`)
	connected = regexp.MustCompile(`(?m)^Replica +connected$`)
	role      = regexp.MustCompile(`(?m)^Role +read-only replica$`)
	senderID  = regexp.MustCompile(`^[0-9]+[|][0-9]+[.][0-9]+$`)
	uuid      = regexp.MustCompile(`^[a-f0-9-]{36}$`)
)

func (a *app) database() load.Database {
	return load.Database{Long: a.inside, Time: a.Time, Log: a.Log, Database: outage.Database{
		Until: func(ctx context.Context, what string, look func() (bool, error)) error {
			return a.Until(ctx, a.Time.Ready, what, look)
		},
		Text: func(ctx context.Context, label, script string) (string, error) {
			if script == outage.StatusScript {
				return a.operator(ctx, status)
			}
			if script == outage.BackupScript {
				return a.operator(ctx, backup)
			}
			return a.inside(ctx, a.Time.Call, label, script)
		},
		Values: func(ctx context.Context, label, script string) (map[string]string, error) {
			out, err := a.inside(ctx, a.Time.Call, label, script)
			got := map[string]string{}
			for line := range strings.Lines(out) {
				name, value, ok := strings.Cut(strings.TrimSpace(line), "=")
				if !ok || value == "" {
					err = errors.Join(err, platform.Plain(label+": the answer does not have the known form"))
				}
				got[name] = value
			}
			return got, err
		},
	}}
}

const sql = `psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres -c "`
const streaming = sql + `select r.pid, extract(epoch from r.backend_start) from pg_stat_replication r join pg_replication_slots s on r.pid=s.active_pid join pg_stat_ssl t on t.pid=r.pid where s.slot_name='magic_postgres_replica' and r.state='streaming' and t.ssl"`

// Keep the sender identity. A new connection after a backup cannot prove continuous streaming.
func (a *app) stream(ctx context.Context) (string, error) {
	var sender string
	err := a.database().Status(ctx, "a connected replica with TLS", func(out string) (bool, error) {
		if !connected.MatchString(out) {
			return false, nil
		}
		got, err := a.inside(ctx, a.Time.Call, "streaming", streaming)
		sender = strings.TrimSpace(got)
		return senderID.MatchString(sender), err
	})
	return sender, err
}

func (a *app) backup(ctx context.Context, sender string) error {
	before, err := a.codes(ctx, "MP308")
	if err != nil {
		return err
	}
	if _, err := a.database().Backup(ctx); err != nil {
		return err
	}
	if err := a.waitCode(ctx, "MP308", before); err != nil {
		return err
	}
	after, err := a.stream(ctx)
	if err == nil && after != sender {
		return base.Stop("the replication connection changed during the backup")
	}
	return err
}

// Make a separate reader. Only the result of the query contains its random password.
const readerDB = "postgres"
const grant = `psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d ` + readerDB + ` <<'SQL'
select gen_random_uuid() as secret \gset
create role reader login password :'secret';
grant usage on schema magic_scale to reader;
grant select on magic_scale.orders to reader;
select :'secret';
SQL
`

func (p *app) prepare(ctx context.Context, s *result) (*load.Load, error) {
	db := p.database()
	if err := db.Status(ctx, "primary", func(out string) (bool, error) {
		return running.MatchString(out) && strings.Contains(out, "Replica lag"), nil
	}); err != nil {
		return nil, err
	}
	l := load.New(p.Book.Run, db, nil, filepath.Join(p.Dir, load.OrdersFile))
	if err := l.Tables(ctx, scale.Layout{Version: scale.LayoutVersion, Seed: p.Book.Run, Chunks: 1}); err != nil {
		return nil, err
	}
	out, err := p.inside(ctx, p.Time.Call, "database size", sql+`select pg_database_size(current_database())"`)
	if err != nil {
		return nil, err
	}
	s.Bytes, err = strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || s.Bytes <= 0 || s.Bytes >= 100_000_000 {
		return nil, base.Stop("the test needs a database below 100 MB")
	}
	return l, nil
}

func (p *app) reader(ctx context.Context) (string, error) {
	if p.readerPassword != "" {
		return p.readerPassword, nil
	}
	out, err := p.inside(ctx, p.Time.Call, "reader", grant)
	key := strings.TrimSpace(out)
	if err != nil || !uuid.MatchString(key) {
		return "", base.Stop("cannot create the reader")
	}
	p.Hide(key)
	p.readerPassword = key
	return key, nil
}

func (a *app) admit(ctx context.Context, p *app) error {
	if err := a.waitCode(ctx, "MP513", 0); err != nil {
		return err
	}
	out, err := a.operator(ctx, address)
	if err != nil {
		return err
	}
	ip := source(out)
	if ip == "" {
		return base.Stop("PostgreSQL does not name one refused replica address")
	}
	p.allowed = blocked + "," + ip
	return p.change(ctx, allow)
}

const batch = 5

// order writes one batch on the primary.
func order(ctx context.Context, l *load.Load) error {
	if n, err := l.Orders(ctx, batch); err != nil || n != batch {
		return base.Stop("the primary did not confirm each order")
	}
	return nil
}

// follow starts a replica and waits until a reader finds each order there. It returns the sender.
func (d driver) follow(ctx context.Context, p, r *app, l *load.Load, secret string, s *result) (string, error) {
	if err := r.startReplica(ctx, p, secret); err != nil {
		return "", err
	}
	if s.Case == "address" {
		if err := r.admit(ctx, p); err != nil {
			return "", err
		}
	}
	for _, code := range []string{"MP515", "MP517", "MP520"} {
		if err := r.waitCode(ctx, code, 0); err != nil {
			return "", err
		}
	}
	if err := r.database().Status(ctx, "replica role", func(out string) (bool, error) { return role.MatchString(out), nil }); err != nil {
		return "", err
	}
	sender, err := p.stream(ctx)
	if err != nil {
		return "", err
	}
	key, err := p.reader(ctx)
	if err != nil {
		return "", err
	}
	cert, err := r.certificate(ctx)
	if err != nil {
		return "", err
	}
	if err := r.endpoint(ctx); err != nil {
		return "", err
	}
	if err := order(ctx, l); err != nil {
		return "", err
	}
	last, err := l.Last()
	if err != nil {
		return "", err
	}
	// Every number from one through last must exist. The primary key excludes duplicates.
	query := fmt.Sprintf("select pg_is_in_recovery(), ssl, (select count(*) from magic_scale.orders where n between 1 and %d) from pg_stat_ssl where pid=pg_backend_pid()", last)
	return sender, r.Until(ctx, r.Time.Ready, "orders on the replica over TLS", func() (bool, error) {
		answer, err := d.external(ctx, r.host, key, query, cert)
		if err != nil {
			return false, err
		}
		if !strings.HasPrefix(answer, "t|t|") {
			return false, base.Stop("the reader cannot prove standby mode and TLS")
		}
		if s.Case == "setup" && s.Seconds == 0 {
			s.Seconds = d.elapsed(r.Book.App.Began).Seconds()
			if s.Seconds > 300 {
				return false, base.Stop("the first query takes more than 300 seconds")
			}
		}
		return answer == fmt.Sprintf("t|t|%d", last), nil
	})
}

func (d driver) check(ctx context.Context, p, r *app, l *load.Load, secret string, s *result) error {
	sender, err := d.follow(ctx, p, r, l, secret, s)
	if err != nil {
		return err
	}
	pod := r.Book.App.Pod
	if s.Case == "setup" {
		if err := p.backup(ctx, sender); err != nil {
			return err
		}
		s.Backup = true
	} else {
		ip, err := d.external(ctx, p.host, secret, "IDENTIFY_SYSTEM", "")
		if err != nil {
			return err
		}
		if strings.HasSuffix(p.allowed, ","+ip) {
			return base.Stop("the two computers have the same address")
		}
		s.Refusals++
	}
	if err := r.observe(ctx, ""); err != nil {
		return err
	}
	if pod != r.Book.App.Pod {
		return base.Stop("the replica starts again during the test")
	}
	return nil
}

// copy does a test with a new replica app, and always removes the app.
func (d driver) copy(ctx context.Context, root string, c Config, s *result, test func(context.Context, *app) error) error {
	c.Primary = false
	r, err := d.reserve(root, c)
	if err != nil {
		return err
	}
	return r.Frame(ctx, d.timing.Work, "copy.json", func(ctx context.Context) error { return test(ctx, r) }, func(end base.End) any {
		if end.Cleanup != "complete" {
			s.Cleanup = end.Cleanup
		}
		return end
	})
}

func (d driver) run(ctx context.Context, root, name string, c Config, other base.Place) (s result, err error) {
	if name != "setup" && name != "address" && name != "faults" {
		return s, platform.Plain("select setup, address or faults")
	}
	places := []base.Place{c.Region}
	if name == "address" {
		if _, err := other.New(); err != nil || other == c.Region {
			return s, platform.Plain("address needs two different regions")
		}
		places = append(places, other)
	}
	var sum string
	if name != "faults" {
		if sum, err = checkGuide(c.Repo); err != nil {
			return s, err
		}
	}
	c.Primary = true
	p, err := d.reserve(root, c)
	if err != nil {
		return s, err
	}
	s = result{Text: sum, Case: name, Class: d.class, Image: c.Image, Region: c.Region, Zone: p.Book.Zone.Region, Cleanup: "complete"}
	err = p.Frame(ctx, d.timing.Work, "replica.json", func(ctx context.Context) error {
		if err := p.Version(ctx); err != nil {
			return err
		}
		secret := base.RandomHex(24)
		if err := p.startPrimary(ctx, secret, name == "address"); err != nil {
			return err
		}
		l, err := p.prepare(ctx, &s)
		if err != nil {
			return err
		}
		for i, place := range places {
			if i > 0 {
				p.allowed = blocked
				if err := p.change(ctx, allow); err != nil {
					return err
				}
			}
			c.Region = place
			if err := d.copy(ctx, root, c, &s, func(ctx context.Context, r *app) error {
				if name == "faults" {
					return d.faults(ctx, root, p, r, l, secret, &s)
				}
				return d.check(ctx, p, r, l, secret, &s)
			}); err != nil {
				return err
			}
			if i == 0 {
				s.Replica = place
			} else {
				s.Other = place
			}
		}
		return nil
	}, func(end base.End) any {
		s.Result, s.Steps, s.Failed = end.Result, p.Passed, p.Failed
		if end.Cleanup != "complete" {
			s.Cleanup = end.Cleanup
		}
		return s
	})
	if err != nil {
		s.Result = "fail"
	}
	return s, err
}

// Execute starts one case or continues the cleanup of an interrupted command.
func Execute(ctx context.Context, cli base.Process, root, name string, c Config, other base.Place, allowance float64) error {
	d := driver{cli: cli, class: base.ClassPlatform, timing: base.Normal, log: func(s string) { fmt.Println(s) }, client: psql, elapsed: time.Since}
	if name == "cleanup" {
		return d.cleanup(ctx, root)
	}
	const maxAllowance = 5
	if !(allowance > 0 && allowance <= maxAllowance) {
		return platform.Plain(fmt.Sprintf("the run needs an allowance above zero and at most %d USD", maxAllowance))
	}
	d.timing.Work = 45 * time.Minute
	_, err := d.run(ctx, root, name, c, other)
	return err
}
