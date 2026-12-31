// Package server runs the Postgres programs, and has their options. Only the
// replay of the package restore starts Postgres on its own.
package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/BunnyWay/magic-postgres/internal/access"
)

const (
	// Folder holds the generated configuration. It is not on the volume, so
	// that it never goes into a backup, and so that Postgres cannot change it.
	Folder = "/run/magic-postgres"
	// Sockets is where a local program connects.
	Sockets = "/run/postgresql"
	// ChangeFile is the size of a change file in a new database, in bytes.
	ChangeFile = 1 << 20
	// StandbyFile has the options of a replica. postgresql.conf of a replica
	// includes it, so an image that does not write it cannot start the database.
	StandbyFile = Folder + "/" + standbyName
	standbyName = "replica.conf"
	// StandbySignal tells Postgres to stay in recovery. Promotion removes it.
	StandbySignal = "standby.signal"
)

// Archive turns the archive of the change files on.
type Archive struct {
	// Command is the archive_command of Postgres.
	Command string
	// Interval is the longest time before a change goes to the archive.
	Interval time.Duration
}

// Standby makes Postgres follow a primary. The zero value connects to nobody.
type Standby struct {
	// Connection is the connection text for the primary, without a password.
	Connection string
	// Slot is the replication slot on the primary.
	Slot string
}

// options are fixed. The files of a primary can have a recovery target, which
// could end the standby state. They can also have commands that a standby runs,
// also with archive_mode off. These could read, or delete, the archive in S3.
func (s *Standby) options() [][2]string {
	return [][2]string{
		{"hot_standby", "on"},
		{"primary_conninfo", s.Connection},
		{"primary_slot_name", s.Slot},
		{"archive_mode", "off"},
		{"restore_command", ""},
		{"archive_cleanup_command", ""},
		{"recovery_end_command", ""},
		{"recovery_target", ""},
		{"recovery_target_lsn", ""},
		{"recovery_target_name", ""},
		{"recovery_target_time", ""},
		{"recovery_target_xid", ""},
		{"recovery_target_timeline", "latest"},
		{"cron.launch_active_jobs", "off"},
		{"default_transaction_read_only", "on"},
	}
}

// Server describes how to run Postgres.
type Server struct {
	// Environ is the environment of all Postgres programs. It must not contain
	// our settings, because some of them are secret.
	Environ []string
	// Args are the options from the command of the container.
	Args []string
	// Extra are the lines of the customer for postgresql.conf.
	Extra string
	// Database is where pg_cron keeps its jobs.
	Database string
	// Backups tells if the configuration must permit an archive.
	Backups bool
	// SlotLimitMB limits WAL for replication slots. Zero leaves the configuration alone.
	SlotLimitMB int64
	// Archive is empty during a creation, and without backups.
	Archive *Archive
	// Standby is only for a replica.
	Standby *Standby
	// TLS is how Postgres accepts connections over the network.
	TLS TLS
	// Held are more options that the customer cannot replace, for a copy.
	Held [][2]string

	// Port is the port of Postgres. Check reads it from the configuration.
	Port string
	// preload are the libraries that Postgres loads at its start. Check adds
	// ours to those of the customer.
	preload string
	// sockets is the folder of the socket.
	sockets string

	uid, gid int
}

// New prepares the folders that Postgres needs outside the volume.
func New(environ, args []string) (*Server, error) {
	u, err := user.Lookup("postgres")
	if err != nil {
		return nil, err
	}
	// Our own connection must not follow the client options of the customer.
	for _, line := range os.Environ() {
		if name, _, _ := strings.Cut(line, "="); strings.HasPrefix(name, "PG") {
			os.Unsetenv(name)
		}
	}
	s := &Server{Environ: environ, Args: args, sockets: Sockets}
	if s.uid, err = strconv.Atoi(u.Uid); err != nil {
		return nil, err
	}
	if s.gid, err = strconv.Atoi(u.Gid); err != nil {
		return nil, err
	}
	for path, mode := range map[string]os.FileMode{Folder: 0o750, Sockets: 0o755} {
		if err := os.MkdirAll(path, mode); err != nil {
			return nil, err
		}
	}
	if err := os.Chown(Folder, 0, s.gid); err != nil {
		return nil, err
	}
	return s, s.Own(Sockets)
}

// Own gives a file to the user postgres.
func (s *Server) Own(path string) error { return os.Lchown(path, s.uid, s.gid) }

