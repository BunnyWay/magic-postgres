package tls

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/xdg-go/scram"

	"github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const (
	hunter = "hunter2-SIMULATED"
	// These addresses only select a client or the server in memory. No test uses the
	// network: each connection goes to this computer.
	first  = "9.9.9.9"
	second = "8.8.8.8"
	public = "1.1.1.1"
	system = "7400"
)

type object = map[string]any

type fakeApp struct {
	id, name, volume, image, registry string
	region                            string
	secrets                           map[string]string
	allow                             string
	endpoints                         []string
	pod                               int
	// started is the start of Postgres. old is a container that a new one replaces now.
	started string
	old     bool
	// env has the settings, and ports is how the list writes those of the file.
	env   map[string]string
	ports string
}

// fake is bunny.net and Postgres in memory. Its TLS and its login are real, but it
// proves nothing about the platform or about the image.
type fake struct {
	mu     sync.Mutex
	apps   []*fakeApp
	number int
	calls  []string
	// regions has the region of each deployment.
	regions []string
	// fault breaks one thing. lose is a part of a command that works, but has no answer,
	// one time.
	fault, lose string
	hook        func(string)
	// temporary is how many looks give a name before the address.
	temporary int
	// passwords counts how many clients started a login, and logins the correct ones.
	passwords, logins int
	// open is the last app that was public.
	open *fakeApp
	// before is the app with its old settings. The address leads to it for some more connections.
	before *fakeApp
	late   int
	// own has the files of ownDir. seen is the last pair that the image found there, and said
	// has its messages about them.
	own  string
	seen [2]string
	said []string
	// production permits an app that asks the production directory of Let's Encrypt.
	production bool
}

func newFake() *fake {
	return &fake{apps: []*fakeApp{{id: "foreign1", name: "production-app", endpoints: []string{"foreign-endpoint"}}}}
}

