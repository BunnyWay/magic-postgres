package replica

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"encoding/pem"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
)

type step int

const (
	deploy step = iota
	endpoints
	password
	address
	allow
	status
	backup
	reader
	restart
	cut
	join
)

// Each star takes one value. The runner adds the profile, app ID, pod and output format.
// Inside adds marks around the console command. The reader gets its password on standard input.
var commands = [...]string{
	deploy:    "bunny apps deploy --container db",
	endpoints: "bunny apps endpoints list",
	password:  "bunny apps env push ~/my-db-replica/changed.env --container db",
	address:   `bunny apps console --container db -- bash -c 'psql -Xw "host=PRIMARY_ADDRESS user=magic_postgres_replica replication=true sslmode=require connect_timeout=10" -c IDENTIFY_SYSTEM 2>&1 || test $? = 2'`,
	allow:     "bunny apps env set ALLOWED_IPS * --container db",
	status:    "bunny apps console --container db -- magic-postgres status",
	backup:    "bunny apps console --container db -- magic-postgres backup now",
	reader:    `psql "host=REPLICA_ADDRESS user=reader dbname=DATABASE sslmode=verify-ca sslrootcert=$HOME/server.crt"`,
	restart:   "bunny apps restart",
	cut:       "bunny apps endpoints remove * --force",
	join:      "bunny apps endpoints add --container db --type anycast --public-port 5432 --container-port 5432 --no-ssl",
}

const marks base.Marks = "replica"

func (a *app) args(s step) []string {
	words := strings.Fields(strings.TrimPrefix(commands[s], "bunny "))
	switch s {
	case password:
		words[3] = filepath.Join(a.Dir, base.AppDir, filepath.Base(words[3]))
	case allow:
		words[4] = a.allowed
	case cut:
		words[3] = a.mapping
	}
	if s != deploy {
		words = append(words, "--id", a.Book.App.ID)
	}
	return append(words, "--profile", a.Book.Config.Profile, "--output", "json")
}

func (a *app) operator(ctx context.Context, s step) (string, error) {
	_, script, _ := strings.Cut(commands[s], " -- ")
	if s == address {
		script = strings.TrimSuffix(strings.TrimPrefix(script, "bash -c '"), "'")
		script = strings.Replace(script, "PRIMARY_ADDRESS", a.primary, 1)
	}
	return a.inside(ctx, a.Time.Call, "operator", script)
}

func (a *app) inside(ctx context.Context, limit time.Duration, label, script string) (string, error) {
	out, _, err := a.Inside(ctx, a.Book.App, platform.Container, marks, limit, label, script)
	if a.Leaks(out) {
		return "", base.Stop("a console answer contains a secret")
	}
	return out, err
}

func search(code string) string { return "search=" + code + "&limit=100" }

func (a *app) permit(dir string, args []string) error {
	app, zone := a.Book.App, a.Book.Zone
	same := func(op platform.Op, r *base.Resource) bool {
		want, err := a.Command(op, r)
		return err == nil && dir == base.EmptyDir && slices.Equal(args, want)
	}
	if dir == base.EmptyDir && slices.Equal(args, []string{"--version"}) || same(platform.ListApps, app) {
		return nil
	}
	if zone != nil {
		if same(platform.ListZones, zone) || zone.State == base.Creating && !a.Closing && same(platform.CreateZone, zone) ||
			zone.State == base.Owned && a.Closing && same(platform.DeleteZone, zone) {
			return nil
		}
		if zone.State == base.Owned && !a.Closing && dir == base.KeyDir && slices.Equal(args, []string{"storage", "zones", "credentials", zone.ID, "--connection", "s3", "--save-env", "--profile", a.Book.Config.Profile, "--output", "json"}) {
			return nil
		}
	}
	if !a.Closing && dir == base.AppDir && app.State == base.Creating && slices.Equal(args, a.args(deploy)) {
		return nil
	}
	if app.State == base.Owned && dir == base.EmptyDir {
		if same(platform.ShowApp, app) || same(platform.GetApp, app) || same(platform.ListVolumes, app) || same(platform.ListEndpoints, app) ||
			a.Closing && (same(platform.UndeployApp, app) || same(platform.DeleteApp, app)) {
			return nil
		}
		if !a.Closing {
			if zone != nil && (slices.Equal(args, a.args(password)) || a.allowed != "" && slices.Equal(args, a.args(allow))) {
				return nil
			}
			if slices.Equal(args, a.args(restart)) || zone != nil && (slices.Equal(args, a.args(join)) || a.mapping != "" && slices.Equal(args, a.args(cut))) {
				return nil
			}
			for _, code := range []string{"MP308", "MP314", "MP506", "MP507", "MP513", "MP515", "MP517", "MP520", "MP527", "magic"} {
				if slices.Equal(args, a.LogArgs(app, search(code))) {
					return nil
				}
			}
			head := a.Console(app, platform.Container)
			if app.Pod != "" && len(args) == len(head)+1 && slices.Equal(args[:len(head)], head) {
				return nil
			}
		}
	}
	return base.Stop("the command does not belong to this app")
}

// Only a PostgreSQL refusal names the source of a replication connection.
// In the same region this can differ from BUNNYNET_MC_HOSTIP.
var denied = regexp.MustCompile(`no pg_hba\.conf entry for replication connection from host "([0-9.]+)", user "magic_postgres_replica", SSL encryption`)

func source(text string) string {
	matches := denied.FindAllStringSubmatch(text, -1)
	if len(matches) == 1 {
		if ip, err := netip.ParseAddr(matches[0][1]); err == nil && ip.Is4() && ip.IsGlobalUnicast() {
			return ip.String()
		}
	}
	return ""
}