// Group is the number of the group postgres.
func (s *Server) Group() int { return s.gid }

// Command prepares a program that runs as the user postgres, without our
// settings in its environment.
func (s *Server) Command(ctx context.Context, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = s.Environ
	cmd.Dir = "/"
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(s.uid), Gid: uint32(s.gid)}}
	return cmd
}

// Version returns the version of the Postgres programs, for example "19.0".
func (s *Server) Version(ctx context.Context) (string, error) {
	out, err := s.Command(ctx, "postgres", "--version").Output()
	fields := strings.Fields(string(out))
	if err != nil || len(fields) < 3 {
		return "", fmt.Errorf("postgres --version: %q, %w", out, err)
	}
	return fields[2], nil
}

// Init fills an empty folder with a new database server.
//
// Text has the sort order that is built into Postgres, so it does not depend
// on the Linux distribution. Change files have 1 MB, because larger files
// block writes during an upload. Nobody can change both later.
//
// More options are for initdb too.
func (s *Server) Init(ctx context.Context, data, admin string, more ...string) error {
	out, err := s.Command(ctx, "initdb", append([]string{"--pgdata=" + data, "--username=" + admin, "--no-instructions",
		"--encoding=UTF8", "--locale=C.UTF-8", "--locale-provider=builtin", "--builtin-locale=C.UTF-8",
		"--wal-segsize=" + strconv.Itoa(ChangeFile>>20), "--auth-local=peer", "--auth-host=reject"}, more...)...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("initdb: %w\n%s", err, bytes.TrimSpace(out))
	}
	return nil
}

// Identity separates one database server from all others.
type Identity struct {
	SystemID uint64
	// SegmentSize is the size of a change file.
	SegmentSize int64
	// State is the last state of the database, for example "in production".
	State string
}

// Identity reads the identity of a database folder, and changes nothing.
func (s *Server) Identity(ctx context.Context, data string) (id Identity, err error) {
	out, err := s.controlData(ctx, data)
	if err != nil {
		return id, err
	}
	return identity(out)
}

func (s *Server) controlData(ctx context.Context, data string) (string, error) {
	// As root, because the volume can still belong to a different user.
	cmd := exec.CommandContext(ctx, "pg_controldata", "-D", data)
	cmd.Env, cmd.Dir = append(slices.Clone(s.Environ), "LC_ALL=C"), "/"
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pg_controldata: %w", err)
	}
	return string(out), nil
}

// identity reads the answer of pg_controldata. A warning there means that the
// file is damaged.
func identity(out string) (id Identity, err error) {
	for _, line := range strings.Split(out, "\n") {
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		switch {
		case strings.HasPrefix(line, "WARNING"):
			return Identity{}, errors.New("pg_controldata: the control file of the database is damaged")
		case name == "Database system identifier":
			id.SystemID, err = strconv.ParseUint(value, 10, 64)
		case name == "Database cluster state":
			id.State = value
		case name == "Bytes per WAL segment":
			id.SegmentSize, err = strconv.ParseInt(value, 10, 64)
		}
		if err != nil {
			return Identity{}, fmt.Errorf("pg_controldata: %w", err)
		}
	}
	if id.SystemID == 0 || id.SegmentSize == 0 {
		return Identity{}, errors.New("pg_controldata: the answer has no identity")
	}
	return id, nil
}

// Running is a Postgres server that runs.
type Running struct {
	cmd     *exec.Cmd
	sockets string
	port    uint16
	done    chan struct{}
	// standbyLost is final when done closes.
	standbyLost bool
}

// Start starts Postgres on a folder. Only the supervisor can connect, until
// Open.
func (s *Server) Start(data string, log io.Writer) (*Running, error) {
	if err := s.files(data); err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(s.Port, 10, 16)
	if err != nil {
		return nil, err
	}
	cmd := s.Command(context.Background(), "postgres", s.options(data)...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := &Running{cmd: cmd, sockets: s.sockets, port: uint16(port), done: make(chan struct{})}
	exited := r.done
	if s.Standby != nil {
		exited = make(chan struct{})
		go func() {
			r.guard(filepath.Join(data, StandbySignal), exited)
			<-exited
			close(r.done)
		}()
	}
	go func() {
		cmd.Wait()
		close(exited)
	}()
	return r, nil
}

// CheckStandbySignal rejects links, including links to a missing file.
func CheckStandbySignal(path string) error {
	file, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return errors.New("the database is not a replica now, because " + StandbySignal + " is missing")
	}
	if err != nil {
		return err
	}
	if !file.Mode().IsRegular() {
		return errors.New(StandbySignal + " is not a regular file")
	}
	return nil
}

