package host

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// SkipSlow skips a slow test in short mode, except with DRILL_TESTS=1.
func SkipSlow(t *testing.T) {
	t.Helper()
	if testing.Short() && os.Getenv("DRILL_TESTS") != "1" {
		t.Skip("slow: set DRILL_TESTS=1")
	}
}

// pod is a folder that looks like the container for job.sh.
type pod struct {
	*testing.T
	dir string
	// floor is empty in the runs without a floor.
	floor string
}

// newPod has the real job.sh. The text is the program that it starts: psql, and also
// recover.sh.
func newPod(t *testing.T, program string) pod {
	t.Helper()
	p := pod{T: t, dir: t.TempDir()}
	program = "#!/bin/bash\ncd " + p.dir + "; echo x >>count\n" + program + "\n"
	for name, text := range map[string]string{"job.sh": string(jobFile), "parts.sh": string(partsFile), "recover.sh": program, "psql": program} {
		if err := os.WriteFile(filepath.Join(p.dir, name), []byte(text), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// run is one short connection. After its end, everything in its group gets SIGKILL,
// like after a closed connection.
func (p pod) run(args string) (string, int) {
	p.Helper()
	cmd := exec.Command("/bin/bash", append([]string{filepath.Join(p.dir, "job.sh")}, strings.Fields(args)...)...)
	cmd.Env = []string{"PATH=" + p.dir + ":/usr/bin:/bin", "DRILL_JOBS=" + filepath.Join(p.dir, "jobs"), "DRILL_S3_READ_KEY=hunter2"}
	if p.floor != "" {
		cmd.Env = append(cmd.Env, "DRILL_FLOOR="+p.floor)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	begin := time.Now()
	out, err := cmd.Output()
	syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		p.Fatal(err)
	}
	if time.Since(begin) > 20*time.Second {
		p.Errorf("%s was not short", args)
	}
	return string(out), cmd.ProcessState.ExitCode()
}

func (p pod) good(args, want string) {
	p.Helper()
	if out, code := p.run(args); code != 0 || !regexp.MustCompile(`^(?:`+want+`)\z`).MatchString(out) {
		p.Fatalf("%s: %d %q", args, code, out)
	}
}

func (p pod) bad(args string) {
	p.Helper()
	if out, code := p.run(args); code == 0 || out != "" {
		p.Errorf("%s: %d %q", args, code, out)
	}
}

// end waits for the end of a job.
func (p pod) end(name string) string {
	p.Helper()
	for limit := time.Now().Add(time.Minute); time.Now().Before(limit); time.Sleep(20 * time.Millisecond) {
		if out, _ := p.run("status " + name); out != "state=running\n" {
			return out
		}
	}
	p.Fatal("the job does not end")
	return ""
}

func (p pod) read(name string) string {
	text, _ := os.ReadFile(filepath.Join(p.dir, name))
	return string(text)
}

func (p pod) wait(name string) {
	p.Helper()
	for end := time.Now().Add(20 * time.Second); p.read(name) == ""; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			p.Fatal("no " + name)
		}
	}
}

// gone proves that the process in this file ended.
func (p pod) gone(name string) {
	p.Helper()
	pid, err := strconv.Atoi(strings.TrimSpace(p.read(name)))
	if err != nil || !dead(pid) {
		p.Errorf("%s: a process still runs: %v", name, err)
	}
}

func TestJobEnd(t *testing.T) {
	t.Parallel()
	p := newPod(t, `until [[ -e go ]]; do sleep 0.1; done; echo "args=$*"; echo hunter2 >&2`)
	p.good("status after-backup", "state=absent\n")
	p.bad("output after-backup")
	p.good("start after-backup 60", "state=started\n")
	p.good("status after-backup", "state=running\n")
	p.bad("output after-backup") // Not before the end.
	p.bad("start after-backup 60")
	if err := os.WriteFile(filepath.Join(p.dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	want := "args=-X -P pager=off -v VERBOSITY=verbose -U postgres -d postgres -f " + p.dir + "/after-backup.sql\n"
	if got := p.end("after-backup"); got != fmt.Sprintf("state=ended\nend=exit\ncode=0\nbytes=%d\nsum=%x\ncommand=psql -X -P pager=off -v VERBOSITY=verbose -U postgres -d postgres -f after-backup.sql\n", len(want), sha256.Sum256([]byte(want))) {
		t.Error(got)
	}
	p.good("output after-backup", regexp.QuoteMeta(want))
	before := p.end("after-backup")
	p.good("stop after-backup", "state=stopping\n")
	if got := p.end("after-backup"); got != before {
		t.Errorf("a late stop changed the result: %q", got)
	}
	p.bad("start after-backup 60")
	if p.read("count") != "x\n" {
		t.Errorf("starts: %q", p.read("count"))
	}

	p = newPod(t, "echo a; echo b >&2; exit 3")
	p.good("start after-backup 60", "state=started\n")
	if got := p.end("after-backup"); !strings.HasPrefix(got, "state=ended\nend=exit\ncode=3\n") {
		t.Error(got)
	}
	p.good("output after-backup", "a\nb\n")
}

func TestJobRestore(t *testing.T) {
	t.Parallel()
	p := newPod(t, `echo "$*"; env | grep ^DRILL_ | sort; echo reason=x >&2; exit 7`)
	p.good("start pitr 60 de-s3.storage.bunnycdn.com zone-1", "state=started\n")
	if got := p.end("pitr"); !strings.HasPrefix(got, "state=ended\nend=exit\ncode=7\n") {
		t.Error(got)
	}
	// The reason of a failure is in the output too.
	p.good("output pitr", regexp.QuoteMeta(fmt.Sprintf("pitr %s/manifest\nDRILL_BACKUP_NAME=drill\nDRILL_JOBS=%[1]s/jobs\nDRILL_LIMIT=600\n"+
		"DRILL_S3_BUCKET=zone-1\nDRILL_S3_ENDPOINT=de-s3.storage.bunnycdn.com\nDRILL_S3_READ_KEY=hunter2\nDRILL_SOURCE_STOPPED=yes\nreason=x\n", p.dir)))
	p.good("status latest", "state=absent\n")
	p.bad("start tail 50401")
	p.bad("start load 50401")
	p.bad("peak watch")
	p.bad("peak load")
}

// The program starts a child in its own process group, like recover.sh does.
const stuck = `timeout 60 sleep 60 & echo $! >child; echo $$ >parent; wait`

func TestJobStop(t *testing.T) {
	t.Parallel()
	p := newPod(t, stuck)
	p.good("start latest 60 de-s3.storage.bunnycdn.com z", "state=started\n")
	p.wait("parent")
	p.good("stop latest", "state=stopping\n")
	if got := p.end("latest"); !strings.HasPrefix(got, "state=ended\nend=stopped\n") {
		t.Error(got)
	}
	p.gone("child")
	p.gone("parent")
	p.bad("start latest 60 de-s3.storage.bunnycdn.com z")
}

func TestJobDeadline(t *testing.T) {
	SkipSlow(t)
	t.Parallel()
	p := newPod(t, stuck)
	p.good("start after-backup 1", "state=started\n")
	if got := p.end("after-backup"); !strings.HasPrefix(got, "state=ended\nend=deadline\n") {
		t.Error(got)
	}
	p.gone("child")
	p.gone("parent")
}

// TestJobIgnores has a program that ignores SIGTERM. Each look of job.sh is slow, like
// on a host with many processes. This must not make the 15 seconds longer.
func TestJobIgnores(t *testing.T) {
	if testing.Short() {
		t.Skip("15 seconds")
	}
	t.Parallel()
	p := newPod(t, "trap '' TERM; echo $$ >parent; while :; do sleep 1; done")
	slow := "#!/bin/bash\n[[ $1 != 0.2 ]] || set -- 1\nexec /usr/bin/sleep \"$@\"\n"
	if err := os.WriteFile(filepath.Join(p.dir, "sleep"), []byte(slow), 0o700); err != nil {
		t.Fatal(err)
	}
	begin := time.Now()
	p.good("start after-backup 1", "state=started\n")
	if got := p.end("after-backup"); !strings.HasPrefix(got, "state=ended\nend=deadline\ncode=137\n") {
		t.Error(got)
	}
	if took := time.Since(begin); took < 15*time.Second {
		t.Errorf("SIGKILL came too early: %s", took)
	}
	p.gone("parent")
}

// TestJobStopFirst is a start that arrives after its stop.
func TestJobStopFirst(t *testing.T) {
	t.Parallel()
	p := newPod(t, "")
	p.good("stop pitr", "state=stopping\n")
	p.bad("start pitr 60 de-s3.storage.bunnycdn.com z")
	p.good("status pitr", "state=lost\n")
	if p.read("count") != "" {
		t.Error("the job started")
	}
}

// TestJobKilled ends all processes of a job, like a restart of the container.
func TestJobKilled(t *testing.T) {
	t.Parallel()
	p := newPod(t, `echo "$PPID" >supervisor; echo $$ >parent; exec sleep 60`)
	p.good("start after-backup 60", "state=started\n")
	p.wait("parent")
	for _, name := range []string{"supervisor", "parent"} {
		p.good("status after-backup", "state=running\n")
		pid, _ := strconv.Atoi(strings.TrimSpace(p.read(name)))
		syscall.Kill(pid, syscall.SIGKILL)
	}
	if got := p.end("after-backup"); got != "state=lost\n" {
		t.Error(got)
	}
	p.bad("output after-backup")
	p.bad("start after-backup 60")
}

func TestJobOnce(t *testing.T) {
	t.Parallel()
	p := newPod(t, "sleep 0.3")
	var group sync.WaitGroup
	var started atomic.Int32
	for range 8 {
		group.Go(func() {
			if _, code := p.run("start after-backup 60"); code == 0 {
				started.Add(1)
			}
		})
	}
	group.Wait()
	p.end("after-backup")
	if started.Load() != 1 || p.read("count") != "x\n" {
		t.Errorf("%d starts, %q", started.Load(), p.read("count"))
	}
}

func TestJobArguments(t *testing.T) {
	t.Parallel()
	p := newPod(t, "")
	const s3 = " de-s3.storage.bunnycdn.com "
	for _, args := range []string{"", "start", "status", "status id", "status ../x", "status pitr x", "other pitr", "start after-backup", "start after-backup 0",
		"start after-backup 99999", "start after-backup 60 x", "start pitr 60", "start pitr 60" + s3, "start pitr 60 evil.example z", "start pitr 60" + s3 + "z x",
		"start pitr 60" + s3 + "--x", "start pitr 60" + s3 + "$(id)", "start other 60", "run after-backup 60"} {
		p.bad(args)
	}
	if p.read("count") != "" || p.read("jobs") != "" {
		t.Error("something started")
	}
	if _, err := os.Stat(filepath.Join(p.dir, "jobs")); !os.IsNotExist(err) {
		t.Error("a refused command made a folder")
	}
}

// TestJobFloor has more and fewer free bytes than the floor.
func TestJobFloor(t *testing.T) {
	SkipSlow(t)
	t.Parallel()
	p := newPod(t, stuck)
	p.floor = "999999999999999"
	p.good("start load 60", "state=started\n")
	if got := p.end("load"); !strings.HasPrefix(got, "state=ended\nend=space\n") {
		t.Error(got)
	}
	if p.read("child") != "" {
		p.gone("child")
		p.gone("parent")
	}
	p = newPod(t, "echo good")
	p.floor = "1"
	p.good("start load 60", "state=started\n")
	if got := p.end("load"); !strings.HasPrefix(got, "state=ended\nend=exit\ncode=0\n") {
		t.Error(got)
	}
	for _, floor := range []string{"x", "-1", "1 ", "01", "9999999999999999"} {
		p.floor = floor
		p.bad("start tail 60")
	}
}

// TestJobParts reads an output with 600 lines.
func TestJobParts(t *testing.T) {
	t.Parallel()
	p := newPod(t, "seq 600")
	p.bad("part tail 0")
	p.good("start tail 60", "state=started\n")
	p.end("tail")
	var all string
	for n := range 3 {
		out, code := p.run(fmt.Sprintf("part tail %d", n))
		if code != 0 {
			t.Fatal(code)
		}
		all += out
	}
	whole, _ := p.run("output tail")
	if all != whole || strings.Count(all, "\n") != 600 {
		t.Errorf("%d and %d bytes", len(all), len(whole))
	}
	p.good("part tail 09", "")
	for _, args := range []string{"part tail", "part tail 100", "part tail x", "part load 0", "part tail 0 0"} {
		p.bad(args)
	}
}

// TestJobSeveral starts one file in several parts. After an error in one part, the others end too.
func TestJobSeveral(t *testing.T) {
	SkipSlow(t)
	t.Parallel()
	const step = `[[ $* =~ first=(on|off)\ .*middle=(on|off)\ .*last=(on|off)\ .*parts=[28]\ .*part=([0-7])\ .*/(load|check).sql ]] || exit 9
is=${BASH_REMATCH[1]}${BASH_REMATCH[2]}${BASH_REMATCH[3]} part=${BASH_REMATCH[4]}
`
	p := newPod(t, step+`case $is in
onoffoff) echo began ;;
offonoff) touch part$part; until [[ $(ls part? | wc -l) == 8 ]]; do sleep 0.1; done; echo "chunk=$((part + 8)) x"; echo "chunk=$part x" ;;
offoffon) echo ended ;;
esac`)
	p.good("start check-parts 60", "state=started\n")
	if got := p.end("check-parts"); !strings.HasPrefix(got, "state=ended\nend=exit\ncode=0\n") {
		t.Error(got)
	}
	want := "began\n"
	for n := range 16 {
		want += fmt.Sprintf("chunk=%d x\n", n)
	}
	p.good("output check-parts", want+"ended\n")

	p = newPod(t, step+`case $is$part in offonoff1) sleep 1; echo broken; exit 3 ;; offonoff*) echo $$ >child$part; exec sleep 60 ;; offoffon*) echo x >last ;; esac`)
	p.good("start load-parts 60", "state=started\n")
	if got := p.end("load-parts"); !strings.HasPrefix(got, "state=ended\nend=exit\ncode=3\n") {
		t.Error(got)
	}
	p.good("output load-parts", "broken\n")
	p.gone("child0")
	if p.read("last") != "" {
		t.Error("the last step started")
	}
}

// TestJobLastEnd gives parts.sh the race of "wait -n" in Bash 5.2 at each call: the last part
// ends after the look for ended parts, and before the look for running ones.
func TestJobLastEnd(t *testing.T) {
	t.Parallel()
	const race = `wait() {
  if [[ $1 == -n ]]; then
    while [[ $(jobs -r) ]]; do sleep 0.02; done
    return 127
  fi
  builtin wait "$@"
}`
	for want, program := range []string{"true", "[[ $* != *part=5* ]]"} {
		p := newPod(t, program)
		file := filepath.Join(p.dir, "race")
		if err := os.WriteFile(file, []byte(race), 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("/bin/bash", filepath.Join(p.dir, "parts.sh"), "check.sql", "8")
		cmd.Env = []string{"PATH=" + p.dir + ":/usr/bin:/bin", "BASH_ENV=" + file}
		if out, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != want {
			t.Errorf("%q: the code %d, and not %d: %s", program, cmd.ProcessState.ExitCode(), want, out)
		}
	}
}

// dead is also true for a process that only waits for its parent.
func dead(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return true
	}
	text, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err == nil && strings.Contains(string(text), ") Z ")
}
