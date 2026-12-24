// Package check is the standard check. It runs at the end of every test case
// against a real database, and uses only what a customer can see.
package check

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/writer"
)

// Part is one of the eight parts of the check.
type Part string

const (
	Rows       Part = "confirmed rows"
	Internals  Part = "tables and indexes"
	Login      Part = "login"
	Extensions Part = "extensions"
	Upload     Part = "upload"
	Restored   Part = "restore"
	Owner      Part = "one owner"
	Alerts     Part = "alerts"
)

// Target is the database to check, and the ways to look at it. A part without
// its field is a problem, unless Without gives a reason. So no part is
// forgotten.
type Target struct {
	// Admin is the connection text of the administrator.
	Admin string
	// Writer wrote during the case. The check stops it.
	Writer *writer.Writer
	// Logins are the connection texts that the customer uses, by name: for
	// example "inside" and "outside".
	Logins map[string]string
	// Uploaded tells if a change file is in S3.
	Uploaded func(file string) bool
	// Restore restores the newest backup into a new, empty volume. It returns
	// the connection text of the administrator of the copy.
	Restore func() (string, error)
	// Owners counts the instances that act as the owner.
	Owners func() (int, error)
	// Webhook received the alerts of the case.
	Webhook *Webhook
	// Expected lists the alerts that the case must cause.
	Expected []string

	// Without names the parts that this target cannot have, with the reason.
	Without map[Part]string

	// uploadLimit replaces the 1 minute in the tests of this package.
	uploadLimit time.Duration
}

// Problem is one broken promise.
type Problem struct {
	Part Part
	Text string
}

func (p Problem) String() string { return string(p.Part) + ": " + p.Text }

// Check fails the test for each problem.
func Check(t *testing.T, target Target) {
	t.Helper()
	for part, reason := range target.Without {
		t.Logf("standard check without %q: %s", part, reason)
	}
	for _, p := range Run(t.Context(), target) {
		t.Errorf("standard check, %s", p)
	}
}

// Run does all parts and returns all problems.
func Run(ctx context.Context, t Target) (problems []Problem) {
	if t.Writer != nil {
		t.Writer.Stop()
	}
	for _, part := range []struct {
		name  Part
		ready bool
		run   func(context.Context) ([]string, error)
	}{
		{Login, len(t.Logins) > 0, t.login},
		{Rows, t.Writer != nil, t.rows},
		{Internals, true, func(ctx context.Context) ([]string, error) { return internals(ctx, t.Admin) }},
		{Extensions, true, func(ctx context.Context) ([]string, error) { return askExtensions(ctx, t.Admin) }},
		// The restore is after the upload, so that S3 has everything.
		{Upload, t.Uploaded != nil, t.upload},
		{Restored, t.Restore != nil, t.restored},
		{Owner, t.Owners != nil, t.owner},
		{Alerts, t.Webhook != nil, t.alerts},
	} {
		_, without := t.Without[part.name]
		var found []string
		var err error
		switch {
		case without && part.ready && part.name != Internals && part.name != Extensions:
			found = []string{"the target has this part, but Without excludes it"}
		case without:
		case !part.ready:
			found = []string{"not checked: the target does not have it, and gives no reason"}
		default:
			found, err = part.run(ctx)
		}
		if err != nil {
			found = append(found, err.Error())
		}
		for _, text := range found {
			problems = append(problems, Problem{part.name, text})
		}
	}
	return problems
}

func (t Target) login(ctx context.Context) (problems []string, _ error) {
	for name, dsn := range t.Logins {
		if _, err := ask(ctx, dsn, "select 'ok'"); err != nil {
			problems = append(problems, name+": "+err.Error())
		}
	}
	return problems, nil
}

func (t Target) rows(ctx context.Context) ([]string, error) {
	c, err := connect(ctx, t.Admin)
	if err != nil {
		return nil, err
	}
	defer c.Close(ctx)
	return t.Writer.Verify(ctx, c)
}

// upload adds a row and waits until its change file is in S3.
func (t Target) upload(ctx context.Context) ([]string, error) {
	limit := t.uploadLimit
	if limit == 0 {
		limit = writer.MaxLoss
	}
	c, err := connect(ctx, t.Admin)
	if err != nil {
		return nil, err
	}
	defer c.Close(ctx)
	start := time.Now()
	if _, err := c.Exec(ctx, "create table if not exists magic_check (at timestamptz)"); err != nil {
		return nil, err
	}
	if _, err := c.Exec(ctx, "insert into magic_check values (clock_timestamp())"); err != nil {
		return nil, err
	}
	// The row ends before this position, so "- 1" is in the file of the row.
	var file string
	if err := c.QueryRow(ctx, "select pg_walfile_name(pg_current_wal_insert_lsn() - 1)").Scan(&file); err != nil {
		return nil, err
	}
	for !t.Uploaded(file) {
		if time.Since(start) > limit {
			return []string{fmt.Sprintf("a new row is not in S3 after %v", limit)}, nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return nil, nil
}

func (t Target) restored(ctx context.Context) ([]string, error) {
	live, err := takeFingerprint(ctx, t.Admin)
	if err != nil {
		return nil, err
	}
	dsn, err := t.Restore()
	if err != nil {
		return nil, err
	}
	copied, err := takeFingerprint(ctx, dsn)
	if err != nil {
		return nil, err
	}
	problems := live.compare(copied)
	for _, part := range []func(context.Context, string) ([]string, error){internals, askExtensions} {
		found, err := part(ctx, dsn)
		if err != nil {
			return problems, err
		}
		problems = append(problems, found...)
	}
	return problems, nil
}

func (t Target) owner(context.Context) ([]string, error) {
	n, err := t.Owners()
	if err == nil && n != 1 {
		return []string{fmt.Sprintf("%d instances are the owner", n)}, nil
	}
	return nil, err
}

func (t Target) alerts(context.Context) ([]string, error) {
	return t.Webhook.compare(t.Expected), nil
}

func connect(ctx context.Context, dsn string) (*pgx.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pgx.Connect(ctx, dsn)
}

// connectTo connects to a different database of the same server.
func connectTo(ctx context.Context, dsn, database string) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	config.Database = database
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return pgx.ConnectConfig(ctx, config)
}

func ask(ctx context.Context, dsn, sql string) (answer string, err error) {
	c, err := connect(ctx, dsn)
	if err != nil {
		return "", err
	}
	defer c.Close(ctx)
	return answer, c.QueryRow(ctx, sql).Scan(&answer)
}

// eachDatabase runs a function for each database that accepts connections.
func eachDatabase(ctx context.Context, dsn string, do func(name string, c *pgx.Conn) error) error {
	c, err := connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer c.Close(ctx)
	names, err := column(ctx, c, "select datname from pg_database where datallowconn order by datname")
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := func() error {
			c, err := connectTo(ctx, dsn, name)
			if err != nil {
				return err
			}
			defer c.Close(ctx)
			return do(name, c)
		}(); err != nil {
			return fmt.Errorf("database %s: %w", name, err)
		}
	}
	return nil
}

func column(ctx context.Context, c interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, sql string) ([]string, error) {
	rows, err := c.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
