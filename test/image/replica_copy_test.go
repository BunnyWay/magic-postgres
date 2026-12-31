package image

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/BunnyWay/magic-postgres/test/check"
	"github.com/BunnyWay/magic-postgres/test/docker"
	"github.com/BunnyWay/magic-postgres/test/s3"
	"github.com/BunnyWay/magic-postgres/test/writer"
)

const (
	// replicaHost is the number of the replica in the network of a test.
	replicaHost  = 3
	copyStarts   = "INFO MP515"
	copyRuns     = "INFO MP516"
	copyEnds     = "INFO MP517"
	replicaReady = "INFO MP520"
	copyLimit    = 2 * time.Minute
)

// primaryEnv are the settings of a primary that permits the replica.
func (n *internet) primaryEnv(more ...string) map[string]string {
	return with(normal, append([]string{"ALLOWED_IPS", n.list() + "," + n.Four(replicaHost) + "," + n.Four(replicaHost+1), "REPLICA_PASSWORD", replicaPassword}, more...)...)
}

// replicaEnv are the only settings that a replica needs.
func (n *internet) replicaEnv(more ...string) map[string]string {
	return with(map[string]string{"REPLICA_OF": n.host(), "REPLICA_PASSWORD": replicaPassword}, more...)
}

// follow starts a replica of a primary, and waits for its ready message.
func (n *internet) follow(p *Database, o Options) *Database {
	n.t.Helper()
	r := Run(n.t, o)
	n.Join(r.Container, replicaHost)
	r.of(p)
	return r
}

// of waits for the ready message, and then connects with the login of the primary.
func (d *Database) of(p *Database) {
	d.t.Helper()
	waitFor(d.t, d, replicaReady, 1, copyLimit)
	d.User, d.Password, d.Name = p.User, p.Password, p.Name
	d.Wait()
}

// caughtUp waits until the replica has everything that the primary has now.
func caughtUp(t *testing.T, p, r *Database) {
	t.Helper()
	end := p.Query("select pg_current_wal_lsn()::text")
	for deadline := time.Now().Add(time.Minute); r.Query("select (pg_last_wal_replay_lsn() >= '"+end+"'::pg_lsn)::text") != "true"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the replica does not follow the primary")
		}
	}
}

// attached waits until the replica uses its slot. It can accept reads before.
func attached(t *testing.T, p *Database) {
	t.Helper()
	const streams = `select count(*)::text from pg_replication_slots s join pg_stat_replication r on r.pid = s.active_pid
		where s.slot_name = '` + replicaRole + `' and r.state = 'streaming'`
	for deadline := time.Now().Add(30 * time.Second); p.Query(streams) != "1"; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the replica does not use its slot")
		}
	}
}

// writeWith runs a statement with a value for default_transaction_read_only. The
// value counts from the next transaction, so it is a statement of its own.
func writeWith(t *testing.T, d *Database, setting, statement string) error {
	t.Helper()
	c, err := pgx.Connect(t.Context(), d.Inside())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	if _, err := c.Exec(t.Context(), "set default_transaction_read_only = "+setting); err != nil {
		t.Fatal(err)
	}
	_, err = c.Exec(t.Context(), statement)
	return err
}

// hasRows stops the writer, and finds each confirmed row on the replica.
func hasRows(t *testing.T, p, r *Database, w *writer.Writer) {
	t.Helper()
	w.Stop()
	caughtUp(t, p, r)
	c, err := pgx.Connect(t.Context(), r.Inside())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(t.Context())
	problems, err := w.Verify(t.Context(), c)
	if err != nil || len(problems) > 0 || w.Confirmed() == 0 {
		t.Errorf("%d confirmed rows, but the replica has: %v %v", w.Confirmed(), problems, err)
	}
	if w.Longest() > 10*time.Second {
		t.Errorf("a write on the primary needed %s", w.Longest())
	}
}

// writesOn waits for new confirmed rows of the primary.
func writesOn(t *testing.T, w *writer.Writer) {
	t.Helper()
	before := w.Confirmed()
	for deadline := time.Now().Add(20 * time.Second); w.Confirmed() < before+10; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the primary does not accept writes")
		}
	}
}