func (f *fake) Run(ctx context.Context, dir string, args []string) (host.Reply, error) {
	call := strings.Join(args, " ")
	if f.hook != nil {
		f.hook(call)
	}
	if ctx.Err() != nil {
		return host.Reply{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	out, code := f.answer(dir, args, call)
	if f.lose != "" && strings.Contains(call, f.lose) {
		f.lose = ""
		return host.Reply{}, errors.New("no answer")
	}
	return host.Reply{Out: []byte(out), Code: code}, nil
}

func text(v any) (string, int) {
	b, _ := json.Marshal(v)
	return string(b), 0
}

// endpoint has the fields and the forms that the CLI 0.22.0 gave on the platform.
func (f *fake) endpoint(id string) object {
	e := object{"id": id, "container": database, "name": anycast, "type": anycast, "host": public + ":5432", "ssl": nil, "ports": "5432\u21925432"}
	change := map[string]object{
		"cdn":               {"type": "cdn"},
		"type case":         {"type": "Anycast"},
		"tls of platform":   {"ssl": true},
		"ssl is false":      {"ssl": false},
		"other container":   {"container": "sidecar"},
		"other port":        {"ports": "5433\u21925432"},
		"two ports":         {"ports": "5432\u21925432, 22\u219222"},
		"no public port":    {"ports": "5432"},
		"ports are a list":  {"ports": []string{"5432\u21925432"}},
		"new field":         {"note": hunter},
		"private address":   {"host": "10.0.0.1:5432"},
		"no address":        {"host": ""},
		"null address":      {"host": nil},
		"host is a name":    {"host": "app.example.com"},
		"host without port": {"host": public},
		"host, other port":  {"host": public + ":5433"},
		"host is IPv6":      {"host": "[2606:4700::1]:5432"},
		"unknown type+host": {"type": "Anycast", "host": "app.example.com"},
	}
	maps.Copy(e, change[f.fault])
	if f.temporary > 0 {
		f.temporary--
		e["host"] = "app.example.com"
	}
	switch f.fault {
	case "no ssl field":
		delete(e, "ssl")
	case "old simulated form":
		// SIMULATED: this form was invented before the preflight. The CLI never gave it.
		return object{"key": id, "kind": "ANY", "reach": []object{{"ip": public}}, "open": []object{{"out": 5432, "in": 5432}}}
	}
	return e
}

func (f *fake) answer(dir string, args []string, call string) (string, int) {
	is := func(words string) bool { return strings.HasPrefix(call+" ", words+" ") }
	id := ""
	if i := slices.Index(args, "--id"); i >= 0 {
		id = args[i+1]
	} else if is("api GET") {
		id, _, _ = strings.Cut(strings.TrimPrefix(args[2], "/mc/apps/"), "/")
	}
	var a *fakeApp
	if i := slices.IndexFunc(f.apps, func(a *fakeApp) bool { return a.id == id }); i >= 0 {
		a = f.apps[i]
	}
	switch {
	case is("--version"):
		return platform.HelpVersion + " linux-x64\n", 0
	case is("apps list"):
		list := []object{}
		for _, a := range f.apps {
			list = append(list, object{"id": a.id, "name": a.name, "status": "active"})
		}
		return text(list)
	case is("apps deploy"):
		return f.deploy(dir)
	case is("apps volumes list") && a == nil:
		return "[]", 0
	case is("api GET") && a == nil:
		instance := "/v3/apps/" + id
		if f.fault == "app vanishes, other 404" {
			instance = "/v3/apps/other"
		}
		out, _ := text(object{"error": object{"title": "Not Found", "status": 404, "instance": instance}, "status": 404})
		return out, 1
	case a == nil || a.name == "production-app":
		return hunter, 1
	case is("api GET") && strings.Contains(call, "/logs?"):
		return f.logs(args[2])
	case is("api GET"):
		return text(object{"id": a.id, "name": a.name, "env": hunter})
	case is("apps volumes list") && a.volume == "":
		return "[]", 0
	case is("apps volumes list"):
		return text([]object{{"id": a.volume, "name": volumeName, "size": volumeGB, "attachedInstancesCount": 1,
			"volumeInstances": []object{{"region": a.region, "status": "attached"}}}})
	case is("apps endpoints list"):
		list := []object{}
		for _, id := range a.endpoints {
			list = append(list, f.endpoint(id))
		}
		return text(list)
	case is("apps endpoints add"):
		if f.fault == "add has no effect" {
			return hunter, 0
		}
		if f.fault == "add fails" {
			return hunter, 1
		}
		f.number++
		a.endpoints = append(a.endpoints, fmt.Sprintf("endpoint-%d", f.number))
		if f.fault == "two endpoints" {
			a.endpoints = append(a.endpoints, "endpoint-more")
		}
		a.pod++
		if f.fault == "other volume" {
			a.volume += "x"
		}
		// The recorded answer. It has no ID and no address.
		return text(object{"type": anycast, "containerPort": 5432, "publicPort": 5432})
	case is("apps endpoints remove"):
		if strings.HasPrefix(f.fault, "app vanishes") {
			f.apps = slices.DeleteFunc(f.apps, func(x *fakeApp) bool { return x == a })
			return hunter, 1
		}
		if f.fault == "endpoint stays" {
			return hunter, 1
		}
		a.endpoints = slices.DeleteFunc(a.endpoints, func(e string) bool { return e == args[3] })
		return hunter, 0
	case is("apps show"):
		_, digest, _ := strings.Cut(a.image, "@")
		return text(object{"id": a.id, "name": a.name, "status": "active", "containerInstances": []object{{"podId": a.podName()}},
			"containerTemplates": []object{{"name": database, "image": platform.Shown(a.image), "imageDigest": digest, "imageRegistryId": a.registry, "env": hunter}}})
	case is("apps undeploy"):
		return hunter, 0
	case is("apps delete"):
		if f.fault != "app stays" {
			f.apps = slices.DeleteFunc(f.apps, func(x *fakeApp) bool { return x == a })
		}
		return hunter, 0
	case is("apps env push"):
		file, _ := os.ReadFile(args[3])
		a.env, a.started, f.seen = maps.Clone(a.env), a.started+"1", [2]string{} // A new container.
		for line := range strings.Lines(string(file)) {
			name, value, _ := strings.Cut(strings.TrimSpace(line), "=")
			a.env[name] = value
		}
		a.pod++
		f.look(a)
		f.said = nil // The first pair is no change.
		return hunter, 0
	case is("apps console") && strings.Contains(args[len(args)-1], ownDir) && strings.HasSuffix(args[slices.Index(args, "--pod")+1], a.podName()):
		return f.script(a, args[len(args)-1])
	case is("apps console"):
		if args[slices.Index(args, "--pod")+1] != a.podName() || !strings.Contains(args[len(args)-1], factsScript) {
			return hunter, 1
		}
		list, print := rules(a.allow), a.print()
		switch f.fault {
		case "open list":
			list["rule_3"] = "hostssl_0.0.0.0_0.0.0.0_scram-sha-256"
		case "more rules":
			list["rule_4"] = "host_10.0.0.0_255.0.0.0_scram-sha-256"
		case "self-signed inside":
			print = witness.Fingerprint([]byte("other"))
		}
		out := "login text\n" + begin + "\nfingerprint=" + print + "\nsystem_id=" + system + "\n"
		for k, v := range list {
			out += k + "=" + v + "\n"
		}
		return strings.ReplaceAll(out+"@tls exit=0\n", "\n", "\r\n"), 0
	}
	return hunter, 1
}

// ownFolders is the parent of the folders for ownDir. TestMain removes it.
var ownFolders string

// script really runs a script for the files, in a folder of this computer. Then the image
// looks at the files.
func (f *fake) script(a *fakeApp, script string) (string, int) {
	if f.own == "" {
		f.own, _ = os.MkdirTemp(ownFolders, "")
	}
	out, err := exec.Command("bash", "-c", strings.ReplaceAll(script, ownDir, f.own)).Output()
	if err != nil {
		return hunter, 1
	}
	f.look(a)
	return string(out), 0
}

// look is one look of the image at the files.
func (f *fake) look(a *fakeApp) {
	certificate, _ := os.ReadFile(filepath.Join(f.own, "certificate.pem"))
	key, _ := os.ReadFile(filepath.Join(f.own, "key.pem"))
	now := [2]string{string(certificate), string(key)}
	if a.env["TLS_CERTIFICATE_FILE"] != ownDir+"/certificate.pem" || a.env["TLS_KEY_FILE"] != ownDir+"/key.pem" || a.env["TLS_CERTIFICATE"]+a.env["TLS_KEY"] != "" || now == f.seen {
		return
	}
	first := f.seen[0] == ""
	f.seen = now
	pair, err := tls.X509KeyPair(certificate, key)
	if err != nil {
		if f.fault != "no MP607" {
			f.said = append(f.said, "[magic] WARNING MP607: SIMULATED", "[magic] - The reason: the private key does not belong to the first certificate.")
		}
		if f.fault != "wrong pair ends the old one" {
			return
		}
		p, _ := newPair(witness.ServerName(a.name[8:16]), time.Now())
		now = [2]string{p.certificate, p.key}
	} else {
		if f.fault != "no MP608" {
			f.said = append(f.said, "[magic] INFO MP608: SIMULATED")
		}
		f.said = append(f.said, "[magic] - The SHA-256 fingerprint is "+witness.Fingerprint(pair.Certificate[0])+".")
	}
	switch {
	case first:
	case f.fault == "certificate stays":
		return
	case strings.HasPrefix(f.fault, "Postgres stops"):
		a.started += "1"
	}
	a.secrets["SECRET_TLS_CERTIFICATE"], a.secrets["SECRET_TLS_KEY"] = now[0], now[1]
}

func (a *fakeApp) podName() string { return fmt.Sprintf("pod-%s-%d", a.id, a.pod) }

func (a *fakeApp) print() string {
	b, _ := pem.Decode([]byte(a.secrets["SECRET_TLS_CERTIFICATE"]))
	if b == nil {
		return "none"
	}
	return witness.Fingerprint(b.Bytes)
}

var secretLine = regexp.MustCompile(`(?s)(SECRET_[A-Z_]+)=(?:"([^"\\]+)"|([^\s"#\\]+))\n`)

func (f *fake) deploy(dir string) (string, int) {
	var file struct {
		App struct {
			Name       string
			Regions    []string
			Containers map[string]struct {
				Image, Registry string
				Env             map[string]string
				Endpoints       []struct {
					Ports []struct{ Public, Container int }
				}
			}
		}
	}
	settings, _ := os.ReadFile(filepath.Join(dir, "bunny.jsonc"))
	env, _ := os.ReadFile(filepath.Join(dir, ".env"))
	// The guard of the test host refuses a different first field.
	if json.Unmarshal(settings, &file, json.MatchCaseInsensitiveNames(true)) != nil || !regexp.MustCompile(`"app":\s*\{\s*"name"`).Match(settings) {
		return hunter, 1
	}
	db := file.App.Containers[database]
	var ports []string
	for _, e := range db.Endpoints {
		for _, p := range e.Ports {
			ports = append(ports, fmt.Sprintf("%d\u2192%d", p.Public, p.Container))
		}
	}
	if len(ports) > 1 && db.Env["ACME_DIRECTORY"] != noDirectory && !f.production {
		// The image would ask the production directory of Let's Encrypt.
		return hunter, 1
	}
	f.regions = append(f.regions, file.App.Regions...)
	f.number++
	a := &fakeApp{env: db.Env, ports: strings.Join(ports, ", "), id: fmt.Sprintf("SIM%d", f.number), name: file.App.Name, region: file.App.Regions[0], image: db.Image, registry: db.Registry, started: "1",
		allow: db.Env["ALLOWED_IPS"], secrets: map[string]string{}}
	a.volume = "volume-" + a.id
	for n := range db.Endpoints {
		a.endpoints = append(a.endpoints, fmt.Sprintf("endpoint-of-file-%d", n))
	}
	for _, m := range secretLine.FindAllStringSubmatch(string(env), -1) {
		a.secrets[m[1]] = m[2] + m[3]
	}
	if f.fault == "public at once" {
		a.endpoints = []string{"endpoint-early"}
	}
	f.apps = append(f.apps, a)
	return hunter, 0
}

func (f *fake) logs(path string) (string, int) {
	word, _, _ := strings.Cut(path[strings.Index(path, "=")+1:], "&")
	counts := slices.ContainsFunc(needles[:], func(n [2]string) bool { return n[0] == word })
	switch {
	case !counts: // These faults are only for LogCounts.
	case f.fault == "log form":
		return "<html>" + hunter, 0
	case f.fault == "log error":
		return hunter, 1
	case f.fault == "log silent":
		return "[]", 0
	}
	list := []object{}
	for _, l := range append(slices.Clone(f.said), "password "+hunter, "[magic] INFO MP605: Computers outside the app can connect.",
		`FATAL:  no pg_hba.conf entry for host "`+first+`", user "postgres"`, `FATAL:  password authentication failed for user "postgres"`) {
		if strings.Contains(l, word) {
			list = append(list, object{"message": object{"text": l}})
		}
	}
	return text(object{"items": list})
}

// Postgres --------------------------------------------------------------------

// dial is a client with this source address.
func (f *fake) dial(source string) Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		refused := &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		if network != "tcp4" || address != public+":5432" {
			return nil, refused
		}
		// After the deletion, the last app can stay reachable by a fault.
		i := slices.IndexFunc(f.apps, func(a *fakeApp) bool { return a.id != "foreign1" && a.id != issuerID && len(a.endpoints) > 0 })
		if i >= 0 {
			f.open = f.apps[i]
		} else if f.fault != "address stays" || f.open == nil {
			if f.fault == "network is down" && f.open != nil {
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ENETUNREACH}
			}
			return nil, refused
		}
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		defer l.Close()
		client, err := net.Dial("tcp", l.Addr().String())
		if err != nil {
			return nil, err
		}
		server, err := l.Accept()
		if err != nil {
			return nil, err
		}
		// A copy, because the certificate and the list can change during the connection.
		now := *f.open
		if f.late > 0 {
			f.late--
			now = *f.before
		}
		now.secrets = maps.Clone(now.secrets)
		go f.serve(server, &now, source, f.fault)
		return client, nil
	}
}

