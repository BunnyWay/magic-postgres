// Package access decides who can connect, and manages the password.
package access

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"net/url"

	"github.com/jackc/pgx/v5"
	"github.com/xdg-go/scram"
)

// Contents of pg_hba.conf. A connection that no line allows is refused.
const (
	// Closed allows only the supervisor and the console of the container.
	Closed = "local all all peer map=container\n"
	// Pod also allows the containers of the same app, with a password. Use it
	// only if Postgres listens on localhost. If not, use Outside.
	Pod = Closed + `host all all 127.0.0.1/32 scram-sha-256
host all all ::1/128 scram-sha-256
`
)

// Users is the content of pg_ident.conf. In the container, these two Linux
// users can log in as each database user.
const Users = `container root all
container postgres all
`

// GeneratePassword returns a new password. It needs no escape in a connection
// text.
func GeneratePassword() string { return rand.Text() }

// SetPassword changes the password of a user. Postgres receives only the
// verifier, so the password cannot appear in its logs or statistics. The
// verifier is not the password, but it helps to guess a weak one. So Postgres
// also does not log this statement.
func SetPassword(ctx context.Context, c *pgx.Conn, user, password string) error {
	secret, err := verifier(password)
	if err != nil {
		return err
	}
	// This is only a second protection, so a failure does not stop the rotation.
	c.Exec(ctx, hide)
	defer c.Exec(ctx, show)
	_, err = c.Exec(ctx, "alter role "+pgx.Identifier{user}.Sanitize()+" password '"+secret+"'")
	return err
}

// hide turns off each option that can write a statement to the log, and show
// goes back to the normal values. They skip options that the user cannot change.
//
// They work for the session and not for a transaction, because Postgres selects
// the transactions for log_transaction_sample_rate when they begin.
const (
	hide = `select set_config(name, value, false) from (values
		('log_statement', 'none'),
		('log_min_duration_statement', '-1'),
		('log_min_duration_sample', '-1'),
		('log_transaction_sample_rate', '0'),
		('log_min_error_statement', 'panic')
	) as o (name, value) where has_parameter_privilege(name, 'set')`
	show = `select set_config(name, reset_val, false) from pg_settings where name in (
		'log_statement', 'log_min_duration_statement', 'log_min_duration_sample',
		'log_transaction_sample_rate', 'log_min_error_statement'
	) and has_parameter_privilege(name, 'set')`
)

// verifier returns what Postgres stores for a password.
func verifier(password string) (string, error) {
	client, err := scram.SHA256.NewClient("", password, "")
	if err != nil {
		// Postgres also uses a password as it is, if it cannot normalize it.
		if client, err = scram.SHA256.NewClientUnprepped("", password, ""); err != nil {
			return "", err
		}
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	stored, err := client.GetStoredCredentialsWithError(scram.KeyFactors{Salt: string(salt), Iters: 4096})
	if err != nil {
		return "", err
	}
	text := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", stored.Iters, text(salt), text(stored.StoredKey), text(stored.ServerKey)), nil
}

// ConnectionText returns the address for a container in the same app.
func ConnectionText(user, password, port, database string, tls bool) string {
	u := url.URL{Scheme: "postgres", User: url.UserPassword(user, password), Host: "localhost:" + port, Path: "/" + database}
	if tls {
		u.RawQuery = "sslmode=require"
	}
	return u.String()
}
