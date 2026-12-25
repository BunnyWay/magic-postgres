package restore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Private is the Postgres interface with a real server. Only the user of this
// program can connect to it.
type Private struct {
	// Tool gives the change files, and prepares the programs.
	Tool Backrest
	// Own gives a file to the user of Postgres.
	Own func(path string) error
	// User is an administrator in the restored database.
	User string
	// Run is a folder outside the volume, for the socket and the access rules.
	Run string
	// Patience is how long Postgres waits for one change file while S3 does not
	// answer. Zero means 10 minutes.
	Patience time.Duration
	// Log receives the log of Postgres and of the tool. It can have data of the
	// customer. It is optional.
	Log io.Writer
	// OnFile receives the name of each change file. It is optional.
	OnFile func(name string)
}

const (
	replayPort = 5432
	// onlyUs lets one user of the computer in, as any user of the database.
	onlyUs = "local all all peer map=restore\n"
)

// question collects the evidence in one answer.
const question = `select system_identifier::text, not pg_catalog.pg_is_in_recovery(),
	pg_catalog.pg_walfile_name(pg_catalog.pg_current_wal_lsn()),
	pg_catalog.current_setting('recovery_target_time'), pg_catalog.current_setting('recovery_target_timeline'),
	pg_catalog.pg_last_xact_replay_timestamp(), (select count(*)::int from pg_catalog.pg_subscription)
	from pg_catalog.pg_control_system()`

// Replay starts Postgres in the folder, and waits until it opens the database.
// There is no time limit, because a replay can take hours. If the context ends,
// Postgres stops at once, and the folder is not usable.
func (s Private) Replay(ctx context.Context, p Plan, folder string, report func(done, total int64)) (Evidence, error) {
	none := Evidence{}
	run, err := s.prepare()
	if err != nil {
		return none, because(ReasonReplay, "the image cannot prepare the replay", err)
	}
	defer os.RemoveAll(run)

	before, err := s.control(ctx, folder)
	if err != nil {
		return none, because(ReasonReplay, "", errors.Join(ctx.Err(), err))
	}

	opened := make(chan struct{})
	log := &ReplayLog{OnFile: s.progress(p, report), onEnd: func() { close(opened) }}
	cmd := s.Tool.Command(context.Background(), "postgres", s.options(run, folder, before)...)
	ownGroup(cmd)
	cmd.Stdout = io.Writer(log)
	if s.Log != nil {
		cmd.Stdout = io.MultiWriter(log, s.Log)
	}
	// With the same writer, only one part of the program writes to the log.
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return none, because(ReasonReplay, "", err)
	}
	ended := make(chan struct{})
	var exit error
	go func() {
		exit = cmd.Wait()
		close(ended)
	}()
	stop := func(how syscall.Signal) error {
		_ = cmd.Process.Signal(how)
		<-ended
		return errors.Join(exit, endGroup(cmd.Process.Pid))
	}

	e, err := s.ask(ctx, run, opened, ended)
	if err == nil {
		// A stop writes all data to the volume, and this can take long.
		finished := context.AfterFunc(ctx, func() { _ = cmd.Process.Signal(syscall.SIGQUIT) })
		err = stop(syscall.SIGINT)
		finished()
	} else {
		err = errors.Join(err, stop(syscall.SIGQUIT))
	}
	switch {
	case ctx.Err() != nil:
		return none, ctx.Err()
	case log.missed:
		return none, because(ReasonTooNew, "Postgres repeated all changes, and none is after the moment", nil)
	case err != nil:
		return none, because(ReasonReplay, "", err)
	}
	seen := log.Evidence()
	e.Complete, e.StoppedBefore, e.LastFile, e.ReadAll = seen.Complete, seen.StoppedBefore, seen.LastFile, seen.ReadAll
	after, err := s.control(ctx, folder)
	if err != nil {
		return none, because(ReasonReplay, "", errors.Join(ctx.Err(), err))
	}
	e.CleanStop = after["Database cluster state"] == "shut down"
	return e, nil
}

// prepare makes a folder that only Postgres and this program can use.
func (s Private) prepare() (run string, err error) {
	me, err := user.Current()
	if err != nil {
		return "", err
	}
	if run, err = os.MkdirTemp(s.Run, "replay-"); err != nil {
		return "", err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(run)
		}
	}()
	for name, content := range map[string]string{"hba": onlyUs, "ident": "restore \"" + me.Username + "\" all\n"} {
		path := filepath.Join(run, name)
		if err := errors.Join(os.WriteFile(path, []byte(content), 0o600), s.Own(path)); err != nil {
			return "", err
		}
	}
	return run, s.Own(run)
}

