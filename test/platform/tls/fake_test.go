package tls

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/pem"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/xdg-go/scram"

	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/base/standin"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const (
	hunter = standin.Hunter
	// These addresses only select a client or the server in memory. No test uses the
	// network: each connection goes to this computer.
	first  = "9.9.9.9"
	second = "8.8.8.8"
	public = "1.1.1.1"
	system = "7400"
)

type object = standin.Object

// fakeApp is what runs in an app of the account.
type fakeApp struct {
	*standin.App
	// ports is how the list writes the ports of the endpoint in the settings.
	ports string
	// certificate and key are what Postgres shows, and allow is its list.
	certificate, key, allow string
	// started is the start of Postgres. old is a container that a new one replaces now.
	started string
	old     bool
}

// env has the settings of the database, with the values of the secrets.
func (a *fakeApp) env() map[string]string { return a.Containers[database].Env }

func (a *fakeApp) print() string {
	b, _ := pem.Decode([]byte(a.certificate))
	if b == nil {
		return "none"
	}
	return witness.Fingerprint(b.Bytes)
}

// fake is the common account with the answers of the containers, Postgres, and the faults of this
// tool. Its TLS and its login are real, but it proves nothing about the platform or about the image.
type fake struct {
	*standin.Account
	inApp map[string]*fakeApp // By the ID of the app.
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
}

func newFake() *fake {
	f := &fake{Account: standin.New(), inApp: map[string]*fakeApp{}}
	f.Deployed, f.Console, f.Logs = f.deployed, f.console, f.logs
	return f
}

// add puts an app into the account that no command of the test creates.
func (f *fake) add(a *fakeApp) {
	f.Apps = append(f.Apps, a.App)
	f.inApp[a.ID] = a
}

// find returns the app of the run with this container, or nil.
func (f *fake) find(container string) *fakeApp {
	for _, app := range f.Apps {
		if _, ok := app.Containers[container]; ok && f.inApp[app.ID] != nil {
			return f.inApp[app.ID]
		}
	}
	return nil
}