// noPassword finds the replication password in a place that others can read.
func noPassword(t *testing.T, r *Database, when string) {
	t.Helper()
	status, _ := console(r, "status")
	lines, err := r.ExecRoot("sh", "-c", `for f in /proc/[0-9]*/cmdline; do tr '\0' ' ' < "$f" 2>/dev/null; echo; done; true`)
	if err != nil || !strings.Contains(lines, "magic-postgres") {
		t.Fatalf("%s: no list of the processes: %v %s", when, err, lines)
	}
	// The name of a file with the password comes back, and never its content.
	files, err := r.ExecRoot("grep", "-rlF", replicaPassword, "--exclude-dir=proc", "--exclude-dir=sys", "--exclude-dir=dev", "/")
	if err != nil || files != "/run/magic-postgres/replica.pass" {
		t.Errorf("%s: the files with the password are %q %v", when, files, err)
	}
	for name, text := range map[string]string{"log": r.Logs(), "status": status, "process list": lines} {
		if strings.Contains(text, replicaPassword) {
			t.Errorf("%s: the password is in the %s", when, name)
		}
	}
}

// TestReplicaCopy has two containers of the image. The replica has two settings
// and an empty volume.
func TestReplicaCopy(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	hooks := docker.NewPublicNetwork(t)
	hook := receive(t, hooks)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	p.Query("create sequence numbers")
	w, err := writer.Start(t.Context(), p.Inside())
	if err != nil {
		t.Fatal(err)
	}
	defer w.Stop()
	writesOn(t, w)

	volume := docker.Volume(t)
	r := Run(t, Options{Volume: volume, Files: map[string][]byte{"/trust.pem": hook.ca},
		Env: n.replicaEnv("WEBHOOK_URL", hook.url, "SSL_CERT_FILE", "/trust.pem")})
	// Without the network, the replica waits, and then tries again.
	waitFor(t, r, "WARNING MP513", 1, time.Minute)
	hooks.Join(r.Container, 2)
	n.Join(r.Container, replicaHost)
	r.of(p)
	hook.wait(t, "start_waits database_ready", 30*time.Second)
	writesOn(t, w)
	log := r.Logs()
	contains(t, log, copyStarts, copyEnds, replicaReady)
	for _, text := range []string{"MP102", "MP104", "MP201", "MP202", "MP401", "MP512", "HINT:"} {
		if strings.Contains(log, text) {
			t.Errorf("the log of the replica has %s", text)
		}
	}
	if connectionText.MatchString(log) {
		t.Error("the log has a generated password")
	}
	noPassword(t, r, "after the copy")
	if text := r.Query("show primary_conninfo"); strings.Contains(text, replicaPassword) || !strings.Contains(text, "channel_binding=require") || !strings.Contains(text, "sslmode=require") {
		t.Errorf("the connection to the primary is %q", text)
	}
	hook.lock.Lock()
	if strings.Contains(hook.text, replicaPassword) || strings.Contains(hook.text, n.host()) {
		t.Error("an event has the password or the address")
	}
	hook.lock.Unlock()

	const readOnly = "25006"
	for _, statement := range []string{
		"insert into " + writer.Table + " values (-1, 'x')", "update " + writer.Table + " set content = 'x'", "delete from " + writer.Table,
		"truncate " + writer.Table, "create table other (n int)", "create role other", "select nextval('numbers')",
	} {
		// Without our setting, the standby mode alone refuses the write.
		for _, setting := range []string{"on", "off"} {
			if err := writeWith(t, r, setting, statement); err == nil || !strings.Contains(err.Error(), readOnly) {
				t.Errorf("%s with %s: %v, want the code %s", statement, setting, err, readOnly)
			}
		}
	}
	if r.Query("select pg_is_in_recovery()::text") != "true" || r.Query("select (count(*) > 0)::text from "+writer.Table) != "true" {
		t.Error("the replica gives no rows")
	}
	status, good := console(r, "status")
	if !good || !strings.Contains(status, "read-only replica") || strings.Contains(status, "you lose all data") || strings.Contains(status, "Retained WAL") {
		t.Errorf("the status is:\n%s", status)
	}
	// Nobody copies the data from a replica, also with the correct password.
	out, err := replication(r.Container, "127.0.0.1", replicaRole, replicaPassword, "disable", identify)
	fails(t, "replication from the replica", "pg_hba.conf", out, err)
	out, err = from(r.Container, &Database{User: replicaRole, Name: r.Name}, "127.0.0.1", replicaPassword, "sslmode=disable")
	fails(t, "session on the replica", "pg_hba.conf", out, err)

	// The next starts continue with the same copy, also after a crash.
	for i, stop := range []func(){r.Stop, r.Kill} {
		stop()
		writesOn(t, w)
		r.RestartNoWait()
		waitFor(t, r, replicaReady, i+2, time.Minute)
		r.Wait()
		checkStandby(t, r)
	}
	if got := strings.Count(r.Logs(), copyStarts); got != 1 {
		t.Errorf("the replica made %d copies", got)
	}
	writesOn(t, w)
	hasRows(t, p, r, w)
	StandardCheck(t, p, w)
}

