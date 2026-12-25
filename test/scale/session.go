package scale

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// session is one connection that connects again after a failure. A large run
// takes hours, so some connections break.
type session struct {
	dsn  string
	conn *pgx.Conn
}

// retries gives the network about 2 minutes to return.
const retries = 8

// do runs a function until it succeeds. The function can run again after its
// commit, if the answer of the commit was lost.
func (s *session) do(ctx context.Context, f func(*pgx.Conn) error) error {
	for attempt := 0; ; attempt++ {
		err := s.try(ctx, f)
		if err == nil || ctx.Err() != nil || attempt == retries || !temporary(s.conn, err) {
			return err
		}
		s.close()
		select {
		case <-ctx.Done():
			return err
		case <-time.After(min(time.Second<<attempt, 30*time.Second)):
		}
	}
}

func (s *session) try(ctx context.Context, f func(*pgx.Conn) error) (err error) {
	if s.conn == nil {
		connecting, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		if s.conn, err = pgx.Connect(connecting, s.dsn); err != nil {
			s.conn = nil
			return err
		}
	}
	return f(s.conn)
}

func (s *session) close() {
	if s.conn != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		s.conn.Close(ctx)
		s.conn = nil
	}
}

// CheckLocal refuses a connection text that leads to a different computer. A run
// without a budget must not use the platform. The error never has the text,
// because the text has the password.
func CheckLocal(dsn string) error {
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		return errors.New("SCALE_DSN is not a connection text")
	}
	hosts := []string{config.Host}
	for _, f := range config.Fallbacks {
		hosts = append(hosts, f.Host)
	}
	for _, host := range hosts {
		// A path is a socket on this computer.
		if host != "localhost" && !filepath.IsAbs(host) && !net.ParseIP(host).IsLoopback() {
			return fmt.Errorf("the run is local only, and %q is a different computer. Start a new run with a budget", host)
		}
	}
	return nil
}

// temporary tells if a new try can help: the connection failed or broke. An
// answer from Postgres is final, except when Postgres stops, starts, or has no
// free connection.
func temporary(c *pgx.Conn, err error) bool {
	if answer, ok := errors.AsType[*pgconn.PgError](err); ok {
		class := answer.Code[:min(2, len(answer.Code))]
		return class == "57" || class == "08" || answer.Code == "53300"
	}
	if _, ok := errors.AsType[*pgconn.ConnectError](err); ok {
		return true
	}
	return c != nil && c.IsClosed()
}
