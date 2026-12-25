// Package start decides what to do with the volume at each start. It is the
// only part that writes to an empty volume.
package start

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/server"
)

// New describes a new database.
type New struct {
	User, Password, Database string
	// Options are more options for initdb.
	Options []string
}

// CreateDatabase makes a new database. It works in a second folder, and the last step
// gives the folder its name. So a creation that stops in the middle leaves no
// database, and the next start begins again. "ready" runs before that step.
func CreateDatabase(ctx context.Context, s *server.Server, data string, n New, ready func()) error {
	temporary := data + creating
	if err := os.RemoveAll(temporary); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(data), 0o755); err != nil {
		return err
	}
	if err := os.Mkdir(temporary, 0o700); err != nil {
		return err
	}
	if err := s.Own(temporary); err != nil {
		return err
	}
	if err := s.Init(ctx, temporary, n.User, n.Options...); err != nil {
		return err
	}
	if err := fill(ctx, s, temporary, n); err != nil {
		return err
	}
	ready()
	if err := os.Rename(temporary, data); err != nil {
		return err
	}
	return sync(filepath.Dir(data))
}

// fill adds the password and the database of the customer.
func fill(ctx context.Context, s *server.Server, folder string, n New) error {
	// The log of this first server is only interesting if something fails.
	var log bytes.Buffer
	r, err := s.Start(folder, &log)
	if err != nil {
		return err
	}
	err = func() error {
		c, err := r.Connect(ctx, n.User)
		if err != nil {
			return err
		}
		defer c.Close(ctx)
		if err := access.SetPassword(ctx, c, n.User, n.Password); err != nil {
			return err
		}
		var exists bool
		if err := c.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", n.Database).Scan(&exists); err != nil || exists {
			return err
		}
		_, err = c.Exec(ctx, "create database "+pgx.Identifier{n.Database}.Sanitize())
		return err
	}()
	if stopped := r.Stop(); err == nil && !stopped {
		err = errors.New("the new database did not stop cleanly")
	}
	if err != nil {
		return fmt.Errorf("%w\n%s", err, bytes.TrimSpace(log.Bytes()))
	}
	return nil
}

// sync makes a new name in a folder permanent.
func sync(folder string) error {
	f, err := os.Open(folder)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