func (s Private) options(run, folder string, control map[string]string) []string {
	// Postgres refuses the replay if it has less space than the old server. The
	// settings of the old server can come from its command, and are then not in
	// the backup.
	atLeast := func(setting string, least int) string {
		n, _ := strconv.Atoi(control[setting])
		return strconv.Itoa(max(n, least))
	}
	args := []string{"-D", folder}
	for _, o := range append(ReplayOptions(), [][2]string{
		{"data_directory", folder},
		{"hba_file", filepath.Join(run, "hba")},
		{"ident_file", filepath.Join(run, "ident")},
		{"unix_socket_directories", run},
		{"port", strconv.Itoa(replayPort)},
		{"external_pid_file", ""},
		{"max_prepared_transactions", atLeast("max_prepared_xacts setting", 1000)},
		{"max_locks_per_transaction", atLeast("max_locks_per_xact setting", 64)},
		{"restore_command", s.Tool.fetch(folder, or(s.Patience, 10*time.Minute))},
	}...) {
		args = append(args, "-c", o[0]+"="+o[1])
	}
	return args
}

// progress counts the change files. Postgres can read one two times.
func (s Private) progress(p Plan, report func(done, total int64)) func(string) {
	number := func(name string) int64 {
		c, err := parseSegment(name)
		if err != nil || p.SegmentSize == 0 {
			return 0
		}
		n, _ := c.number(p.SegmentSize)
		return int64(n)
	}
	first := number(p.First)
	var total int64
	if p.End != "" {
		total = number(p.End) - first + 1
	}
	return func(name string) {
		report(number(name)-first+1, total)
		if s.OnFile != nil {
			s.OnFile(name)
		}
	}
}

var errEnded = errors.New("Postgres ended before the end of the replay")

// ask waits for the end of the replay. Before it, Postgres accepts nobody, and
// writes a line for each try. So there are few of them until the log has the end.
func (s Private) ask(ctx context.Context, run string, opened, ended <-chan struct{}) (e Evidence, err error) {
	config, err := pgx.ParseConfig("sslmode=disable")
	if err != nil {
		return e, err
	}
	// The environment of this program must not change anything.
	config.Host, config.Port, config.User, config.Password, config.Database = run, replayPort, s.User, "", "template1"
	config.Fallbacks = nil
	config.RuntimeParams = map[string]string{"search_path": "pg_catalog", "application_name": "restore"}
	pause := 10 * time.Second
	for {
		select {
		case <-ctx.Done():
			return e, ctx.Err()
		case <-ended:
			return e, errEnded
		case <-opened:
			opened, pause = nil, 100*time.Millisecond
		case <-time.After(pause):
		}
		c, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			defer c.Close(context.Background())
			return answers(ctx, c)
		}
		var refused *pgconn.PgError
		if errors.As(err, &refused) && refused.Code != "57P03" { // cannot_connect_now
			return e, err
		}
	}
}

func answers(ctx context.Context, c *pgx.Conn) (e Evidence, err error) {
	var id, file, target string
	var last *time.Time
	var subscriptions int
	if err := c.QueryRow(ctx, question).Scan(&id, &e.Promoted, &file, &target, &e.TargetTimeline, &last, &subscriptions); err != nil {
		return e, err
	}
	now, err := parseSegment(file)
	if err != nil {
		return e, err
	}
	e.Timeline, e.Subscriptions = now.timeline, &subscriptions
	if last != nil {
		e.LastCommit = *last
	}
	if target != "" {
		if e.TargetTime, err = time.Parse(postgresTime, target); err != nil {
			return e, err
		}
	}
	e.SystemID, err = strconv.ParseUint(id, 10, 64)
	return e, err
}

// control reads the control file, and changes nothing.
func (s Private) control(ctx context.Context, folder string) (map[string]string, error) {
	cmd := s.Tool.Command(ctx, "pg_controldata", "-D", folder)
	cmd.Env = append(cmd.Env, "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("pg_controldata: %w", err)
	}
	values := map[string]string{}
	for line := range strings.Lines(string(out)) {
		if strings.HasPrefix(line, "WARNING") {
			return nil, errors.New("pg_controldata: the control file is damaged")
		}
		name, value, _ := strings.Cut(line, ":")
		values[name] = strings.TrimSpace(value)
	}
	return values, nil
}

var (
	_ Tool       = Backrest{}
	_ Postgres   = Private{}
	_ Repository = Catalog{}
)
