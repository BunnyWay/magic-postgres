package scale

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestTemporary shows which failures get a new try.
func TestTemporary(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want bool
	}{
		"refusal of a load":  {errors.New("the database is in use"), false},
		"no rows":            {pgx.ErrNoRows, false},
		"wrong statement":    {&pgconn.PgError{Code: "42601"}, false},
		"full volume":        {&pgconn.PgError{Code: "53100"}, false},
		"wrong password":     {&pgconn.PgError{Code: "28P01"}, false},
		"stopped by command": {&pgconn.PgError{Code: "57P01"}, true},
		"still starts":       {&pgconn.PgError{Code: "57P03"}, true},
		"many connections":   {&pgconn.PgError{Code: "53300"}, true},
	} {
		if got := temporary(nil, c.err); got != c.want {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

// TestNoServer shows that a failed connection gets a new try.
func TestNoServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
	defer cancel()
	start := time.Now()
	s := &session{dsn: "postgres://a:b@127.0.0.1:1/c"}
	if err := s.do(ctx, func(*pgx.Conn) error { return nil }); err == nil {
		t.Error("no error without a server")
	}
	if time.Since(start) < time.Second {
		t.Error("no second try")
	}
}
