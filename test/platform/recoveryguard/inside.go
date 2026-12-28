package recoveryguard

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	mount = "/var/lib/postgresql"
	// caseLimit is for one command that starts the image. Each script ends before it.
	caseLimit = 2 * time.Minute

	statusScript = "magic-postgres status"
	// heldScript proves that the first program is idle, and not the image.
	heldScript = `case $(tr '\0' ' ' </proc/1/cmdline) in "tini -- sleep "*) echo held=yes;; *) echo held=no;; esac`

	mark = "recoveryguard-test"
	// openScript and closeScript passed on the platform in the track s3-outage.
	openScript = `rm -f /tmp/hosts; sed -e '/# ` + mark + `$/d' -e 's/^#` + mark + `# //' /etc/hosts >/tmp/hosts; cat /tmp/hosts >/etc/hosts; echo hosts=normal`
)

func closeScript(host string) string {
	return fmt.Sprintf(`{ echo '127.0.0.1 %[1]s # %[2]s'; echo '::1 %[1]s # %[2]s'; sed '/ *%[1]s/s/^/#%[2]s# /' /etc/hosts; } >/tmp/hosts; cat /tmp/hosts >/etc/hosts; echo hosts=closed`, host, mark)
}

// toolConf writes the settings of the backup tool to $w/conf. The tool reads the password from
// this file, and never from an argument.
func toolConf(path string) string {
	return `p=443; case $S3_ENDPOINT in *:*) p=${S3_ENDPOINT##*:};; esac; ` +
		`printf '[global]\nrepo1-type=s3\nrepo1-path=` + path + `\nrepo1-s3-endpoint=%s\nrepo1-storage-port=%s\nrepo1-s3-region=%s\nrepo1-s3-bucket=%s\nrepo1-s3-key=%s\nrepo1-s3-key-secret=%s\nrepo1-s3-uri-style=path\nlock-path=%s\nlog-level-console=off\nlog-level-stderr=off\nlog-level-file=off\n' ` +
		`"${S3_ENDPOINT%:*}" "$p" "${S3_ENDPOINT%%-*}" "$S3_BUCKET" "$S3_BUCKET" "$S3_SECRET_KEY" "$w" >"$w/conf"; `
}

// lookScript reads the volume, and the list of all files of all places in S3. It
// changes nothing. The image can write only the ID of an approval to an empty volume,
// so this file is not an entry. The sum has the name, the size, and the time of each
// file.
func lookScript(place string) string {
	return `umask 077; w=$(mktemp -d /run/guard-XXXXXX); trap 'rm -rf "$w"' EXIT; v=${PGDATA%/*}; ` +
		`if grep -q ' ` + mount + ` ' /proc/self/mountinfo; then echo volume=attached; else echo volume=none; fi; ` +
		`echo entries=$(find ` + mount + ` -mindepth 1 ! -path '` + mount + `/lost+found*' ! -path "$v" ! -path "$PGDATA.recovery.json" | wc -l); ` +
		`if [ -e "$PGDATA/PG_VERSION" ]; then echo database=yes; else echo database=no; fi; ` +
		`if [ -e "$PGDATA.recovery.json" ]; then echo ticket=yes; else echo ticket=no; fi; ` +
		toolConf("/magic-postgres") +
		`pgbackrest --config="$w/conf" --allow-root repo-ls --recurse --output=json >"$w/json"; ` +
		`grep -oE '"[^"]+":\{[^}]*\}' "$w/json" | grep '"type":"file"' | sort >"$w/all" || true; grep '^"` + place + `/' "$w/all" >"$w/old" || true; ` +
		`echo files=$(wc -l <"$w/all"); echo sum=$(sha256sum <"$w/all" | cut -c1-64); echo old_files=$(wc -l <"$w/old"); echo old_sum=$(sha256sum <"$w/old" | cut -c1-64); ` +
		`echo backups=$(grep -cE '/repo/backup/main/[0-9]{8}-[0-9]{6}F/backup\.manifest"' "$w/old" || true)`
}