func (f *fake) serve(conn net.Conn, a *fakeApp, source, fault string) {
	defer func() { conn.Close() }()
	switch {
	case fault == "hidden address":
		source = "10.0.0.1"
	case fault == "loopback proxy":
		source = "127.0.0.1"
	case fault == "other computer" && source == first:
		source = "9.9.9.10"
	}
	b := pgproto3.NewBackend(conn, conn)
	send := func(m ...pgproto3.BackendMessage) bool {
		for _, x := range m {
			b.Send(x)
		}
		return b.Flush() == nil
	}
	refuse := func(code, text string) {
		send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: code, Message: text})
	}
	m, err := b.ReceiveStartupMessage()
	if err != nil {
		return
	}
	var state *tls.ConnectionState
	var leaf []byte
	if _, ok := m.(*pgproto3.SSLRequest); ok {
		if fault == "no tls" {
			conn.Write([]byte("N"))
			return
		}
		certificate, key := a.secrets["SECRET_TLS_CERTIFICATE"], a.secrets["SECRET_TLS_KEY"]
		if fault == "other certificate" {
			// The same name, but from a different authority.
			p, _ := newPair(witness.ServerName(a.name[8:16]), time.Now())
			certificate, key = p.certificate, p.key
		}
		own, err := tls.X509KeyPair([]byte(certificate), []byte(key))
		if err != nil {
			return
		}
		if fault == "chain is cut" {
			own.Certificate = own.Certificate[:1]
		}
		conn.Write([]byte("S"))
		secure := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{own}})
		if secure.Handshake() != nil {
			return
		}
		s := secure.ConnectionState()
		state, leaf, conn = &s, own.Certificate[0], secure
		b = pgproto3.NewBackend(conn, conn)
		if m, err = b.ReceiveStartupMessage(); err != nil {
			return
		}
	}
	if _, ok := m.(*pgproto3.StartupMessage); !ok {
		return
	}
	listed := source == a.allow || a.allow == everybody || source == "127.0.0.1" || fault == "list has no effect"
	if fault == "only the first computer" {
		listed = source == first
	}
	if state == nil && fault != "plain works" || state != nil && !listed {
		word := "SSL encryption"
		if state == nil {
			word = "no encryption"
		}
		refuse("28000", fmt.Sprintf(`no pg_hba.conf entry for host "%s", user "postgres", database "postgres", %s`, source, word))
		return
	}
	f.mu.Lock()
	f.passwords++
	f.mu.Unlock()
	if !send(&pgproto3.AuthenticationSASL{AuthMechanisms: []string{"SCRAM-SHA-256-PLUS", "SCRAM-SHA-256"}}) {
		return
	}
	if !f.scram(b, send, a.secrets["SECRET_POSTGRES_PASSWORD"], leaf) {
		if fault == "any password" {
			send(&pgproto3.AuthenticationOk{}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
			return
		}
		refuse("28P01", `password authentication failed for user "postgres"`)
		return
	}
	f.mu.Lock()
	f.logins++
	f.mu.Unlock()
	send(&pgproto3.AuthenticationOk{}, &pgproto3.ParameterStatus{Name: "standard_conforming_strings", Value: "on"},
		&pgproto3.ParameterStatus{Name: "client_encoding", Value: "UTF8"}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	for {
		m, err := b.Receive()
		if err != nil {
			return
		}
		q, ok := m.(*pgproto3.Query)
		if ok && q.String == witness.ClientQuery {
			send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("a"), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1}}},
				&pgproto3.DataRow{Values: [][]byte{[]byte(source)}}, &pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
			continue
		}
		if !ok || q.String != sessionQuery {
			return
		}
		// A new start ends each connection from before it.
		f.mu.Lock()
		started := f.open.started
		f.mu.Unlock()
		if fault == "Postgres stops, but a connection continues" {
			a.started = started
		} else if started != a.started && !a.old {
			return
		}
		id := system
		if fault == "other database" {
			id = "7"
		}
		var fields []pgproto3.FieldDescription
		for _, n := range []string{"a", "b", "c", "d", "e"} {
			fields = append(fields, pgproto3.FieldDescription{Name: []byte(n), DataTypeOID: 25, DataTypeSize: -1, TypeModifier: -1})
		}
		send(&pgproto3.RowDescription{Fields: fields},
			&pgproto3.DataRow{Values: [][]byte{[]byte(id), []byte("true"), []byte(tls.VersionName(state.Version)), []byte(source), []byte(a.started)}},
			&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
	}
}

