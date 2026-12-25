package access

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
)

// fake is a server that records each statement. It refuses those that contain
// the text "refuse".
func fake(t *testing.T, refuse string) (*pgx.Conn, func() []string) {
	t.Helper()
	config, err := pgx.ParseConfig("postgres://shop@fake/shop?sslmode=disable")
	if err != nil {
		t.Fatal(err)
	}
	ours, theirs := net.Pipe()
	config.LookupFunc = func(context.Context, string) ([]string, error) { return []string{"127.0.0.1"}, nil }
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) { return ours, nil }

	var statements []string
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer theirs.Close()
		b := pgproto3.NewBackend(theirs, theirs)
		if _, err := b.ReceiveStartupMessage(); err != nil {
			return
		}
		b.Send(&pgproto3.AuthenticationOk{})
		// pgx uses its simple protocol only with these two values.
		b.Send(&pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"})
		b.Send(&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"})
		for {
			b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if b.Flush() != nil {
				return
			}
			m, err := b.Receive()
			if err != nil {
				return
			}
			q, ok := m.(*pgproto3.Query)
			if !ok {
				return
			}
			statements = append(statements, q.String)
			if refuse != "" && strings.Contains(q.String, refuse) {
				b.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: "42501", Message: "permission denied"})
			} else {
				b.Send(&pgproto3.CommandComplete{CommandTag: []byte("OK")})
			}
		}
	}()
	c, err := pgx.ConnectConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	return c, func() []string {
		c.Close(context.Background())
		<-done
		return statements
	}
}

func rotation(statements []string) int {
	return slices.IndexFunc(statements, func(s string) bool { return strings.HasPrefix(s, `alter role "shop" password 'SCRAM-SHA-256$`) })
}

// TestVerifierIsNotLogged shows that each option that can log a statement is
// off before the verifier goes to Postgres, and normal again after it.
func TestVerifierIsNotLogged(t *testing.T) {
	c, statements := fake(t, "")
	if err := SetPassword(t.Context(), c, "shop", "a-password"); err != nil {
		t.Fatal(err)
	}
	all := statements()
	at := rotation(all)
	if at < 1 || at == len(all)-1 {
		t.Fatalf("the rotation is number %d of %q", at, all)
	}
	before, after := strings.Join(all[:at], "\n"), strings.Join(all[at+1:], "\n")
	for name, value := range map[string]string{
		"log_statement": "none", "log_min_duration_statement": "-1", "log_min_duration_sample": "-1",
		"log_transaction_sample_rate": "0", "log_min_error_statement": "panic",
	} {
		if !strings.Contains(before, "('"+name+"', '"+value+"')") {
			t.Errorf("%s is not %s before the rotation", name, value)
		}
		if !strings.Contains(after, "'"+name+"'") {
			t.Errorf("%s is not normal after the rotation", name)
		}
	}
	for i, s := range all {
		if i != at && strings.Contains(s, "SCRAM") || strings.Contains(s, "a-password") {
			t.Errorf("a secret is in %q", s)
		}
	}
}

// TestRotationWithoutRights shows that the protection never stops a rotation,
// and never hides the error of one.
func TestRotationWithoutRights(t *testing.T) {
	c, statements := fake(t, "set_config")
	if err := SetPassword(t.Context(), c, "shop", "x"); err != nil {
		t.Error(err)
	}
	if all := statements(); rotation(all) < 0 {
		t.Errorf("no rotation in %q", all)
	}

	c, statements = fake(t, "alter role")
	if err := SetPassword(t.Context(), c, "shop", "x"); err == nil || strings.Contains(err.Error(), "SCRAM") {
		t.Errorf("the error is %v", err)
	}
	if all := statements(); rotation(all) == len(all)-1 {
		t.Error("the log options are not normal after an error")
	}
}