// relay sends a connection to the primary, and limits the bytes that come back.
type relay struct {
	port int
	lock sync.Mutex
	next time.Time
	// rate is in bytes for each second.
	rate int
	// only is the number of the one slow connection. Zero means all of them.
	only     int
	listener net.Listener
	open     []net.Conn
	// held keeps the connections to the primary, until it is closed.
	held chan struct{}
}

func newRelay(t *testing.T, target string, rate int) *relay {
	t.Helper()
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	r := &relay{port: listener.Addr().(*net.TCPAddr).Port, rate: rate, listener: listener}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			r.lock.Lock()
			r.open = append(r.open, client)
			number := len(r.open)
			r.lock.Unlock()
			go r.serve(client, target, number)
		}
	}()
	return r
}

func (r *relay) serve(client net.Conn, target string, number int) {
	defer client.Close()
	primary, err := net.Dial("tcp", target)
	if err != nil {
		return
	}
	end := func() {
		r.lock.Lock()
		held := r.held
		r.lock.Unlock()
		if held != nil {
			<-held
		}
		primary.Close()
	}
	defer end()
	go func() {
		io.Copy(primary, client)
		end()
	}()
	part := make([]byte, 16<<10)
	for {
		n, err := primary.Read(part)
		r.wait(n, number)
		if _, bad := client.Write(part[:n]); err != nil || bad != nil {
			return
		}
	}
}

// wait shares the rate between all slow connections.
func (r *relay) wait(n, number int) {
	r.lock.Lock()
	if r.only != 0 && r.only != number {
		r.lock.Unlock()
		return
	}
	if now := time.Now(); r.next.Before(now) {
		r.next = now
	}
	r.next = r.next.Add(time.Duration(n) * time.Second / time.Duration(r.rate))
	until := r.next
	r.lock.Unlock()
	time.Sleep(time.Until(until))
}

// fast is a rate without an effect.
const fast = 1 << 40

// lift ends the limit.
func (r *relay) lift() {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.rate = fast
}

// hold makes the end of a client silent: the primary does not see it before the
// release. A computer that disappears looks the same.
func (r *relay) hold() (release func()) {
	held := make(chan struct{})
	r.lock.Lock()
	defer r.lock.Unlock()
	r.held = held
	return sync.OnceFunc(func() {
		r.lock.Lock()
		r.held = nil
		r.lock.Unlock()
		close(held)
	})
}

// anyone permits each address of Docker, because a relay hides the real one.
const anyone = "10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16"

// through starts a relay to a primary, and returns the settings of its replica.
func through(t *testing.T, p *Database, rate int) (*relay, map[string]string) {
	t.Helper()
	address, err := p.Address()
	if err != nil {
		t.Fatal(err)
	}
	r := newRelay(t, address, rate)
	return r, map[string]string{"REPLICA_OF": fmt.Sprintf("host.docker.internal:%d", r.port), "REPLICA_PASSWORD": replicaPassword}
}

// copying waits until a copy has files of the database.
func copying(t *testing.T, r *Database, times int) {
	t.Helper()
	waitFor(t, r, copyStarts, times, time.Minute)
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if _, err := r.ExecRoot("test", "-e", Root+"/19/docker.replica/data/base"); err == nil {
			return
		}
		if time.Now().After(deadline) || r.Stopped() {
			t.Fatal("no file arrives")
		}
	}
}

