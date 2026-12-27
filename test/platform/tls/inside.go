package tls

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

const (
	begin = "@tls begin"
	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres"

	// factsScript changes nothing. It reads the certificate that Postgres shows, and all
	// rules for the network. The server of the first setup has the same socket for a
	// moment, and its folder ends with ".creating".
	factsScript = `f=$({ openssl s_client -starttls postgres -connect localhost:5432 </dev/null 2>/dev/null || true; } | openssl x509 -noout -fingerprint -sha256); echo "fingerprint=${f#*=}"; ` +
		query + ` -c "select 'system_id=' || system_identifier from pg_control_system() where current_setting('data_directory') not like '%.creating'"` +
		` -c "select 'rule_' || row_number() over (order by line_number) || '=' || type || '_' || address || '_' || netmask || '_' || auth_method from pg_hba_file_rules where type <> 'local'"`
)

// everybody is the default of ALLOWED_IPS in the image.
const everybody = "0.0.0.0/0"

// rules are the only correct rules for the network: the pod and one address, or everybody.
// Each one needs TLS and the password.
func rules(allow string) map[string]string {
	mask := "255.255.255.255"
	if allow == everybody {
		allow, mask = "0.0.0.0", "0.0.0.0"
	}
	return map[string]string{
		"rule_1": "hostssl_127.0.0.1_255.255.255.255_scram-sha-256",
		"rule_2": "hostssl_::1_ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff_scram-sha-256",
		"rule_3": "hostssl_" + allow + "_" + mask + "_scram-sha-256",
	}
}

var (
	ended  = regexp.MustCompile(`^@tls exit=([0-9]{1,3})\z`)
	field  = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,100})\z`)
	digits = regexp.MustCompile(`^[0-9]{1,20}\z`)
)

func framed(script string) string {
	return fmt.Sprintf(`echo "%s"; (set -euo pipefail; %s); echo "@tls exit=$?"`, begin, script)
}

func (d *Driver) execArgs(script string) []string {
	return []string{"apps", "console", "--id", d.book.App.ID, "--pod", d.book.App.Pod, "--container", d.container(),
		"--profile", d.book.Config.Profile, "--", "bash", "-c", framed(script)}
}

// facts reads the private proofs in the container. It wants only NAME=VALUE lines, and
// the marks that prove a complete output. No error has the output.
func (d *Driver) facts(ctx context.Context, script string) (map[string]string, error) {
	args := d.execArgs(script)
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args[:len(args)-1], " ")+" <facts>")
	if err != nil {
		return nil, err
	}
	_, text, ok := strings.Cut(strings.ReplaceAll(string(reply.Out), "\r", ""), begin+"\n")
	text = strings.TrimRight(text, "\n")
	last := strings.LastIndex(text, "\n") + 1
	code := ended.FindStringSubmatch(text[last:])
	if !ok || code == nil || code[1] != "0" || reply.Code != 0 {
		return nil, platform.Plain("facts: the command did not end normally")
	}
	values := map[string]string{}
	for line := range strings.Lines(text[:last]) {
		m := field.FindStringSubmatch(strings.TrimSuffix(line, "\n"))
		if m == nil || values[m[1]] != "" {
			return nil, platform.Plain("facts: the output has an unknown line")
		}
		values[m[1]] = m[2]
	}
	return values, nil
}

// canary proves inside the app, before anything is public: the certificate of the run,
// and exactly the planned rules. It returns the identity of the database.
func (d *Driver) canary(ctx context.Context) (string, error) {
	got, err := d.facts(ctx, factsScript)
	if err != nil {
		return "", err
	}
	id := got["system_id"]
	if !digits.MatchString(id) {
		return "", platform.Plain("the database has no identity yet")
	}
	if got["fingerprint"] != d.state.Print {
		return "", platform.Plain("Postgres does not show the certificate of the run")
	}
	delete(got, "system_id")
	delete(got, "fingerprint")
	if !maps.Equal(got, rules(d.spec.Allow)) {
		return "", platform.Plain("the rules for the network are not exactly the planned ones")
	}
	return id, nil
}

// logLimit is the most lines that one request asks for.
const logLimit = "100"

// needles are the texts that the run counts in the log. The first one is the
// search word, and the second one is the text that a line must have.
var needles = [4][2]string{
	{"MP605", "[magic] INFO MP605:"},
	{"MP606", "[magic] WARNING MP606:"},
	{"pg_hba.conf", "no pg_hba.conf entry for host"},
	{"authentication", "password authentication failed for user"},
}

// LogCounts has only numbers, because a log can have addresses and passwords. It never
// decides about the result: nobody recorded the form of the answer.
type LogCounts struct {
	// State is "counted" only if the log has the message that the access is open.
	// Without it, a zero means nothing.
	State         string `json:"state"`
	Open          int    `json:"access_open_mp605"`
	Closed        int    `json:"access_closed_mp606"`
	NoRule        int    `json:"refused_by_list_or_without_tls"`
	WrongPassword int    `json:"wrong_password"`
}

func (d *Driver) logArgs(word string) []string {
	return []string{"api", "GET", "/mc/apps/" + d.book.App.ID + "/logs?search=" + word + "&limit=" + logLimit,
		"--profile", d.book.Config.Profile, "--output", "json"}
}

// logs counts in the log of exactly this app. A line can be late, so it looks more
// than one time.
func (d *Driver) logs(ctx context.Context) (c LogCounts) {
	for look := range max(d.Time.Looks, 1) {
		if look > 0 {
			select {
			case <-ctx.Done():
				return c
			case <-time.After(d.Time.Poll):
			}
		}
		c = LogCounts{State: "unclear"}
		for i, into := range []*int{&c.Open, &c.Closed, &c.NoRule, &c.WrongPassword} {
			args := d.logArgs(needles[i][0])
			reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
			var v any
			if err != nil || reply.Code != 0 {
				return LogCounts{State: "no answer"}
			}
			if json.Unmarshal(reply.Out, &v) != nil || v == nil {
				return LogCounts{State: "unknown form"}
			}
			*into = lines(v, needles[i][1])
		}
		if c.Open > 0 && c.NoRule > 0 && c.WrongPassword > 0 {
			c.State = "counted"
			return c
		}
	}
	return c
}

// lines counts the lines with the text in all texts of an answer.
func lines(v any, text string) (n int) {
	switch v := v.(type) {
	case string:
		for line := range strings.Lines(v) {
			if strings.Contains(line, text) {
				n++
			}
		}
	case []any:
		for _, x := range v {
			n += lines(x, text)
		}
	case map[string]any:
		for _, x := range v {
			n += lines(x, text)
		}
	}
	return n
}