// endpoint checks the only mapping before Exact checks the app and its volume.
func (a *app) endpoint(ctx context.Context) error {
	args := a.args(endpoints)
	reply, err := a.Call(ctx, base.EmptyDir, a.Time.Call, args, strings.Join(args, " "))
	if err != nil {
		return err
	}
	var list []struct {
		ID        string         `json:"id"`
		Type      string         `json:"type"`
		Container string         `json:"container"`
		Host      string         `json:"host"`
		Ports     string         `json:"ports"`
		SSL       jsontext.Value `json:"ssl"`
	}
	if reply.Code != 0 || json.Unmarshal(reply.Out, &list) != nil || len(list) == 0 {
		return platform.Plain("no endpoint yet")
	}
	e := list[0]
	if len(list) != 1 || !platform.IsWord(e.ID) || e.Container != "db" || e.Type != "anycast" || e.Ports != "5432→5432" || string(e.SSL) != "null" {
		return base.Stop("expected one Anycast endpoint on port 5432")
	}
	host, err := netip.ParseAddrPort(e.Host)
	if err != nil || host.Port() != 5432 || !host.Addr().Is4() || !host.Addr().IsGlobalUnicast() || host.Addr().IsPrivate() {
		return platform.Plain("no public IPv4 address yet")
	}
	if a.host != "" && a.host != host.Addr().String() {
		return base.Stop("the endpoint address changed")
	}
	a.host, a.mapping = host.Addr().String(), e.ID
	return nil
}

// history returns the lines of the image in the order in which it wrote them. The platform lists the
// lines of one batch in any order and with one timestamp. Only the time in the message has the order.
func history(answer []byte) ([]string, error) {
	type entry struct {
		Message struct {
			Log  string    `json:"log"`
			Time time.Time `json:"time"`
		} `json:"message"`
	}
	var page struct {
		Items *[]entry `json:"items"`
	}
	if json.Unmarshal(answer, &page) != nil || page.Items == nil ||
		slices.ContainsFunc(*page.Items, func(e entry) bool { return e.Message.Time.IsZero() }) {
		return nil, platform.Plain("the log does not have the known form")
	}
	slices.SortStableFunc(*page.Items, func(a, b entry) int { return a.Message.Time.Compare(b.Message.Time) })
	var lines []string
	for _, e := range *page.Items {
		if _, line, ok := strings.Cut(e.Message.Log, "[magic] "); ok {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines, nil
}

// Save the self-signed certificate from MP605.
func (a *app) certificate(ctx context.Context) (string, error) {
	out, err := a.ReadLog(ctx, a.Book.App, search("magic"))
	if err != nil {
		return "", err
	}
	lines, err := history(out)
	if err != nil {
		return "", err
	}
	const begin, end = "- -----BEGIN CERTIFICATE-----", "- -----END CERTIFICATE-----"
	first, last := slices.Index(lines, begin), slices.Index(lines, end)
	header := slices.IndexFunc(lines, func(s string) bool { return strings.HasPrefix(s, "INFO MP605:") })
	if header < 0 || first <= header || last <= first || slices.Contains(lines[first+1:], begin) {
		return "", base.Stop("the replica log needs one certificate after MP605")
	}
	var cert strings.Builder
	for _, line := range lines[first : last+1] {
		cert.WriteString(strings.TrimPrefix(line, "- ") + "\n")
	}
	block, rest := pem.Decode([]byte(cert.String()))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		return "", base.Stop("the certificate of MP605 is incomplete")
	}
	path := filepath.Join(a.Dir, base.AppDir, "server.crt")
	return path, os.WriteFile(path, pem.EncodeToMemory(block), 0o600)
}

const clientCert = "/tmp/server.crt"

// The computer that starts the test is outside both apps. Only the password prompt gets the secret.
func (d driver) external(ctx context.Context, host, secret, query, cert string) (string, error) {
	dsn := strings.TrimSuffix(strings.TrimPrefix(commands[reader], `psql "`), `"`)
	dsn = strings.NewReplacer("REPLICA_ADDRESS", host, "DATABASE", readerDB, "$HOME/server.crt", clientCert).Replace(dsn)
	replication := query == "IDENTIFY_SYSTEM"
	if replication {
		dsn = "host=" + host + " user=magic_postgres_replica replication=true sslmode=require"
	}
	reply := d.client(ctx, dsn+" connect_timeout=10 channel_binding=require require_auth=scram-sha-256", secret, query, cert)
	if replication {
		if reply.Code == 0 {
			return "", base.Stop("the second computer can log in for replication")
		}
		ip := source(string(reply.Out))
		if reply.Code != 2 || ip == "" {
			return "", base.Stop("no PostgreSQL address refusal for the second computer")
		}
		return ip, nil
	}
	if reply.Code != 0 {
		return "", platform.Plain("the external TLS query failed")
	}
	return strings.TrimSpace(string(reply.Out)), nil
}

func psql(ctx context.Context, dsn, secret, query, cert string) base.Reply {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	args := []string{"run", "--rm", "-i"}
	if cert != "" {
		args = append(args, "--mount", "type=bind,src="+cert+",dst="+clientCert+",readonly")
	}
	cmd := exec.CommandContext(ctx, "docker", append(args, "postgres:19-trixie", "psql", "-XAtW", dsn, "-c", query)...)
	cmd.Stdin = strings.NewReader(secret + "\n")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return base.Reply{Code: cmd.ProcessState.ExitCode(), Out: []byte(stderr.String())}
	}
	return base.Reply{Out: out}
}