// guard runs from the start of Postgres until it exits, also during a normal stop.
// SIGQUIT stops all sessions without a shutdown checkpoint.
func (r *Running) guard(path string, exited <-chan struct{}) {
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if CheckStandbySignal(path) != nil {
			r.cmd.Process.Signal(syscall.SIGQUIT)
			r.standbyLost = true
			return
		}
		select {
		case <-exited:
			return
		case <-tick.C:
		}
	}
}

// StandbyLost reports a stop by the guard. Call it after Done closes.
func (r *Running) StandbyLost() bool { return r.standbyLost }

// files writes the configuration for the next start.
func (s *Server) files(data string) error {
	if err := s.write("pg_hba.conf", access.Closed); err != nil {
		return err
	}
	if err := s.write("pg_ident.conf", access.Users); err != nil {
		return err
	}
	return s.configure(data)
}

// configure writes the options. A replica has its own ones also in the file that
// the configuration on its volume includes.
func (s *Server) configure(data string) error {
	if s.Standby != nil {
		if err := s.write(standbyName, lines(s.Standby.options())); err != nil {
			return err
		}
	}
	return s.write("postgresql.conf", s.configuration(data))
}

// jobs is the library that runs scheduled jobs.
const jobs = "pg_cron"

// preload are the libraries of extensions that do not work without a preload.
var preload = []string{jobs, "pg_stat_statements"}

// DropJobs removes pg_cron from the next start. It returns false if the last
// start was already without it.
func (s *Server) DropJobs() bool {
	var others []string
	libraries := strings.Split(s.preload, ", ")
	for _, library := range libraries {
		// The customer can write "$libdir/pg_cron.so" too.
		if strings.TrimSuffix(filepath.Base(strings.Trim(library, `"`)), ".so") != jobs {
			others = append(others, library)
		}
	}
	s.preload = strings.Join(others, ", ")
	return len(others) < len(libraries)
}

// Ignored lists the options in the command that have no effect, and that a
// customer of the official image can expect. It does not repeat the values.
func Ignored(args []string) []string {
	for i, arg := range args {
		option, long := strings.CutPrefix(arg, "--")
		if !long {
			var short bool
			if option, short = strings.CutPrefix(arg, "-c"); !short {
				continue
			}
			if option == "" && i+1 < len(args) {
				option = args[i+1]
			}
		}
		// Postgres reads a dash as "_", and accepts capital letters.
		name, _, _ := strings.Cut(option, "=")
		if strings.EqualFold(strings.ReplaceAll(name, "-", "_"), "config_file") {
			return []string{"config_file in the command of the container"}
		}
	}
	return nil
}

// fixed returns the options that the customer cannot replace.
func (s *Server) fixed() [][2]string {
	options := [][2]string{
		{"hba_file", filepath.Join(Folder, "pg_hba.conf")},
		{"ident_file", filepath.Join(Folder, "pg_ident.conf")},
		{"unix_socket_directories", s.sockets},
	}
	options = append(options, s.TLS.options()...)
	if s.preload != "" {
		options = append(options, [2]string{"shared_preload_libraries", s.preload})
	}
	if s.SlotLimitMB > 0 {
		options = append(options, [2]string{"max_slot_wal_keep_size", strconv.FormatInt(s.SlotLimitMB, 10) + "MB"})
	}
	if s.Standby != nil {
		options = append(options, s.Standby.options()...)
	}
	if s.Archive != nil {
		options = append(options,
			[2]string{"archive_mode", "on"},
			[2]string{"archive_library", ""},
			[2]string{"archive_command", s.Archive.Command},
			[2]string{"archive_timeout", strconv.Itoa(int(s.Archive.Interval.Seconds()))})
	}
	return append(options, s.Held...)
}

// options select the configuration. The last value wins.
func (s *Server) options(data string) []string {
	args := append(slices.Clone(s.Args),
		"-D", data, "-c", "data_directory="+data,
		"-c", "config_file="+filepath.Join(Folder, "postgresql.conf"))
	for _, option := range s.fixed() {
		args = append(args, "-c", option[0]+"="+option[1])
	}
	return args
}