// caseScript starts the program of the image one time, like its own first command. env
// has only values that are no secret. until is a test in bash that ends the wait. The
// script shows only codes, and never a line of the log.
func caseScript(env, until string, seconds int) string {
	return `w=$(mktemp -d /run/guard-XXXXXX); p=; trap 'if [ -n "$p" ]; then kill -KILL $p 2>/dev/null || true; fi; rm -rf "$w"' EXIT; ` +
		`code=0; opened=no; ended=itself; s=$SECONDS; ` + strings.TrimSpace(env+` magic-postgres postgres`) + ` >"$w/log" 2>&1 & p=$!; ` +
		`while kill -0 $p 2>/dev/null; do if (: </dev/tcp/127.0.0.1/5432) 2>/dev/null; then opened=yes; fi; ` +
		fmt.Sprintf(`if [ $((SECONDS-s)) -ge %d ] || { %s; }; then ended=asked; break; fi; sleep 0.2; done; `, seconds, until) +
		`if [ $ended = asked ]; then kill -TERM $p 2>/dev/null || true; for i in $(seq 125); do kill -0 $p 2>/dev/null || break; sleep 0.2; done; kill -KILL $p 2>/dev/null || true; fi; ` +
		`wait $p || code=$?; p=; codes() { grep -oE "^\[magic\] $1 MP[0-9]{3}:" "$w/log" | grep -oE 'MP[0-9]{3}' | sort -u | paste -sd. || true; }; ` +
		`r=$(codes REFUSED); m=$(codes '[A-Z]+'); n=0; for f in /proc/[0-9]*/comm; do if [ "$(cat $f 2>/dev/null)" = postgres ]; then n=$((n+1)); fi; done; ` +
		`echo code=$code; echo ended=$ended; echo opened=$opened; echo refused=${r:-none}; echo messages=${m:-none}; echo postgres=$n`
}

// test is one start of the image on the volume of the guard app.
type test struct {
	name, expect string
	// env and until are parts of caseScript.
	env, until string
	seconds    int
	// closed leads the name of S3 to nowhere during the test.
	closed bool
	// creates is only true for the last test: its place in S3 is new.
	creates bool
	judge   func(got map[string]string) bool
}

func has(got map[string]string, code string) bool {
	return slices.Contains(strings.Split(got["messages"], "."), code)
}

// refusal tells if the program ended itself with exactly one of these refusals.
func refusal(got map[string]string, codes ...string) bool {
	return got["code"] == "1" && got["ended"] == "itself" && slices.Contains(codes, got["refused"])
}

// cases have an order: only the last one writes to the volume and to S3.
func cases(run string) []test {
	return []test{
		{name: "Backup exists, no approval", expect: "refuses with MP401, or with MP420 in an image that can restore", until: "false", seconds: 60,
			judge: func(g map[string]string) bool { return refusal(g, "MP401", "MP420") }},
		{name: "S3 refuses the key", expect: "refuses with MP304", env: "S3_SECRET_KEY=not-the-key-of-this-zone", until: "false", seconds: 60,
			judge: func(g map[string]string) bool { return refusal(g, "MP304") }},
		{name: "S3 does not answer", expect: "waits with MP305, and starts nothing", closed: true, seconds: 75,
			until: `[ $((SECONDS-s)) -ge 15 ] && grep -q ' MP305:' "$w/log"`,
			judge: func(g map[string]string) bool {
				return g["ended"] == "asked" && g["refused"] == "none" && has(g, "MP305") && g["code"] == "0"
			}},
		{name: "New place without a backup", expect: "creates a database, and opens the port", env: "BACKUP_NAME=" + placeName(run) + "-new", seconds: 75, creates: true,
			until: `[ $opened = yes ] && grep -q ' MP201:' "$w/log"`,
			judge: func(g map[string]string) bool {
				return g["ended"] == "asked" && g["refused"] == "none" && has(g, "MP202") && has(g, "MP201") && g["code"] == "0"
			}},
	}
}