// scram accepts only a login that is bound to the certificate.
func (f *fake) scram(b *pgproto3.Backend, send func(...pgproto3.BackendMessage) bool, password string, leaf []byte) bool {
	client, err := scram.SHA256.NewClient("", password, "")
	if err != nil {
		return false
	}
	stored, err := client.GetStoredCredentialsWithError(scram.KeyFactors{Salt: "0123456789abcdef", Iters: 4096})
	if err != nil {
		return false
	}
	server, err := scram.SHA256.NewServer(func(string) (scram.StoredCredentials, error) { return stored, nil })
	if err != nil {
		return false
	}
	sum := sha256.Sum256(leaf)
	talk := server.NewConversationWithChannelBindingRequired(scram.ChannelBinding{Type: scram.ChannelBindingTLSServerEndpoint, Data: sum[:]})
	b.SetAuthType(pgproto3.AuthTypeSASL)
	m, err := b.Receive()
	if err != nil {
		return false
	}
	begin, ok := m.(*pgproto3.SASLInitialResponse)
	if !ok || begin.AuthMechanism != "SCRAM-SHA-256-PLUS" {
		return false
	}
	reply, err := talk.Step(string(begin.Data))
	if err != nil || !send(&pgproto3.AuthenticationSASLContinue{Data: []byte(reply)}) {
		return false
	}
	b.SetAuthType(pgproto3.AuthTypeSASLContinue)
	if m, err = b.Receive(); err != nil {
		return false
	}
	end, ok := m.(*pgproto3.SASLResponse)
	if !ok {
		return false
	}
	if reply, err = talk.Step(string(end.Data)); err != nil || !talk.Valid() {
		return false
	}
	return send(&pgproto3.AuthenticationSASLFinal{Data: []byte(reply)})
}