// configuration puts the lines of the customer after the file on the volume.
// Both can replace the defaults in the first lines.
//
// pg_cron runs its jobs inside Postgres, because a connection needs a password.
//
// Postgres advises a larger max_wal_size when a load is fast. The image selects
// this limit for the volume, so checkpoint_warning is off.
//
// It repeats the fixed options, because Postgres reports an error at each
// reload if a file and the command have different values.
func (s *Server) configuration(data string) string {
	var b strings.Builder
	// A replica runs no jobs, and does not know the database of its primary.
	if s.Standby == nil {
		fmt.Fprintf(&b, "cron.database_name = %s\n", quote(s.Database))
	}
	b.WriteString("cron.use_background_workers = on\ncheckpoint_warning = 0\n")
	fmt.Fprintf(&b, "include_if_exists %s\n%s\n", quote(filepath.Join(data, "postgresql.conf")), s.Extra)
	b.WriteString(lines(s.fixed()))
	return b.String()
}

// lines writes options for postgresql.conf.
func lines(options [][2]string) string {
	var b strings.Builder
	for _, option := range options {
		fmt.Fprintf(&b, "%s = %s\n", option[0], quote(option[1]))
	}
	return b.String()
}

// quote writes a text for postgresql.conf. There, a backslash starts an escape.
func quote(text string) string { return "'" + escapes.Replace(text) + "'" }