// Run is the account with the faults of this tool that are not in a container.
func (f *fake) Run(ctx context.Context, dir string, args []string) (base.Reply, error) {
	var kept []object
	f.Mu.Lock()
	a := f.find(database)
	if a != nil {
		kept = a.Endpoints
	}
	f.Mu.Unlock()
	reply, err := f.Account.Run(ctx, dir, args)
	if err != nil {
		return reply, err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	is := func(words string) bool { return strings.HasPrefix(strings.Join(args, " "), words+" ") }
	switch host := []byte(public + ":5432"); {
	case f.temporary > 0 && is("apps endpoints list") && bytes.Contains(reply.Out, host):
		f.temporary--
		reply.Out = bytes.Replace(reply.Out, host, []byte("app.example.com"), 1)
	case f.Fault == "add fails" && is("apps endpoints add"):
		reply = base.Reply{Out: []byte(hunter), Code: 1}
	case f.Fault == "endpoint stays" && is("apps endpoints remove"):
		a.Endpoints, reply = kept, base.Reply{Out: []byte(hunter), Code: 1}
	case strings.HasPrefix(f.Fault, "app vanishes") && is("apps endpoints remove"):
		f.Apps = slices.DeleteFunc(f.Apps, func(a *standin.App) bool { return slices.Contains(args, a.ID) })
		reply = base.Reply{Out: []byte(hunter), Code: 1}
	case f.Fault == "app vanishes, other 404":
		reply.Out = regexp.MustCompile(`"/v3/apps/[^"]+"`).ReplaceAll(reply.Out, []byte(`"/v3/apps/other"`))
	}
	return reply, nil
}

// endpoint adds the address, and the faults of one endpoint. All fields have the form that the CLI
// 0.22.0 gave on the platform.
func (f *fake) endpoint(e object) object {
	e = maps.Clone(e)
	number, _, _ := strings.Cut(e["ports"].(string), "→")
	e["host"] = public + ":" + number
	maps.Copy(e, map[string]object{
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
	}[f.Fault])
	switch f.Fault {
	case "no ssl field":
		delete(e, "ssl")
	case "old simulated form":
		// SIMULATED: this form was invented before the preflight. The CLI never gave it.
		return object{"key": e["id"], "kind": "ANY", "reach": []object{{"ip": public}}, "open": []object{{"out": 5432, "in": 5432}}}
	}
	return e
}

// planned returns the endpoint from the settings of a new app, and how the list writes its ports.
func planned(a *standin.App, container string) (list []object, ports string) {
	for _, e := range a.Containers[container].Endpoints {
		var all []string
		for _, p := range e["ports"].([]any) {
			p := p.(object)
			all = append(all, fmt.Sprintf("%v\u2192%v", p["public"], p["container"]))
		}
		ports = strings.Join(all, ", ")
		list = append(list, object{"id": "endpoint-of-" + a.ID, "container": container, "name": e["name"], "type": e["type"], "ssl": nil, "ports": ports})
	}
	return list, ports
}

// double has the common fault of a second app. Here only the first deployment can create it.
func (f *fake) double(app *standin.App) {
	if f.Broken("second app") {
		f.Apps = append(f.Apps, &standin.App{ID: app.ID + "-2", Name: app.Name})
	}
}

// deployed starts the container of the database.
func (f *fake) deployed(_ string, app, before *standin.App) {
	a := f.inApp[app.ID]
	if before == nil {
		a = &fakeApp{App: app, started: "1"}
		f.inApp[app.ID] = a
		a.Endpoints, a.ports = planned(app, database)
		for i, e := range a.Endpoints {
			a.Endpoints[i] = f.endpoint(e)
		}
		if f.Fault == "public at once" {
			a.Endpoints = []object{{"id": "endpoint-early"}}
		}
		f.double(app)
	} else {
		a.started += "1"
		if f.Broken("other volume") || f.Broken("new volume") {
			a.Volumes = slices.Clone(a.Volumes)
			a.Volumes[0].ID += "x"
		}
		if n := len(before.Endpoints); len(a.Endpoints) > n {
			a.Pods++ // A live run kept the instance. No text promises this, so the tool must also find a new one.
			switch a.Endpoints[n] = f.endpoint(a.Endpoints[n]); f.Fault {
			case "add fails", "add has no effect":
				a.Endpoints = nil
			case "two endpoints":
				a.Endpoints = append(a.Endpoints, object{"id": "endpoint-more"})
			}
		}
	}
	env := a.env()
	a.allow, a.certificate, a.key = env["ALLOWED_IPS"], cmp.Or(env["TLS_CERTIFICATE"], a.certificate), cmp.Or(env["TLS_KEY"], a.key)
	f.seen = [2]string{}
	f.look(a)
	f.said = nil // The first pair is no change.
}

func (f *fake) console(app *standin.App, _, script string) (string, int) {
	a := f.inApp[app.ID]
	if strings.Contains(script, ownDir) {
		return f.script(a, script)
	}
	if strings.Contains(script, listenerScript) {
		listen := "localhost"
		if a.allow != everybody || f.Fault == "public listener" {
			listen = "0.0.0.0"
		}
		return begin + "\nsystem_id=" + system + "\nlisten=" + listen + "\n@tls exit=0\n", 0
	}
	if !strings.Contains(script, factsScript) {
		return hunter, 1
	}
	list, print := rules(a.allow), a.print()
	switch f.Fault {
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
	return out + "@tls exit=0\n", 0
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
	if a.env()["TLS_CERTIFICATE_FILE"] != ownDir+"/certificate.pem" || a.env()["TLS_KEY_FILE"] != ownDir+"/key.pem" || a.env()["TLS_CERTIFICATE"]+a.env()["TLS_KEY"] != "" || now == f.seen {
		return
	}
	first := f.seen[0] == ""
	f.seen = now
	pair, err := tls.X509KeyPair(certificate, key)
	if err != nil {
		if f.Fault != "no MP607" {
			f.said = append(f.said, "[magic] WARNING MP607: SIMULATED", "[magic] - The reason: the private key does not belong to the first certificate.")
		}
		if f.Fault != "wrong pair ends the old one" {
			return
		}
		p, _ := newPair(witness.ServerName(a.Name[8:16]), time.Now())
		now = [2]string{p.certificate, p.key}
	} else {
		if f.Fault != "no MP608" {
			f.said = append(f.said, "[magic] INFO MP608: SIMULATED")
		}
		f.said = append(f.said, "[magic] - The SHA-256 fingerprint is "+witness.Fingerprint(pair.Certificate[0])+".")
	}
	switch {
	case first:
	case f.Fault == "certificate stays":
		return
	case strings.HasPrefix(f.Fault, "Postgres stops"):
		a.started += "1"
	}
	a.certificate, a.key = now[0], now[1]
}

func (f *fake) logs(_ *standin.App, path string) (string, int) {
	word, _, _ := strings.Cut(path[strings.Index(path, "=")+1:], "&")
	counts := slices.ContainsFunc(needles[:], func(n [2]string) bool { return n[0] == word })
	switch {
	case !counts: // These faults are only for LogCounts.
	case f.Fault == "log form":
		return "<html>" + hunter, 0
	case f.Fault == "log error":
		return hunter, 1
	case f.Fault == "log silent":
		return "[]", 0
	}
	list := []object{}
	for _, l := range append(slices.Clone(f.said), "password "+hunter, "[magic] INFO MP605: Computers outside the app can connect.",
		`FATAL:  no pg_hba.conf entry for host "`+first+`", user "postgres"`, `FATAL:  password authentication failed for user "postgres"`) {
		if strings.Contains(l, word) {
			list = append(list, object{"message": object{"text": l}})
		}
	}
	return standin.Text(object{"items": list})
}

// Postgres --------------------------------------------------------------------

// dial is a client with this source address.
func (f *fake) dial(source string) Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		f.Mu.Lock()
		defer f.Mu.Unlock()
		refused := &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
		if network != "tcp4" {
			return nil, refused
		}
		// After the deletion, the last app can stay reachable by a fault.
		if a := f.find(database); a != nil && !a.Stopped && len(a.Endpoints) > 0 {
			f.open = a
		} else if f.Fault != "address stays" || f.open == nil {
			if f.Fault == "network is down" && f.open != nil {
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ENETUNREACH}
			}
			return nil, refused
		}
		want := public + ":5432"
		if f.open.ports == "6432→5432" {
			want = public + ":6432"
			if f.open.allow == everybody && f.Fault != "open default" {
				return nil, refused
			}
		}
		if address != want {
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
		go f.serve(server, &now, source, f.Fault)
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
		certificate, key := a.certificate, a.key
		if fault == "other certificate" {
			// The same name, but from a different authority.
			p, _ := newPair(witness.ServerName(a.Name[8:16]), time.Now())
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
	if fault == "refuse listed" && source == first {
		listed = false
	}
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
	f.Mu.Lock()
	f.passwords++
	f.Mu.Unlock()
	if !send(&pgproto3.AuthenticationSASL{AuthMechanisms: []string{"SCRAM-SHA-256-PLUS", "SCRAM-SHA-256"}}) {
		return
	}
	if !f.scram(b, send, a.Secrets["SECRET_POSTGRES_PASSWORD"], leaf) {
		if fault == "any password" {
			send(&pgproto3.AuthenticationOk{}, &pgproto3.ReadyForQuery{TxStatus: 'I'})
			return
		}
		refuse("28P01", `password authentication failed for user "postgres"`)
		return
	}
	f.Mu.Lock()
	f.logins++
	f.Mu.Unlock()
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
		f.Mu.Lock()
		started := f.open.started
		f.Mu.Unlock()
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
