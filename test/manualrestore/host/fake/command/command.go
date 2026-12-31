// Package command implements the programs of a simulated drill.
// A command must start without the driver and its platform checks.
package command

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	// ReadKey is the password for read access to the simulated zone.
	ReadKey = "SIMULATED-read-password"
	// Hunter is in outputs that nobody may show.
	Hunter = "hunter2-SIMULATED"

	// System and LastFile are the database, and its newest change file in S3.
	System   = "7400000000000000001"
	LastFile = "000000010000000000000009"

	// Socket connects the simulated CLI to the platform.
	Socket = "socket"

	// VolumeName has the folder that a new container keeps.
	VolumeName = "FAKE_VOLUME"
	manifest   = `format=1
system_id=7400000000000000001
major=19
run=00000000-0000-0000-0000-000000000001
seed_lsn=0/3000000
wal_lsn=0/5000000
wal_file=000000010000000000000005
target=2026-12-24 10:00:00.000000+00
end_lsn=0/6000000
end_file=000000010000000000000006
pitr_rows=1500
pitr_sum=1111111111111111111111111111111111111111111111111111111111111111
latest_rows=1740
latest_sum=2222222222222222222222222222222222222222222222222222222222222222
complete=yes
`
)

// Request gives the arguments, folder and environment of a CLI command.
type Request struct {
	Args []string
	Dir  string
	Env  []string
}

// Response carries all or part of the command output.
type Response struct {
	Out, Err string
	Code     int
	// More is true for a part of the output, before the end of the command.
	More bool
}

// Main is the stand-in for the programs. It returns false for all other names.
func Main() (code int, ok bool) {
	args := os.Args[1:]
	switch filepath.Base(os.Args[0]) {
	case "bunny":
		return client(args), true
	case "psql":
		return psql(args), true
	case "magic-postgres":
		return image(args), true
	case "df":
		if slices.Contains(args, "--output=avail") {
			syscall.Exec("/usr/bin/df", append([]string{"df"}, args...), os.Environ()) // For job.sh.
		}
		return room(), true
	case "bash":
		return recovery(args), true
	}
	return 0, false
}

func client(args []string) int {
	dir, _ := os.Getwd()
	return Call(context.Background(), filepath.Dir(os.Args[0]), Request{args, dir, os.Environ()}, os.Stdout, os.Stderr)
}

