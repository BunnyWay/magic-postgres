package replica

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/BunnyWay/magic-postgres/internal/server"
)

const (
	// passwordFile is not on the volume, and only Postgres can read it.
	passwordFile = server.Folder + "/replica.pass"
	// proof makes each client prove the primary before it sends anything about
	// the password. A server without the password cannot pass.
	proof = " sslmode=require channel_binding=require require_auth=scram-sha-256 connect_timeout=10"
	// silent ends a connection to a computer that disappeared. The replica has no
	// client certificate, and Postgres cannot read the folder where libpq looks.
	silent = " sslcertmode=disable gssencmode=disable keepalives_idle=30 keepalives_interval=10 keepalives_count=3"
	// shownLines is the number of lines of the copy program in one message.
	shownLines = 5
)

// ErrInUse means that a different replica uses the slot now.
var ErrInUse = errors.New("a different replica is connected to the primary")

// Primary is the way to the primary.
type Primary struct {
	Host, Port, Password string
}

// NewPrimary reads an address with an optional port.
func NewPrimary(address, password string) Primary {
	host, port, found := strings.Cut(address, ":")
	if !found {
		port = "5432"
	}
	return Primary{host, port, password}
}

func (p Primary) address() string {
	return "host=" + p.Host + " port=" + p.Port + " user=" + Name
}

// Connection is the connection text for Postgres. It has no password.
func (p Primary) Connection() string {
	return p.address() + " passfile=" + passwordFile + proof + silent
}