// noCopy expects no file of a replica on the volume. The empty folder above
// PGDATA can stay.
func noCopy(t *testing.T, volume, when string) {
	t.Helper()
	image, _ := build(t)
	if out := docker.Shell(t, image, volume, Root, "find . -name '*.replica*'"); out != "" {
		t.Errorf("%s, the volume has:\n%s", when, out)
	}
}

// TestReplicaCopyProgress slows the copy down to about two minutes. The primary
// sends the first size only after the buffers of the network are full. So its
// database is much larger than these buffers.
func TestReplicaCopyProgress(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	p := Start(t, Options{Volume: docker.Volume(t), Env: with(normal, "ALLOWED_IPS", anyone, "REPLICA_PASSWORD", replicaPassword)})
	p.Query("create table large as select n, md5(n::text) from generate_series(1, 1000000) n")
	// Otherwise the first cleanup of the table writes changes during the copy.
	p.Query("vacuum (freeze, analyze) large")
	size, err := strconv.Atoi(p.Query("select sum(pg_database_size(oid))::text from pg_database"))
	if err != nil {
		t.Fatal(err)
	}
	_, env := through(t, p, size/110)
	r := Run(t, Options{Volume: docker.Volume(t), Env: env})
	waitFor(t, r, copyStarts, 1, time.Minute)
	begin := time.Now()
	last, seen, looked := begin, 0, false
	for deadline := begin.Add(5 * time.Minute); !strings.Contains(r.Logs(), copyEnds); time.Sleep(200 * time.Millisecond) {
		if count := strings.Count(r.Logs(), copyRuns); count > seen {
			last, seen = time.Now(), count
		}
		if silent := time.Since(last); silent > time.Minute {
			t.Fatalf("the log is silent for %s", silent)
		}
		if seen > 0 && !looked {
			looked = true
			lines, err := r.ExecRoot("sh", "-c", `cat /proc/[0-9]*/cmdline | tr '\0' ' '`)
			if err != nil && lines == "" || !strings.Contains(lines, "pg_basebackup") {
				t.Errorf("the copy program does not run: %v", err)
			}
			noPassword(t, r, "during the copy")
		}
		if time.Now().After(deadline) || r.Stopped() {
			t.Fatal("the copy does not end")
		}
	}
	if took := time.Since(begin); took < time.Minute || !looked {
		t.Fatalf("the copy needed only %s", took)
	}
	var sizes []int
	for _, m := range regexp.MustCompile(`The volume has (\d+) of about (\d+) MB\.`).FindAllStringSubmatch(r.Logs(), -1) {
		done, _ := strconv.Atoi(m[1])
		sizes = append(sizes, done)
	}
	t.Logf("the log shows the sizes %v", sizes)
	if len(sizes) < 2 || !slices.IsSorted(sizes) || sizes[0] == sizes[len(sizes)-1] {
		t.Error("the log does not show how the copy grows")
		logCopyProgress(t, r)
	}
	r.of(p)
}