// Call sends one command to the simulated platform. Cancellation closes only the client connection.
// The command can still have an effect after the caller stops waiting.
func Call(ctx context.Context, home string, q Request, out, problems io.Writer) int {
	c, err := (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(home, Socket))
	if err != nil {
		return 99
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	if json.MarshalWrite(c, q) != nil || c.(*net.UnixConn).CloseWrite() != nil {
		return 98
	}
	for d := jsontext.NewDecoder(c); ; {
		var r Response
		if json.UnmarshalDecode(d, &r) != nil {
			return 97
		}
		io.WriteString(out, r.Out)
		io.WriteString(problems, r.Err)
		if !r.More {
			return r.Code
		}
	}
}

func mark(name string) string { return filepath.Join(os.Getenv(VolumeName), "done-"+name) }

func done(name string) bool {
	_, err := os.Stat(mark(name))
	return err == nil
}

func psql(args []string) int {
	file := filepath.Base(args[len(args)-1])
	switch {
	case strings.HasPrefix(args[len(args)-1], "select 42"):
		fmt.Println("42")
	case file == "seed.sql" && !done("seed"):
		os.WriteFile(mark("seed"), nil, 0o600)
		fmt.Println("seed=done")
	case slices.Contains([]string{"load.sql", "archived.sql", "tail.sql", "check.sql", "order.sql"}, file):
		return large(args[len(args)-1], args)
	case file == "after-backup.sql" && os.Getenv("FAKE_after") != "":
		fmt.Fprint(os.Stderr, os.Getenv("FAKE_after"))
		return 3
	case file == "after-backup.sql" && done("backup"):
		fmt.Print(manifest)
	default:
		fmt.Println("ERROR: " + Hunter)
		return 3
	}
	return 0
}

func image(args []string) int {
	switch strings.Join(args, " ") {
	case "status":
		if zone := os.Getenv("S3_BUCKET"); os.Getenv("BACKUP_NAME") != "drill" {
			return scheduled(zone)
		}
		fmt.Println("Database      running\nLast backup   20261224-100000F, from 2026-12-24T10:00:00Z")
		if info, err := os.Stat(mark("backup")); err == nil {
			at := info.ModTime().UTC()
			fmt.Printf("Your request  done at %s: %sF\n", at.Format(time.RFC3339), at.Add(-time.Minute).Format("20060102-150405"))
		}
		return 0
	case "backup now":
		if done("seed") && os.WriteFile(mark("backup"), nil, 0o600) == nil {
			return 0
		}
	}
	return 1
}

// scheduled is the status in the large run. The first backup begins with the first look at a
// container with backups, and needs 2 seconds, because the label has whole seconds.
func scheduled(zone string) int {
	fmt.Println("Database      running")
	if os.Getenv("BACKUPS") != "on" {
		fmt.Println("Protection    Backups are off.")
		return 0
	}
	id, last, waiting := os.Getenv("FAKE_ID"), "none", 0
	if from := os.Getenv("BACKUP_NAME"); from != "" {
		id, last = from, "20261224-100000F, from 2026-12-24T10:00:00Z"
	}
	if !done("full") {
		os.WriteFile(mark("full"), nil, 0o600)
	}
	info, err := os.Stat(mark("full"))
	if err != nil {
		return 1
	}
	begin := info.ModTime().UTC().Truncate(time.Second)
	if end := begin.Add(2 * time.Second); time.Now().After(end) && !(restored() && os.Getenv("FAKE_SCALE") == "no next backup") {
		if os.Getenv("FAKE_SCALE") == "fast backup" {
			end = begin
		}
		last = begin.Format("20060102-150405") + "F, from " + end.Format(time.RFC3339)
	}
	fmt.Printf("Storage zone  %s\nBackup ID     %s\nLast backup   %s\nChanges       %d files wait for S3\nGaps          none\n", zone, id, last, waiting)
	return 0
}

// restored tells if this is the new app of the large run.
func restored() bool { return os.Getenv("RESTORE_APPROVAL") != "" }

// room shows an empty volume, with the parts that a volume with 30 GB had. The space can
// be low on the source during the backup, and on the new app during the restore.
func room() int {
	gb, _ := strconv.Atoi(os.Getenv("FAKE_GB"))
	size, used, free := gb*978_291_234, 34_209_792, gb*927_732_121-34_209_792
	switch fault := os.Getenv("FAKE_SCALE"); {
	case fault == "small room":
		free = 86_000_000_000
	case fault == "other disk":
		size = 500_000_000_000
	case fault == "full backup" && done("full") && !restored(), fault == "full restore" && restored():
		free = 5_999_999_999
	}
	fmt.Printf("1B-blocks Used Avail\n%d %d %d\n", size, used, free)
	return 0
}

var good = regexp.MustCompile(`(?m)^(run|system_id|pitr_rows|pitr_sum|latest_rows|latest_sum)=(.*)$`)

// recovery stands in for recover.sh. It has the same rules for the settings.
func recovery(args []string) int {
	refuse := func(why string) int {
		fmt.Printf("result=fail\nreason=%s\n", why)
		return 1
	}
	if len(args) > 0 && filepath.Base(args[0]) == "copy.sh" {
		return large(args[0], args)
	}
	if len(args) != 3 || filepath.Base(args[0]) != "recover.sh" {
		return refuse("wrong arguments")
	}
	script, _ := os.ReadFile(args[0])
	text, _ := os.ReadFile(args[2])
	switch {
	case !strings.Contains(string(script), "result=pass"):
		return refuse("the script is not complete")
	case os.Getenv("DRILL_SOURCE_STOPPED") != "yes" || os.Getenv("BACKUPS") != "off" || os.Getenv("S3_SECRET_KEY") != "" || os.Getenv("S3_BUCKET") != "":
		return refuse("the settings are wrong")
	case os.Getenv("DRILL_S3_READ_KEY") != ReadKey || os.Getenv("DRILL_PASSPHRASE") == "" || os.Getenv("DRILL_S3_BUCKET") == "":
		return refuse("the key is wrong")
	}
	mode := args[1]
	if other := os.Getenv("FAKE_" + mode); other == "hang" {
		time.Sleep(time.Hour)
	} else if other != "" {
		fmt.Print(other)
		return map[bool]int{true: 1}[strings.Contains(other, "result=fail")]
	}
	v := map[string]string{}
	for _, m := range good.FindAllStringSubmatch(string(text), -1) {
		v[m[1]] = m[2]
	}
	fmt.Printf("result=pass\nclass=%s\nautomatic_failover=not-tested\nmode=%s\ntools=invented 1, (none)\nrun=%s\nsystem_id=%s\nrows=%s\nrows_sha256=%s\n"+
		"last_file="+LastFile+"\nbackup=20261224-100000F_20261224-100100I\nbackup_bytes=75000000\ncopy_seconds=1\ntimeline=00000002\nkey_upload=denied\nbackups_unchanged=yes\nclean_stop=yes\nchecksums=good\n", os.Getenv("FAKE_CLASS"), mode, v["run"], v["system_id"], v[mode+"_rows"], v[mode+"_sum"])
	return 0
}

var lastChunk = regexp.MustCompile(`generate_series\([0-9]+::bigint, ([0-9]+)\)`)

// large stands in for psql and copy.sh in the large run and in the crash test. The data
// is invented, but its form is the real one.
func large(path string, args []string) int {
	folder, fault := filepath.Dir(path), os.Getenv("FAKE_SCALE")
	// Both apps see the orders, as if they come from the backup.
	list := filepath.Join(filepath.Dir(os.Getenv(VolumeName)), "orders")
	now := func() string { return time.Now().UTC().Format("2006-01-02T15:04:05.000Z") }
	server := func(timeline int) {
		fmt.Printf("server=%d|"+System+"|PostgreSQL 19 (invented)\nsetting=block_size=8192\n", timeline)
	}
	usage := func(n int) { fmt.Printf("usage=%d %d 9\n", 8_000_000+n*33_500_000, 8_000_000+n*33_500_000) }
	// parts.sh starts a file for its first step, for each part, and for its last step.
	set := map[string]string{"first": "on", "middle": "on", "last": "on", "parts": "1", "part": "0"}
	for i, a := range args {
		if name, value, ok := strings.Cut(a, "="); ok && i > 0 && args[i-1] == "-v" {
			set[name] = value
		}
	}
	parts, _ := strconv.Atoi(set["parts"])
	part, _ := strconv.Atoi(set["part"])
	size := func(file string) int {
		text, _ := os.ReadFile(filepath.Join(folder, file))
		n := 0
		if m := lastChunk.FindSubmatch(text); m != nil {
			n, _ = strconv.Atoi(string(m[1]))
		}
		return n + 1
	}
	chunks := func(n int, wrong string) {
		for i := part; i < n; i += parts {
			rows, sum := 17000, i+1
			if wrong != "" && fault == wrong && i == n-1 {
				rows--
			}
			fmt.Printf("chunk=%d %d:%d 300:-%d 16500:%d\n", i, rows, sum, i, i)
		}
	}
	check := func(timeline int, wrong string) {
		if set["first"] == "on" {
			fmt.Println("began=" + now())
			server(timeline)
			usage(size("check.sql"))
		}
		if set["middle"] == "on" {
			chunks(size("check.sql"), wrong)
		}
		if set["last"] != "on" {
			return
		}
		text, _ := os.ReadFile(list)
		orders := strings.Fields(string(text))
		if timeline > 1 {
			switch fault {
			case "lost order":
				orders = orders[1:]
			case "late loss":
				orders = orders[:len(orders)-3]
			}
		}
		fmt.Printf("outside=0\nindexes=7 0\norders=%s\nwrong=0 0\nended=%s\ncomplete=yes\n", strings.Join(orders, " "), now())
	}
	switch file := filepath.Base(path); file {
	case "load.sql", "archived.sql":
		if fault == "full" && set["middle"] == "on" && part == parts-1 {
			fmt.Println("psql:" + path + ":9: ERROR:  53100\n" + Hunter)
			return 3
		}
		if fault == "slow load" && set["middle"] == "on" {
			time.Sleep(3 * time.Second)
		}
		if set["first"] == "on" {
			fmt.Println("began=" + now())
		}
		if set["last"] != "on" {
			return 0
		}
		fmt.Println("ended=" + now())
		// Only the script of the last chunk prints the manifest.
		if text, _ := os.ReadFile(path); strings.Contains(string(text), "from magic_scale.chunks group by chunk") {
			server(1)
			usage(size(file))
			chunks(size(file), "")
		}
		fmt.Println("complete=yes")
	case "tail.sql":
		fmt.Printf("began=%s\nended=%s\nwal_written=5\n", now(), now())
		server(1)
		usage(size(file))
		chunks(size(file), "")
		fmt.Println("complete=yes")
	case "check.sql":
		if restored() {
			check(2, "copy")
		} else {
			check(1, "source")
		}
	case "order.sql":
		n := set["n"]
		f, err := os.OpenFile(list, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return 3
		}
		fmt.Fprintln(f, n)
		f.Close()
		fmt.Println("confirmed=" + n)
	case "copy.sh":
		check(2, "copy")
	}
	return 0
}