// StorePassword writes the password for the programs of Postgres.
func (p Primary) StorePassword(s *server.Server) error {
	content := "*:*:*:*:" + strings.NewReplacer(`\`, `\\`, ":", `\:`).Replace(p.Password) + "\n"
	if err := os.WriteFile(passwordFile, []byte(content), 0o600); err != nil {
		return err
	}
	return s.Own(passwordFile)
}

// CanBind excludes Ed25519 on both sides of the replication connection.
func CanBind(cert *x509.Certificate) bool {
	return cert.SignatureAlgorithm != x509.PureEd25519 && cert.PublicKeyAlgorithm != x509.Ed25519
}

// Identify checks an existing copy without changing the slot.
func (p Primary) Identify(ctx context.Context) (uint64, error) {
	return p.probe(ctx, false)
}

// Claim proves the primary, and returns its identity. It removes the slot of an
// earlier copy, because the new copy creates its own. A slot in use stays.
func (p Primary) Claim(ctx context.Context) (uint64, error) {
	return p.probe(ctx, true)
}

func (p Primary) probe(ctx context.Context, claim bool) (systemID uint64, err error) {
	// connect_timeout alone does not limit IDENTIFY_SYSTEM.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	config, err := pgconn.ParseConfig(p.address() + proof)
	if err != nil {
		return 0, err
	}
	// An Ed25519 primary refuses the login before authentication. Without
	// this check the refusal looks like a problem with ALLOWED_IPS.
	config.TLSConfig.VerifyConnection = func(state tls.ConnectionState) error {
		if len(state.PeerCertificates) == 0 || !CanBind(state.PeerCertificates[0]) {
			return errors.New("the certificate does not permit channel binding")
		}
		return nil
	}
	config.Password = p.Password
	config.RuntimeParams["replication"] = "true"
	c, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		return 0, err
	}
	defer c.Close(ctx)
	results, err := c.Exec(ctx, "IDENTIFY_SYSTEM").ReadAll()
	if err != nil {
		return 0, err
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) == 0 {
		return 0, errors.New("the primary gives no identity")
	}
	if systemID, err = strconv.ParseUint(string(results[0].Rows[0][0]), 10, 64); err != nil || systemID == 0 {
		return 0, errors.New("the primary gives no identity")
	}
	if !claim {
		return systemID, nil
	}
	_, err = c.Exec(ctx, "DROP_REPLICATION_SLOT "+Name).ReadAll()
	switch code(err) {
	case "42704": // undefined_object
		return systemID, nil
	case "55006": // object_in_use
		return 0, ErrInUse
	}
	return systemID, err
}

func code(err error) string {
	if refused, ok := errors.AsType[*pgconn.PgError](err); ok {
		return refused.Code
	}
	return ""
}

// Reason explains a failure of the probe. The error itself has the address.
func Reason(err error) string {
	switch c := code(err); {
	case c == "28P01": // invalid_password
		return "The primary refuses the password. Set the same REPLICA_PASSWORD in both apps."
	case c == "28000": // invalid_authorization_specification
		return "The primary permits no replication login from this address. Check ALLOWED_IPS and REPLICA_PASSWORD of the primary."
	case c != "":
		return "The primary answers with the error " + c + "."
	case strings.Contains(err.Error(), "server refused TLS connection"):
		return "The primary has no TLS. Check its access from outside."
	case strings.Contains(err.Error(), "channel binding"), strings.Contains(err.Error(), "SCRAM"):
		return "The server does not prove that it is the primary. Check REPLICA_OF."
	}
	return "The primary does not answer. Check REPLICA_OF and the public port of the primary."
}

// Copy brings the database of the primary to an empty volume. The state on the
// volume says "complete" only after everything is on the disk. If the copy
// fails, Copy removes the folder that it made.
//
// report gets the bytes of the copy at each interval, also while nothing moves.
func (p Primary) Copy(ctx context.Context, s *server.Server, pgdata, major string, systemID uint64, every time.Duration, report func(done, total int64)) error {
	folder, data := Folder(pgdata), Data(pgdata)
	if err := os.MkdirAll(filepath.Dir(folder), 0o755); err != nil {
		return err
	}
	// Mkdir fails if the folder exists. So Copy never removes an older one.
	if err := os.Mkdir(folder, 0o750); err != nil {
		return err
	}
	err := func() error {
		if err := os.Chown(folder, 0, s.Group()); err != nil {
			return err
		}
		if err := store(filepath.Join(folder, guardFile), []byte(major+"\n")); err != nil {
			return err
		}
		if err := (state{State: copying}).store(folder); err != nil {
			return err
		}
		if err := syncFolder(filepath.Dir(folder)); err != nil {
			return err
		}
		if err := os.Mkdir(data, 0o700); err != nil {
			return err
		}
		if err := s.Own(data); err != nil {
			return err
		}
		if err := p.receive(ctx, s, data, every, report); err != nil {
			return err
		}
		id, err := s.Identity(ctx, data)
		if err != nil {
			return err
		}
		if id.SystemID != systemID {
			return errors.New("the primary changed during the copy")
		}
		if err := standby(s, data); err != nil {
			return err
		}
		return state{State: complete, SystemID: systemID}.store(folder)
	}()
	if err != nil {
		// The state stays until the data is gone.
		if gone := os.RemoveAll(data); gone != nil {
			return errors.Join(err, gone)
		}
		return errors.Join(err, os.RemoveAll(folder), syncFolder(filepath.Dir(folder)))
	}
	return nil
}

// standby makes a copy that no Postgres opens for writes.
func standby(s *server.Server, data string) error {
	config, signal := filepath.Join(data, "postgresql.conf"), filepath.Join(data, server.StandbySignal)
	for path, text := range map[string]string{config: includeLine, signal: ""} {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return err
		}
		_, err = f.WriteString(text)
		if err = errors.Join(err, f.Sync(), f.Close(), s.Own(path)); err != nil {
			return err
		}
	}
	return syncFolder(data)
}

// receive runs the copy program of Postgres, which also writes everything to the
// disk. The slot keeps the changes from the start of the copy.
func (p Primary) receive(ctx context.Context, s *server.Server, data string, every time.Duration, report func(done, total int64)) error {
	cmd := s.Command(ctx, "pg_basebackup", "--dbname="+p.Connection(), "--no-password", "--pgdata="+data,
		"--wal-method=stream", "--create-slot", "--slot="+Name, "--checkpoint=fast", "--progress")
	// The program has a second process for the changes.
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	var out output
	cmd.Stderr = &out
	ended := make(chan error, 1)
	go func() { ended <- cmd.Run() }()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case err := <-ended:
			if err != nil {
				return fmt.Errorf("pg_basebackup: %w\n%s", err, out.problems())
			}
			return nil
		case <-tick.C:
			report(out.progress())
		}
	}
}

// output reads what the copy program says.
type output struct {
	lock        sync.Mutex
	rest        []byte
	done, total int64
	lines       []string
}

var progressLine = regexp.MustCompile(`^\s*([0-9]+)/([0-9]+) kB \(`)

func (o *output) Write(p []byte) (int, error) {
	o.lock.Lock()
	defer o.lock.Unlock()
	o.rest = append(o.rest, p...)
	for {
		end := bytes.IndexAny(o.rest, "\r\n")
		if end < 0 {
			return len(p), nil
		}
		line := string(o.rest[:end])
		o.rest = o.rest[end+1:]
		if m := progressLine.FindStringSubmatch(line); m != nil {
			o.done, _ = strconv.ParseInt(m[1], 10, 64)
			o.total, _ = strconv.ParseInt(m[2], 10, 64)
		} else if strings.TrimSpace(line) != "" {
			o.lines = append(o.lines, line)
			o.lines = o.lines[max(0, len(o.lines)-shownLines):]
		}
	}
}

// progress returns bytes. The primary only estimates the total.
func (o *output) progress() (done, total int64) {
	o.lock.Lock()
	defer o.lock.Unlock()
	return o.done << 10, max(o.done, o.total) << 10
}

func (o *output) problems() string {
	o.lock.Lock()
	defer o.lock.Unlock()
	return strings.Join(o.lines, "\n")
}