// logCopyProgress uses Docker times because a poll can see several messages at once.
func logCopyProgress(t *testing.T, r *Database) {
	out, err := exec.Command("docker", "logs", "--timestamps", r.ID).CombinedOutput()
	if err != nil {
		t.Error(err)
		return
	}
	var start time.Time
	var detail bool
	for line := range strings.Lines(string(out)) {
		stamp, text, _ := strings.Cut(line, " ")
		if !detail && !strings.Contains(text, copyStarts) && !strings.Contains(text, copyRuns) {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(text, copyStarts) {
			start = at
			continue
		}
		t.Logf("%s after the copy starts: %s", at.Sub(start), text)
		detail = strings.Contains(text, copyRuns)
	}
}

// cut ends all connections, and accepts no new ones.
func (r *relay) cut() {
	r.lock.Lock()
	defer r.lock.Unlock()
	r.listener.Close()
	for _, c := range r.open {
		c.Close()
	}
}

// TestReplicaCopyStops breaks one copy, and then starts a second replica. None
// of them leaves a file on the volume.
func TestReplicaCopyStops(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv("ALLOWED_IPS", anyone)})
	n.Join(p.Container, serverHost)
	slow, env := through(t, p, 200<<10)
	volume := docker.Volume(t)
	r := Run(t, Options{Volume: volume, Env: env})
	copying(t, r, 1)
	slow.cut()
	if code := r.Container.Wait(30 * time.Second); code != 1 {
		t.Errorf("after a failure, the exit code is %d", code)
	}
	contains(t, r.Logs(), "ERROR MP518", `"event":"start_failed","code":"MP518"`)
	noCopy(t, volume, "after a failure")

	// The same volume then gives a good replica. The slot of the broken copy is
	// no obstacle.
	good := Run(t, Options{Volume: volume, Env: n.replicaEnv()})
	n.Join(good.Container, replicaHost)
	good.of(p)
	attached(t, p)

	second := docker.Volume(t)
	before := Snapshot(t, second)
	other := Run(t, Options{Volume: second, Env: n.replicaEnv()})
	n.Join(other.Container, replicaHost+1)
	if code := other.Container.Wait(time.Minute); code != 1 {
		t.Errorf("the exit code of the second replica is %d", code)
	}
	contains(t, other.Logs(), "REFUSED MP514", "start_refused")
	if after := Snapshot(t, second); after != before {
		t.Errorf("the volume of the second replica changed:\n%s", after)
	}
	p.Query("create table later as select 1 as n")
	caughtUp(t, p, good)
}

// TestReplicaOfRestoredPrimary has a primary whose volume has a recovery target,
// and commands that a standby runs. The replica uses none of them.
func TestReplicaOfRestoredPrimary(t *testing.T) {
	s := S3(t)
	t.Parallel()
	n := newInternet(t)
	env := n.primaryEnv("BACKUP_INTERVAL", "5s", "BUNNYNET_MC_APPID", "app-1")
	first := Start(t, Options{S3: s, Volume: docker.Volume(t), Env: env})
	waitFor(t, first, fullDone, 1, time.Minute)
	first.Query("create table kept as select 7 as n")
	time.Sleep(time.Second)
	moment := now(first)
	first.Query("create table later as select 1 as n")
	lose(t, first)
	p := Start(t, approved(t, Options{S3: s, Volume: docker.Volume(t), Env: with(env, "RESTORE_TO", moment)}))
	n.Join(p.Container, serverHost)
	const saved = "select count(*)::text from pg_file_settings where name in ('restore_command', 'recovery_target_time') and sourcefile like '%/postgresql.auto.conf'"
	if p.Query(saved) != "2" {
		t.Fatal("the restored primary has no settings of a recovery, so the test proves nothing")
	}
	p.Query("alter system set archive_cleanup_command = 'touch /tmp/cleanup'")
	p.Query("alter system set recovery_end_command = 'touch /tmp/end'")
	r := n.follow(p, Options{Volume: docker.Volume(t), S3: noRequest(t), Env: n.replicaEnv("BACKUPS", "off")})
	if got := r.Query("select current_setting('restore_command') || current_setting('recovery_target_time') || current_setting('archive_cleanup_command') || current_setting('recovery_end_command')"); got != "" {
		t.Errorf("the replica has %q", got)
	}
	p.Query("insert into kept values (8)")
	caughtUp(t, p, r)
	if r.Query("select string_agg(n::text, ' ' order by n) from kept") != "7 8" || r.Query("select pg_is_in_recovery()::text") != "true" {
		t.Error("the replica does not follow the restored primary")
	}
	// A standby runs the cleanup after its own checkpoint, if it has one of the primary.
	p.Query("checkpoint")
	caughtUp(t, p, r)
	r.Query("checkpoint")
	if _, err := r.ExecRoot("test", "!", "-e", "/tmp/cleanup"); err != nil {
		t.Error("the replica runs the cleanup command of the primary")
	}
	// The recovery target of the primary is in the past. No start may end there.
	for i, stop := range []func(){r.Stop, r.Kill} {
		stop()
		p.Query(fmt.Sprintf("insert into kept values (%d)", 9+i))
		r.RestartNoWait()
		waitFor(t, r, replicaReady, i+2, time.Minute)
		r.Wait()
		caughtUp(t, p, r)
		if r.Query("select max(n)::text || pg_is_in_recovery() from kept") != fmt.Sprintf("%dtrue", 9+i) {
			t.Error("after a new start, the replica does not follow the restored primary")
		}
	}
}

