package tls

import (
	"context"
	"encoding/json/v2"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

const (
	// marks is the word of this tool around the output of each script.
	marks = base.Marks("tls")

	query = "psql -XAtqw -P pager=off -v ON_ERROR_STOP=1 -U postgres -d postgres"

	// factsScript changes nothing. It reads the certificate that Postgres shows, and all
	// rules for the network. The server of the first setup has the same socket for a
	// moment, and its folder ends with ".creating".
	identity    = query + ` -c "select 'system_id=' || system_identifier from pg_control_system() where current_setting('data_directory') not like '%.creating'"`
	factsScript = `f=$({ openssl s_client -starttls postgres -connect localhost:5432 </dev/null 2>/dev/null || true; } | openssl x509 -noout -fingerprint -sha256); echo "fingerprint=${f#*=}"; ` +
		identity +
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
	field  = regexp.MustCompile(`^([a-z_0-9]+)=([0-9A-Za-z_.:-]{1,100})\z`)
	digits = regexp.MustCompile(`^[0-9]{1,20}\z`)
)

func (d *Driver) execArgs(script string) []string {
	return append(d.Console(d.Book.App, d.container()), marks.Frame(script))
}

// facts reads the private proofs in the container. It wants only NAME=VALUE lines, and
// the marks that prove a complete output. No error has the output.
func (d *Driver) facts(ctx context.Context, script string) (map[string]string, error) {
	out, _, err := d.Inside(ctx, d.Book.App, d.container(), marks, d.Time.Call, "facts", script)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for line := range strings.Lines(out) {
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

// search is the question to the log for the newest lines with a word.
func search(word string) string { return "search=" + word + "&limit=" + logLimit }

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
			out, err := d.ReadLog(ctx, d.Book.App, search(needles[i][0]))
			var v any
			if err != nil {
				return LogCounts{State: "no answer"}
			}
			if json.Unmarshal(out, &v) != nil || v == nil {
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