// check compares one test with the state before it. A test that must not start the
// database must leave the port, the volume, and S3 as they were.
func (x test) check(got, before, after map[string]string) error {
	if got["postgres"] != "0" {
		return stop("a process of Postgres still runs")
	}
	if after["old_sum"] != before["old_sum"] || after["old_files"] != before["old_files"] {
		return stop("THE EXISTING BACKUP CHANGED")
	}
	if !x.creates {
		switch {
		case got["opened"] != "no":
			return stop("THE PORT WAS OPEN")
		case after["entries"] != "0" || after["database"] != "no" || has(got, "MP202"):
			return stop("THE IMAGE CREATED FILES OF A DATABASE")
		case after["sum"] != before["sum"] || after["files"] != before["files"]:
			return stop("S3 CHANGED")
		}
	} else if got["opened"] != "yes" || after["database"] != "yes" || after["files"] == before["files"] {
		// Without this, the looks above could be blind.
		return stop("the start with a new place shows no port, no database, or no file in S3")
	}
	if !x.judge(got) {
		return stop("the image did not do this: " + x.expect + ". It ended with refused=" + got["refused"] + " messages=" + got["messages"] + " code=" + got["code"] + " ended=" + got["ended"])
	}
	return nil
}

var (
	field      = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,120})\z`)
	lastBackup = regexp.MustCompile(`(?m)^Last backup +[0-9]{8}-[0-9]{6}F`)
	calmFiles  = regexp.MustCompile(`(?m)^Changes +[0-9]+ files wait for S3$`)
	noGaps     = regexp.MustCompile(`(?m)^Gaps +none$`)
)

// marks is the word of this tool around the output of each script.
const marks = base.Marks("guard")

var begin, framed = marks.Begin(), marks.Frame

func (d *Driver) head(u *unit) []string {
	return []string{"apps", "console", "--id", u.Book.App.ID, "--pod", u.Book.App.Pod, "--container", database, "--profile", d.config.Profile, "--", "bash", "-c"}
}

// inside runs a fixed script, and returns its output. The marks prove that the output
// is complete. The error never has the output.
func (d *Driver) inside(ctx context.Context, u *unit, limit time.Duration, label, script string) (string, error) {
	out, err := d.long(ctx, u, limit, marks, label, script)
	if err != nil {
		return "", err
	}
	return out, nil
}

// long is inside with other marks. After a command that did not end normally, it returns the output
// until there together with the error.
func (d *Driver) long(ctx context.Context, u *unit, limit time.Duration, marks base.Marks, label, script string) (string, error) {
	args := append(d.head(u), marks.Frame(script))
	reply, err := u.Call(ctx, emptyDir, limit, args, strings.Join(args[:len(args)-1], " ")+" <"+label+">")
	if err != nil {
		return "", fmt.Errorf("%s: %w", label, err)
	}
	out, code, ok := marks.Read(reply)
	if !ok {
		return marks.Partial(reply), platform.Plain(label + ": the command did not end normally")
	}
	if code != "0" {
		return out, platform.Plain(label + ": the command failed with the code " + code)
	}
	return out, nil
}

// ask wants exactly these names, as NAME=VALUE lines.
func (d *Driver) ask(ctx context.Context, u *unit, limit time.Duration, label, script string, names ...string) (map[string]string, error) {
	out, err := d.inside(ctx, u, limit, label, script)
	if err != nil {
		return nil, err
	}
	values, err := d.values(label, out)
	if err != nil {
		return nil, err
	}
	for name := range values {
		if !slices.Contains(names, name) {
			return nil, platform.Plain(label + ": the output has an unknown line")
		}
	}
	if len(values) != len(names) {
		return nil, platform.Plain(label + ": the output is not complete")
	}
	return values, nil
}

// values reads NAME=VALUE lines. A name can be there only one time.
func (d *Driver) values(label, out string) (map[string]string, error) {
	values := map[string]string{}
	for line := range strings.Lines(out) {
		m := field.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil || values[m[1]] != "" || d.leaks(line) {
			return nil, platform.Plain(label + ": the output has an unknown line")
		}
		values[m[1]] = m[2]
	}
	return values, nil
}

func (d *Driver) look(ctx context.Context) (map[string]string, error) {
	return d.ask(ctx, d.guard, d.Time.Call, "look at the volume and S3", lookScript(placeName(d.source.Book.Run)),
		"volume", "entries", "database", "ticket", "files", "sum", "old_files", "old_sum", "backups")
}