// noRequest is a stand-in for S3 that fails the test if anybody asks it.
func noRequest(t *testing.T) *s3.Server {
	t.Helper()
	s := S3(t)
	var lock sync.Mutex
	var asked []string
	s.SetFaults(s3.Fault{Match: func(q *http.Request) bool {
		lock.Lock()
		defer lock.Unlock()
		asked = append(asked, q.Method+" "+q.URL.Path)
		return false
	}})
	t.Cleanup(func() {
		lock.Lock()
		defer lock.Unlock()
		if len(asked) > 0 {
			t.Errorf("the replica asks S3: %v", asked)
		}
	})
	return s
}

// TestReplicaJobsAndBackups has a primary with a job, with backups, and with a
// clock that jumps by days. The replica could reach S3, but never asks.
func TestReplicaJobsAndBackups(t *testing.T) {
	s := S3(t)
	t.Parallel()
	n := newInternet(t)
	c := newCalendar(t, s, 6, "", "ALLOWED_IPS", n.list()+","+n.Four(replicaHost), "REPLICA_PASSWORD", replicaPassword)
	n.Join(c.Container, serverHost)
	c.Query("create extension pg_cron")
	scheduleJob(c.Database)
	jobRuns(t, c.Database)

	r := n.follow(c.Database, Options{Volume: docker.Volume(t), S3: noRequest(t), Env: n.replicaEnv("BACKUPS", "off")})
	attached(t, c.Database)
	out, good := console(r, "backup now")
	if good || !strings.Contains(out, "read-only replica") || !strings.Contains(out, "on the primary") {
		t.Errorf("a backup of the replica gives %v:\n%s", good, out)
	}

	deleted := false
	for day := 2; day <= 20 && !deleted; day += 2 {
		codes, text := c.to(day)
		if codes != "MP308" && codes != "MP308 MP317" {
			t.Fatalf("day %d: %s", day, text)
		}
		deleted = codes != "MP308"
	}
	if !deleted {
		t.Error("the primary deletes no old backup")
	}
	jobRuns(t, c.Database)
	caughtUp(t, c.Database, r)
	if got, want := r.Query("select max(day)::text from days"), fmt.Sprint(c.days); got != want {
		t.Errorf("the replica has day %s, want %s", got, want)
	}
	// The replica gets the rows of the job, but starts none.
	if r.Query("select (count(*) > 0)::text from runs") != "true" || r.Query("show cron.launch_active_jobs") != "off" || strings.Contains(r.Logs(), "cron job") {
		t.Errorf("a job can run on the replica:\n%s", r.Logs())
	}
	if !strings.Contains(c.Logs(), "cron job") {
		t.Error("the log of the primary has no job, so the look at the replica proves nothing")
	}
	if r.Query("show archive_mode") != "off" || r.Query("show restore_command") != "" {
		t.Error("the replica can use S3")
	}
}

// TestReplicaAdministrator has a primary with its own POSTGRES_USER.
func TestReplicaAdministrator(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	n := newInternet(t)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv("POSTGRES_USER", "owner", "POSTGRES_DB", "shop")})
	n.Join(p.Container, serverHost)
	p.Query("create table kept as select 7 as n")
	volume := docker.Volume(t)
	r := Run(t, Options{Volume: volume, Env: n.replicaEnv()})
	n.Join(r.Container, replicaHost)
	if code := r.Container.Wait(copyLimit); code != 1 {
		t.Errorf("exit code %d", code)
	}
	contains(t, r.Logs(), copyEnds, "ERROR MP521: POSTGRES_USER", "The complete copy stays on the volume.", `"event":"start_failed"`)
	if strings.Contains(r.Logs(), replicaReady) {
		t.Error("the replica starts")
	}
	again := Run(t, Options{Volume: volume, Env: n.replicaEnv("POSTGRES_USER", "owner", "POSTGRES_PASSWORD", "no-effect-here", "POSTGRES_DB", "other")})
	n.Join(again.Container, replicaHost+1)
	waitFor(t, again, replicaReady, 1, copyLimit)
	contains(t, again.Logs(), "WARNING MP512", "- POSTGRES_PASSWORD", "- POSTGRES_DB")
	if strings.Contains(again.Logs(), copyStarts) {
		t.Error("the second start copies again")
	}
	again.User, again.Password, again.Name = "owner", Password, "shop"
	again.Wait()
	if got := again.Query("select n::text from kept"); got != "7" {
		t.Errorf("the replica has %q", got)
	}
	if err := inPod(again, "no-effect-here", ""); err == nil {
		t.Error("the replica takes its own password")
	}

	// Another program opens the copy for writes and puts the signal back.
	again.Stop()
	image, _ := build(t)
	docker.Shell(t, image, volume, Root, `
		mkdir -p /run/magic-postgres
		touch /run/magic-postgres/replica.conf
		cd 19/docker.replica/data
		rm standby.signal
		gosu postgres pg_ctl -D "$PWD" -w -o "-c listen_addresses=''" start
		gosu postgres pg_ctl -D "$PWD" -w -m fast stop
		gosu postgres touch standby.signal`)
	again.Container.Restart()
	if code := again.Container.Wait(time.Minute); code != 1 {
		t.Errorf("after a writable start, the exit code is %d", code)
	}
	contains(t, again.Logs(), "REFUSED MP511", "ran without its primary")
}

