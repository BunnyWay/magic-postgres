package supervisor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/collation"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const (
	// orderTime is the longest time to read the evidence from all databases. It
	// does not include the repair after a crash.
	orderTime = 10 * time.Minute
	// shownReasons is the number of reasons in one message.
	shownReasons = 10
)

// administrators finds a user for the check, if the one in the settings is not
// an administrator.
const administrators = "select rolname::text as answer from pg_catalog.pg_roles where rolsuper and rolcanlogin order by oid limit 1"

// order refuses a database whose text indexes can have the wrong order. It uses
// a private Postgres, and stops it again. So no client, no scheduled job, and
// no replication can use such an index. Nothing goes to S3 before it.
//
// It never repairs, and it never changes a recorded version.
func (s *supervisor) order(ctx context.Context) error {
	private, err := s.server.Private()
	if err != nil {
		return because(message.StartFailed, err)
	}
	defer private.Discard()
	databases, err := s.evidence(ctx, private)
	var p *problem
	switch {
	case errors.Is(err, errStandbyLost):
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &p):
		return err
	case err != nil:
		return because(message.SortOrderUnproven, err)
	}
	d := collation.Decide(databases)
	if d.Verdict != collation.Open {
		return &problem{message.SortOrderUnproven, unproven(d)}
	}
	if len(d.Pending) > 0 {
		s.say(message.SortOrderUnused, unused(d.Pending)...)
	}
	return nil
}

// evidence reads all databases of the volume.
func (s *supervisor) evidence(ctx context.Context, private *server.Server) (databases []collation.Database, err error) {
	inspect := func(admin string) (is bool, err error) {
		err = s.during(ctx, private, func(r *server.Running) error {
			if is, err = r.Administrator(ctx, admin); err != nil || !is {
				return err
			}
			config, err := r.Config(admin)
			if err != nil {
				return err
			}
			limited, cancel := context.WithTimeout(ctx, orderTime)
			defer cancel()
			databases, err = collation.Inspect(limited, config)
			return err
		})
		return is, err
	}
	is, err := inspect(s.values.Get(settings.User))
	if err != nil {
		return nil, err
	}
	if !is && s.replica {
		// The single-user mode writes, so a replica never uses it.
		return nil, &problem{message.ReplicaUser, []string{"The user is " + s.values.Get(settings.User) + "."}}
	}
	if !is {
		admin, err := private.Alone(ctx, s.data, "template1", administrators)
		if err != nil {
			return nil, fmt.Errorf("there is no administrator who can log in: %w", err)
		}
		if is, err = inspect(admin); err != nil {
			return nil, err
		} else if !is {
			return nil, errors.New("there is no administrator who can log in")
		}
		s.admin = admin
	}
	for i := range databases {
		d := &databases[i]
		if !d.Closed || d.Pristine {
			continue
		}
		if s.replica {
			d.Problem = "a replica cannot look into a database that accepts no connections"
			continue
		}
		limited, cancel := context.WithTimeout(ctx, orderTime)
		answer, err := private.Alone(limited, s.data, d.Name, collation.Alone()...)
		cancel()
		if err != nil {
			d.Problem = err.Error()
			continue
		}
		d.Read(answer)
	}
	return databases, nil
}

// during runs a function while the private Postgres runs.
func (s *supervisor) during(ctx context.Context, private *server.Server, f func(*server.Running) error) error {
	log := &quiet{log: os.Stderr}
	defer log.Close()
	r, err := private.Start(s.data, log)
	if err != nil {
		return because(message.StartFailed, err)
	}
	err = f(r)
	clean := r.Stop()
	if r.StandbyLost() {
		return errStandbyLost
	}
	if !clean && ctx.Err() == nil {
		return errors.Join(errStoppedAlone, err)
	}
	return err
}

// unproven are the reasons of a refusal.
func unproven(d collation.Decision) []string {
	var all []string
	for _, a := range d.Affected {
		what := "the default sort order"
		if a.Name != "" {
			what = "the sort order " + a.Name
		}
		line := "Database " + a.Database + ": " + what
		switch a.State {
		case collation.Changed:
			line += " has version " + a.Recorded + ", and this system has " + a.Actual + "."
		case collation.Untracked:
			line += " takes its capital letters from the system, and nothing proves that this is the same system."
		default:
			line += " has no recorded version."
		}
		if n := len(a.Objects); n > 0 {
			line += fmt.Sprintf(" Indexes and tables that use it: %d, for example %s.", n, a.Objects[0].Name)
		}
		all = append(all, line)
	}
	for _, u := range d.Unproven {
		name := "All databases"
		if u.Database != "" {
			name = "Database " + u.Database
		}
		all = append(all, name+": no evidence, because "+u.Reason+".")
	}
	if more := len(all) - shownReasons; more > 0 {
		all = append(all[:shownReasons], fmt.Sprintf("There are %d more reasons.", more))
	}
	return all
}

// unused counts the unused sort orders of each database.
func unused(pending []collation.Source) []string {
	var names []string
	count, example := map[string]int{}, map[string]string{}
	for _, p := range pending {
		if count[p.Database]++; count[p.Database] == 1 {
			names, example[p.Database] = append(names, p.Database), p.Name
		}
	}
	for i, name := range names {
		names[i] = fmt.Sprintf("Database %s: %d sort orders, for example %s.", name, count[name], example[name])
	}
	return names
}