var escapes = strings.NewReplacer("'", "''", `\`, `\\`, "\n", `\n`)

// Check reads the complete configuration, and changes nothing on the volume. The
// error has the explanation of Postgres. An empty name means a new database.
// Call it before Start.
func (s *Server) Check(ctx context.Context, data string) error {
	if data == "" {
		empty, err := os.MkdirTemp(Folder, "empty-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(empty)
		data = empty
	}
	s.preload = ""
	if err := s.configure(data); err != nil {
		return err
	}
	var err error
	if s.Port, err = s.Value(ctx, data, "port"); err != nil {
		return err
	}
	if s.Backups || s.SlotLimitMB > 0 {
		level, err := s.Value(ctx, data, "wal_level")
		if err != nil {
			return err
		}
		if level == "minimal" {
			if s.SlotLimitMB > 0 {
				return errors.New("wal_level is minimal, but REPLICA_PASSWORD needs replica or logical")
			}
			return errors.New("wal_level is minimal, but backups need replica or logical")
		}
	}
	theirs, err := s.Value(ctx, data, "shared_preload_libraries")
	if err != nil {
		return err
	}
	var libraries []string
	for _, library := range append(strings.Split(theirs, ","), preload...) {
		if library = strings.TrimSpace(library); library != "" && !slices.Contains(libraries, library) {
			libraries = append(libraries, library)
		}
	}
	s.preload = strings.Join(libraries, ", ")
	return nil
}

// Value reads one option from the configuration. Call it after Check.
func (s *Server) Value(ctx context.Context, data, option string) (string, error) {
	// As root, because the volume can still belong to a different user.
	// Postgres permits this if "-C" is the first option.
	cmd := exec.CommandContext(ctx, "postgres", append([]string{"-C", option}, s.options(data)...)...)
	cmd.Env, cmd.Dir = s.Environ, "/"
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%w\n%s", err, bytes.TrimSpace(log.Bytes()))
	}
	return strings.TrimSpace(out.String()), nil
}

// Adopt gives the database folder to the user postgres. The official image for
// a different distribution has a different user number.
func (s *Server) Adopt(data string) error {
	err := filepath.WalkDir(data, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if int(info.Sys().(*syscall.Stat_t).Uid) == s.uid {
			return nil
		}
		return s.Own(path)
	})
	if err != nil {
		return err
	}
	info, err := os.Stat(data)
	if err != nil {
		return err
	}
	// Postgres refuses a folder that other users can read.
	if mode := info.Mode().Perm(); mode != 0o700 && mode != 0o750 {
		return os.Chmod(data, 0o700)
	}
	return nil
}

func (s *Server) write(name, content string) error {
	path := filepath.Join(Folder, name)
	if err := os.WriteFile(path, []byte(content), 0o640); err != nil {
		return err
	}
	return os.Chown(path, 0, s.gid)
}

// Open lets others connect, as the rules permit. It returns when Postgres uses
// the new rules. Without a connection, it cannot see this, and returns at once.
func (s *Server) Open(ctx context.Context, r *Running, c *pgx.Conn, rules string) error {
	var before, now time.Time
	const loaded = "select pg_conf_load_time()"
	if c != nil {
		if err := c.QueryRow(ctx, loaded).Scan(&before); err != nil {
			return err
		}
	}
	if err := s.Rules(r, rules); err != nil {
		return err
	}
	if c == nil {
		return nil
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := c.QueryRow(ctx, loaded).Scan(&now); err != nil {
			return err
		}
		if now.After(before) {
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("Postgres does not load its access rules")
		}
	}
}

// Done closes when Postgres ends.
func (r *Running) Done() <-chan struct{} { return r.done }

// Stop ends Postgres cleanly: it stops all connections and writes all data to
// the volume. It tells if Postgres confirmed this.
func (r *Running) Stop() bool {
	r.cmd.Process.Signal(syscall.SIGINT)
	<-r.done
	return r.cmd.ProcessState.Success()
}

// ErrStopped means that Postgres ended before it accepted a connection.
var ErrStopped = errors.New("Postgres stopped")

// CannotLogIn tells if Postgres refused the user itself.
func CannotLogIn(err error) bool {
	var refused *pgconn.PgError
	return errors.As(err, &refused) && refused.Code == "28000" // invalid_authorization_specification
}

// Config describes a connection through the socket, without a password.
func (r *Running) Config(admin string) (*pgx.ConnConfig, error) {
	config, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return nil, err
	}
	config.Host, config.Port, config.User = r.sockets, r.port, admin
	// Each server has this database, and customers do not use it.
	config.Database = "template1"
	return config, nil
}

// Administrator tells if a user can log in, and is an administrator.
func (r *Running) Administrator(ctx context.Context, name string) (is bool, err error) {
	c, err := r.Connect(ctx, name)
	if CannotLogIn(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	defer c.Close(context.WithoutCancel(ctx))
	return is, c.QueryRow(ctx, "select rolsuper from pg_catalog.pg_roles where rolname = session_user").Scan(&is)
}

// Connect waits until Postgres is ready, and connects without a password. A
// crash repair can take long, so there is no time limit.
func (r *Running) Connect(ctx context.Context, admin string) (*pgx.Conn, error) {
	config, err := r.Config(admin)
	if err != nil {
		return nil, err
	}
	// The customer can make all connections read-only by default.
	config.RuntimeParams["default_transaction_read_only"] = "off"
	for {
		c, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			return c, nil
		}
		var refused *pgconn.PgError
		if errors.As(err, &refused) && refused.Code != "57P03" { // cannot_connect_now
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-r.done:
			return nil, ErrStopped
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// Checkpoint writes all data to the volume. Postgres then deletes the change
// files that it does not need.
func (r *Running) Checkpoint(ctx context.Context, admin string) error {
	c, err := r.Connect(ctx, admin)
	if err != nil {
		return err
	}
	// The context can be over.
	defer c.Close(context.Background())
	_, err = c.Exec(ctx, "checkpoint")
	return err
}

// ChangeFileSize returns the size of the change files, for example "16MB".
func ChangeFileSize(ctx context.Context, c *pgx.Conn) (size string, err error) {
	return size, c.QueryRow(ctx, "show wal_segment_size").Scan(&size)
}

// Extensions lists the names and versions of the extensions that are not a
// part of Postgres itself.
func Extensions(ctx context.Context, c *pgx.Conn) (list string, err error) {
	return list, c.QueryRow(ctx, `select string_agg(name || ' ' || default_version, ', ' order by name)
		from pg_available_extensions where name in ('pg_cron', 'postgis', 'vector')`).Scan(&list)
}

// Databases tells which databases exist and accept connections.
type Databases struct {
	// Selected is the database in the settings.
	Selected bool
	// Jobs is the database of pg_cron. The configuration of the customer can
	// name a different one.
	Jobs bool
}

// Look looks for the databases, and changes nothing. Only an administrator can
// see the option of pg_cron. For other users, it uses the database in the
// settings.
func (s *Server) Look(ctx context.Context, c *pgx.Conn) (d Databases, err error) {
	// Postgres sets the limit -2 when it did not complete a "drop database".
	return d, c.QueryRow(ctx, `
		with usable as (select datname::text as name from pg_database where datallowconn and datconnlimit <> -2)
		select $1::text in (select name from usable),
			coalesce((select setting from pg_settings where name = 'cron.database_name'), $1::text) in (select name from usable)`,
		s.Database).Scan(&d.Selected, &d.Jobs)
}