// checkStandby tries a write after the session turns off the read-only default.
func checkStandby(t *testing.T, r *Database) {
	t.Helper()
	if err := writeWith(t, r, "off", "create table forbidden(n int)"); err == nil || !strings.Contains(err.Error(), "25006") {
		t.Fatalf("the replica gives %v, want the read-only error 25006", err)
	}
}

func TestReplicaPromotion(t *testing.T) {
	s := S3(t)
	t.Parallel()
	n := newInternet(t)
	hooks := docker.NewPublicNetwork(t)
	hook := receive(t, hooks)
	p := Start(t, Options{Volume: docker.Volume(t), Env: n.primaryEnv()})
	n.Join(p.Container, serverHost)
	if err := check.PrepareExtensions(t.Context(), p.Inside(), "pg_cron"); err != nil {
		t.Fatal(err)
	}
	scheduleJob(p)
	jobRuns(t, p)

	volume := docker.Volume(t)
	r := n.follow(p, Options{Volume: volume, Env: n.replicaEnv()})
	attached(t, p)
	p.Stop()
	checkStandby(t, r)
	r.Stop()
	before := Snapshot(t, volume)
	without := n.replicaEnv()
	delete(without, "REPLICA_OF")
	contains(t, Refused(t, Options{Volume: volume, Env: without}), "REFUSED MP511", "REPLICA_OF has no value")
	approval := n.replicaEnv("RESTORE_APPROVAL", "app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	contains(t, Refused(t, Options{Volume: volume, Env: approval}), "REFUSED MP509", "RESTORE_APPROVAL")
	if Snapshot(t, volume) != before {
		t.Fatal("a refusal changes the replica volume")
	}

	// Start without the primary. The replica has a job and access to the S3 stand-in.
	r = Run(t, Options{Volume: volume, S3: s, Files: map[string][]byte{"/trust.pem": append(s.CA, hook.ca...)},
		Env: n.replicaEnv("BACKUPS", "off", "WEBHOOK_URL", hook.url, "SSL_CERT_FILE", "/trust.pem")})
	hooks.Join(r.Container, 2)
	n.Join(r.Container, replicaHost+1)
	r.of(p)
	checkStandby(t, r)
	p.Restart()
	attached(t, p)
	jobRuns(t, p)
	caughtUp(t, p, r)
	if r.Query("show cron.launch_active_jobs") != "off" || r.Query("show archive_mode") != "off" {
		t.Fatal("the replica permits jobs or archiving")
	}
	// The connection can end before pg_promote returns. The log proves the request.
	_, _ = ask(t.Context(), r.Inside(), "select pg_promote(false)")
	if code := r.Container.Wait(10 * time.Second); code != 1 {
		t.Fatalf("after promotion, the exit code is %d", code)
	}
	log := r.Logs()
	contains(t, log, "received promote request", "received immediate shutdown request", "ERROR MP522",
		`"event":"replica_stopped","code":"MP522"`, "new replica app")
	hook.wait(t, "replica_disconnected replica_stopped", 5*time.Second)
	hook.lock.Lock()
	if hook.bodies[1]["code"] != "MP522" {
		t.Errorf("the event is %v", hook.bodies[1])
	}
	hook.lock.Unlock()
	if strings.Contains(log, "cron job") || strings.Contains(log, fullDone) || len(s.Objects()) != 0 {
		t.Error("the replica runs a job or makes a backup")
	}
	before = Snapshot(t, volume)
	for range 2 {
		log := Refused(t, Options{Volume: volume, Env: n.replicaEnv()})
		contains(t, log, "REFUSED MP511", "standby.signal is missing")
		if strings.Contains(log, replicaReady) || Snapshot(t, volume) != before {
			t.Fatal("the image starts or changes the promoted replica")
		}
	}
	jobRuns(t, p)
	StandardCheck(t, p, nil)
}

// TestReplicaRefusals has each wrong combination of the settings, and the two
// volumes that do not match them.
func TestReplicaRefusals(t *testing.T) {
	docker.Need(t)
	t.Parallel()
	image, _ := build(t)
	old := docker.Volume(t)
	Start(t, Options{Volume: old}).Stop()
	// Each case has its own volume, because the cases run at the same time.
	incomplete := func(more string) string {
		volume := docker.Volume(t)
		docker.Shell(t, image, volume, Root, more+stoppedCopy)
		return volume
	}
	of := map[string]string{"REPLICA_OF": "192.0.2.1", "REPLICA_PASSWORD": replicaPassword}
	for name, c := range map[string]struct {
		volume, code string
		env          map[string]string
		texts        []string
	}{
		"backups": {"", "MP508", with(of, "S3_ENDPOINT", "de-s3.storage.bunnycdn.com", "S3_BUCKET", "test-zone", "S3_SECRET_KEY", "test-secret-key", "BACKUP_NAME", "shop"),
			[]string{"Only the primary makes backups"}},
		"restore from":           {"", "MP509", with(of, "RESTORE_FROM", "shop"), []string{"RESTORE_FROM"}},
		"restore to":             {"", "MP509", with(of, "RESTORE_TO", "2025-01-31T10:00:00Z"), []string{"RESTORE_TO"}},
		"approval":               {"", "MP509", with(of, "RESTORE_APPROVAL", "app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ"), []string{"RESTORE_APPROVAL"}},
		"no password":            {"", "MP510", map[string]string{"REPLICA_OF": "192.0.2.1"}, []string{"REPLICA_PASSWORD has none"}},
		"other database":         {old, "MP511", of, []string{"a database that is not a replica"}},
		"copy with other files":  {incomplete("mkdir -p 19/docker.replica/mine; "), "MP511", of, []string{"not complete"}},
		"replica, no REPLICA_OF": {incomplete(""), "MP511", normal, []string{"REPLICA_OF has no value"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if c.volume == "" {
				c.volume = docker.Volume(t)
			}
			before := Snapshot(t, c.volume)
			hooks := docker.NewPublicNetwork(t)
			hook := receive(t, hooks)
			d := Run(t, Options{Volume: c.volume, Files: map[string][]byte{"/trust.pem": hook.ca},
				Env: with(c.env, "WEBHOOK_URL", hook.url, "SSL_CERT_FILE", "/trust.pem")})
			d.Container.Wait(20 * time.Second)
			// A container that ends at once gets its network before the second start.
			hooks.Join(d.Container, 2)
			d.Container.Restart()
			if code := d.Container.Wait(20 * time.Second); code != 1 {
				t.Errorf("exit code %d", code)
			}
			contains(t, d.Logs(), append(c.texts, "REFUSED "+c.code, "The existing data did not change.")...)
			hook.wait(t, "start_refused", 5*time.Second)
			hook.lock.Lock()
			defer hook.lock.Unlock()
			if hook.bodies[0]["code"] != c.code || strings.Contains(hook.text+d.Logs(), replicaPassword) {
				t.Errorf("the event is %v", hook.bodies[0])
			}
			if after := Snapshot(t, c.volume); after != before {
				t.Errorf("the volume changed.\nbefore:\n%.2000s\nafter:\n%.2000s", before, after)
			}
		})
	}
}
