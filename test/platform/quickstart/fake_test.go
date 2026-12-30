package quickstart

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

// The stand-in for the CLI is this test program. One file has the account of bunny.net.

const fakeVersion = "0.25.1"

type fakeApp struct {
	ID, Name, Image, Registry string
	Region                    string
	Env                       map[string]map[string]string // Of each container.
	App, Admin                string                       // The passwords in the database.
	Database                  bool                         // The database "app" exists.
	Host                      string                       // The public address.
	Row                       string                       // The data from before the backups.
	Volume                    string                       // Its name.
	Looks, Asked              int
}

type account struct {
	Apps  map[string]*fakeApp
	Zones map[string]string // The name and the key. A second zone has a word before the name.
	// Places has the region of each new zone, with its name. A zone of an old run is in DE.
	Places map[string]string
	Calls  []string
}

func TestMain(m *testing.M) {
	if os.Getenv("STANDIN_DOCKER") != "" {
		os.Exit(docker(os.Args[1:]))
	}
	if home := os.Getenv("STANDIN"); home != "" {
		os.Exit(bunny(home, os.Args[1:]))
	}
	if home := os.Getenv("QUICKSTART_TOOL"); home != "" { // The tool in its own process, for a kill.
		must(0, os.WriteFile(filepath.Join(home, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600))
		c := config(home)
		c.Log = os.Stdout
		_, err := Run(context.Background(), c)
		fmt.Println("the tool was not killed:", err)
		os.Exit(1)
	}
	bin := must(os.MkdirTemp("", "quickstart"))
	must(0, os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nGORACE=atexit_sleep_ms=0 STANDIN_DOCKER=yes exec '"+must(os.Executable())+"' \"$@\"\n"), 0o700))
	must(0, os.Setenv("PATH", bin+":"+os.Getenv("PATH")))
	must(0, os.Setenv(callerKey, "secret"))
	code := m.Run()
	os.RemoveAll(bin)
	os.Exit(code)
}

// callerKey is in the environment of the tool, and must never reach the CLI.
const callerKey = "BUNNYNET_API_KEY"

// publicHost is an address for examples. No computer has it.
const publicHost = "203.0.113.7"

// docker is the client on the own computer. It finds the account above its home folder.
func docker(args []string) int {
	if strings.Join(args, " ") == "pull -q "+psqlImage {
		return 0
	}
	home := os.Getenv("HOME")
	for home != "/" {
		if _, err := os.Stat(filepath.Join(home, "account.json")); err == nil {
			break
		}
		home = filepath.Dir(home)
	}
	m := regexp.MustCompile(`^run --rm -it -e PGCONNECT_TIMEOUT=10 ` + psqlImage + ` psql host=(\S+) user=postgres dbname=postgres sslmode=require$`).FindStringSubmatch(strings.Join(args, " "))
	if m == nil || home == "/" || !strings.HasPrefix(must(os.Readlink("/proc/self/fd/0")), "/dev/pts/") {
		fmt.Println("docker: unknown command, or no terminal")
		return 125
	}
	mode, admin := string(must(os.ReadFile(filepath.Join(home, "mode")))), ""
	change(home, func(a *account) {
		a.Calls = append(a.Calls, "psql")
		for _, x := range a.Apps {
			if x.Host == m[1] && mode != "closed" {
				admin = x.Admin
			}
		}
	})
	if admin == "" {
		fmt.Printf("psql: error: connection to server at %q, port 5432 failed: Connection refused\n", m[1])
		return 2
	}
	in := bufio.NewReader(os.Stdin)
	fmt.Print("Password for user postgres: ")
	if password, _ := in.ReadString('\n'); strings.TrimSpace(password) != admin {
		fmt.Println("psql: error: FATAL:  password authentication failed for user \"postgres\"")
		return 2
	}
	fmt.Print("psql (19.0)\nSSL connection (protocol: TLSv1.3)\n\npostgres=# ")
	if line, _ := in.ReadString('\n'); strings.TrimSpace(line) == "SELECT version();" && mode != "no answer" {
		fmt.Print(" PostgreSQL 19.0 (Debian)\n(1 row)\n\npostgres=# ")
	} else {
		fmt.Print("ERROR:  unknown query\npostgres=# ")
	}
	if line, _ := in.ReadString('\n'); strings.TrimSpace(line) != "select ssl, version from pg_stat_ssl where pid=pg_backend_pid();" {
		return 1
	}
	if mode == "no TLS" {
		fmt.Print(" f   |\n(1 row)\n\npostgres=# ")
	} else {
		fmt.Print(" t   | TLSv1.3\n(1 row)\n\npostgres=# ")
	}
	if line, _ := in.ReadString('\n'); strings.TrimSpace(line) != "create table before_backups (run bigint);" {
		return 1
	}
	if mode == "no table" {
		fmt.Print("ERROR: permission denied\npostgres=# ")
	} else {
		fmt.Print("CREATE TABLE\npostgres=# ")
	}
	line, _ := in.ReadString('\n')
	insert := regexp.MustCompile(`^insert into before_backups values \(([0-9]+)\) returning run;$`).FindStringSubmatch(strings.TrimSpace(line))
	if insert == nil {
		return 1
	}
	change(home, func(a *account) {
		for _, x := range a.Apps {
			if x.Host == m[1] {
				x.Row = insert[1]
			}
		}
	})
	row := insert[1]
	if mode == "wrong row" {
		row = "0"
	}
	fmt.Printf(" %s\n(1 row)\n\nINSERT 0 1\npostgres=# ", row)
	in.ReadString('\n')
	return 0
}

// dial is the network of the own computer. The address answers while its app is there.
func dial(home string) func(context.Context, string, string) (net.Conn, error) {
	return func(_ context.Context, _, address string) (net.Conn, error) {
		mode, _ := os.ReadFile(filepath.Join(home, "mode"))
		open := string(mode) == "address stays"
		change(home, func(a *account) {
			a.Calls = append(a.Calls, "dial "+address)
			for _, x := range a.Apps {
				open = open || x.Host+":5432" == address
			}
		})
		if !open {
			if string(mode) == "no network" {
				return nil, &net.OpError{Op: "dial", Err: syscall.ENETUNREACH}
			}
			if string(mode) == "closed" { // The answer of a router for a public address without an app.
				return nil, &net.OpError{Op: "dial", Err: syscall.EHOSTUNREACH}
			}
			return nil, &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}
		}
		c, other := net.Pipe()
		other.Close()
		return c, nil
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// change reads the account, and saves it after do.
func change(home string, do func(*account)) *account {
	lock := must(os.OpenFile(filepath.Join(home, "lock"), os.O_CREATE|os.O_RDWR, 0o600))
	defer lock.Close()
	must(0, syscall.Flock(int(lock.Fd()), syscall.LOCK_EX))
	a := &account{Apps: map[string]*fakeApp{}, Zones: map[string]string{}, Places: map[string]string{}}
	path := filepath.Join(home, "account.json")
	if text, err := os.ReadFile(path); err == nil {
		must(0, json.Unmarshal(text, a))
	}
	do(a)
	must(0, os.WriteFile(path, must(json.Marshal(a)), 0o600))
	return a
}

func zoneID(name string) string { return strconv.Itoa(100 + len(name)) }

func variables(path string) map[string]string {
	values := map[string]string{}
	for line := range strings.Lines(string(must(os.ReadFile(path)))) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok && !strings.HasPrefix(line, "#") {
			values[name] = value
		}
	}
	return values
}

func bunny(home string, args []string) (code int) {
	mode := ""
	if text, err := os.ReadFile(filepath.Join(home, "mode")); err == nil {
		mode = string(text)
	}
	if i := slices.Index(args, "--profile"); i >= 0 {
		if args[i+1] != "test" {
			fmt.Println(`{"error":"Profile not found."}`)
			return 0
		}
		args = slices.Delete(slices.Clone(args), i, i+2)
	}
	all := strings.Join(args, " ")
	if os.Getenv(callerKey) != "" {
		fmt.Println("the key of the caller")
		return 1
	}
	if all != "--version" && os.Getenv("HOME") != home {
		fmt.Println("no login")
		return 1
	}
	option := func(name string) string {
		if i := slices.Index(args, name); i >= 0 {
			return args[i+1]
		}
		return ""
	}
	is := func(words string) bool { return strings.HasPrefix(all+" ", words+" ") }
	fail := func(text string) int { fmt.Fprintln(os.Stderr, "✖", text); return 1 }
	print := func(v any) int { fmt.Println(string(must(json.Marshal(v)))); return 0 }
	hang := func() int { time.Sleep(time.Minute); return 1 } // The tool kills the command at its limit.
	if first, rest, _ := strings.Cut(mode, ":"); (first == "fail" || first == "fail once" || first == "hang once") && is(rest) {
		again := false
		change(home, func(a *account) {
			again = slices.ContainsFunc(a.Calls, func(call string) bool { return strings.HasPrefix(call, rest+" ") })
			if first == "fail" || !again {
				a.Calls = append(a.Calls, all)
			}
		})
		if first == "hang once" && !again {
			return hang()
		}
		if first == "fail" || !again {
			return fail("an unexpected error")
		}
	}
	var link struct{ ID string }
	if text, err := os.ReadFile(".bunny/app.json"); err == nil {
		must(0, json.Unmarshal(text, &link, json.MatchCaseInsensitiveNames(true)))
	}
	change(home, func(a *account) {
		a.Calls = append(a.Calls, all)
		id := option("--id")
		if id == "" {
			id = link.ID
		}
		app := a.Apps[id]
		switch {
		case all == "--version":
			fmt.Println(map[bool]string{true: "0.22.0", false: fakeVersion}[mode == "old"] + " linux-x64")
		case is("apps registries list"):
			print([]any{map[string]any{"id": 7, "hostname": "docker.io", "username": nil, "public": true}, map[string]any{"id": 42, "hostname": "ghcr.io", "username": "robot", "public": false}})
		case is("apps list"):
			list := []any{map[string]string{"id": "foreign", "name": "production", "status": "active"}}
			for _, id := range slices.Sorted(maps.Keys(a.Apps)) {
				x := a.Apps[id]
				list = append(list, map[string]string{"id": x.ID, "name": x.Name, "status": "active"})
			}
			print(list)
		case is("storage zones list"):
			list := []any{map[string]any{"Id": 1, "Name": "production", "Region": "DE", "Password": "foreign-key", "PullZones": []any{map[string]any{"Id": 2}}}}
			pull := []any{}
			if mode == "pull zone" {
				pull = append(pull, map[string]any{"Id": 3})
			}
			for _, name := range slices.Sorted(maps.Keys(a.Zones)) {
				shown := strings.TrimPrefix(strings.TrimPrefix(name, "first-"), "second-")
				list = append(list, map[string]any{"Id": 100 + len(name), "Name": shown, "Region": cmp.Or(a.Places[shown], "DE"), "PullZones": pull})
			}
			print(list)
		case is("storage zones create"):
			a.Places[args[3]] = cmp.Or(option("--region"), "none")
			a.Zones[args[3]] = "key-" + strings.Repeat("0a1b", 8)
			if prefix := map[string]string{"second zone": "second-", "second zone is first": "first-"}[mode]; prefix != "" {
				a.Zones[prefix+args[3]] = "key"
			}
			fmt.Println("created, with the password", a.Zones[args[3]])
		case is("storage zones credentials"):
			region := strings.ToLower(a.Places[args[3]])
			fmt.Printf("Endpoint           https://%s-s3.storage.bunnycdn.com\nRegion             %s\nAccess Key ID      %s\nSecret Access Key  %s\n", region, region, args[3], a.Zones[args[3]])
		case is("storage zones delete"):
			for name := range a.Zones {
				if zoneID(name) == args[3] && len(a.Apps) == 0 && mode != "zone stays" {
					delete(a.Zones, name)
				}
			}
		case is("apps show") && app != nil:
			shown := app.Region
			if mode == "app elsewhere" {
				shown = "XX"
			}
			runs, pods := shown, []any{map[string]string{"podId": "p1"}}
			switch mode {
			case "app runs elsewhere":
				runs = "XX"
			case "no instance":
				pods = []any{}
			}
			regions := []any{map[string]any{"region": runs, "pods": []any{map[string]string{"name": "p1"}}}}
			if mode == "no location" {
				regions = []any{}
			}
			digest := (platform.Spec{Image: app.Image}).Digest()
			if mode == "wrong digest" {
				digest = "sha256:" + strings.Repeat("b", 64)
			}
			value := app.Admin
			if mode == "other password" {
				value = "other"
			}
			env := []any{map[string]string{"name": "POSTGRES_PASSWORD", "value": value}}
			db := map[string]any{"name": "db", "image": platform.Shown(app.Image), "imageDigest": digest, "environmentVariables": env}
			print(map[string]any{"id": app.ID, "name": app.Name, "containerTemplates": []any{db}, "containerInstances": pods, "overview": map[string]any{"regions": regions},
				"regionSettings": map[string]any{"allowedRegionIds": []string{shown}, "requiredRegionIds": []string{shown}}})
		case is("apps volumes list"):
			list := []any{}
			if app != nil || mode == "volume stays" {
				name := "postgres-data"
				if app != nil && app.Volume != "" {
					name = app.Volume
				}
				region := ""
				if app != nil {
					region = app.Region
				}
				if mode == "volume elsewhere" {
					region = "XX"
				}
				instances := []any{map[string]string{"region": region}}
				if mode == "volume without a location" {
					instances = []any{}
				}
				list = append(list, map[string]any{"id": "v-" + id, "name": name, "volumeInstances": instances})
			}
			print(list)
		case is("apps endpoints list"):
			if app == nil {
				code = fail("App " + id + " not found.")
				return
			}
			host := ""
			if app.Asked++; app.Host != "" && app.Asked > 2 && mode != "no address" { // The platform needs some time.
				host = app.Host + ":5432"
			}
			switch {
			case option("--output") == "json" && app.Host == "":
				print([]any{})
			case option("--output") == "json":
				print([]any{map[string]any{"id": "e1", "container": "db", "type": "anycast", "host": host, "ssl": nil, "ports": "5432→5432, 80→80"}})
			case app.Host == "":
				fmt.Println("ℹ No endpoints configured.")
			default:
				fmt.Printf(" ID  Container  Type     Host  SSL  Ports\n e1  db         anycast  %s  No   5432→5432, 80→80\n", host)
			}
		case is("api GET") && strings.HasSuffix(args[2], "/logs?limit=100"):
			x := a.Apps[filepath.Base(filepath.Dir(args[2]))]
			if x == nil || x.Admin != "SECRET_POSTGRES_PASSWORD" {
				code = fail("no refusal")
				return
			}
			lines := []string{"[magic] REFUSED MP105: POSTGRES_PASSWORD is the name of a secret.", "Received 'die' event with exit code 1 for pod p1 from Docker."}
			switch mode {
			case "no MP105":
				lines[0] = "[magic] INFO MP105: wrong level"
			case "no exit":
				lines = lines[:1]
			case "postgres starts":
				lines = append(lines, "LOG:  database system is ready to accept connections")
			case "MP201", "MP202", "MP601":
				lines = append(lines, "[magic] INFO "+mode+": unexpected")
			case "value in log":
				lines = append(lines, "password="+x.Admin)
			case "connection in log":
				lines = append(lines, "postgres://postgres:unexpected@localhost")
			case "full log":
				lines = append(lines, make([]string, 100-len(lines))...)
			}
			var items []any
			for _, line := range lines {
				items = append(items, map[string]any{"message": map[string]string{"log": line}})
			}
			print(map[string]any{"items": items})
		case is("api GET"):
			if app := a.Apps[filepath.Base(args[2])]; app != nil {
				print(map[string]string{"id": app.ID})
			} else {
				title, instance := "Not Found", "/v3/apps/"+filepath.Base(args[2])
				switch mode {
				case "404 for a different app":
					instance = "/v3/apps/other"
				case "404 with a different title":
					title = "Route Not Found"
				}
				print(map[string]any{"status": 404, "error": map[string]any{"title": title, "status": 404, "instance": instance}})
				code = 1
			}
		case is("apps delete"):
			if mode != "left" {
				delete(a.Apps, id)
			}
			if mode == "new app" && app != nil {
				a.Apps["new-"+app.Name] = &fakeApp{ID: "new-" + app.Name, Name: app.Name}
			}
		case is("apps deploy"):
			if mode != "no-dry-run" {
				code = deploy(a, slices.Contains(args, "--dry-run"), mode)
			}
		case app == nil:
			code = fail("no app")
		case is("apps env set"):
			app.Env[option("--container")][args[3]] = args[4]
		case is("apps env remove"):
			delete(app.Env[option("--container")], args[3])
		case is("apps env push"):
			if info := must(os.Stat(args[3])); info.Mode().Perm() != 0o600 {
				panic("the file with a secret is open for others")
			}
			for name, value := range variables(args[3]) {
				if !slices.Contains(args, "--dry-run") {
					app.Env[option("--container")][name] = value
				}
			}
			if !a.zoneFits(app) {
				code = fail("the zone is wrong")
			}
			if password := app.Env["db"]["POSTGRES_PASSWORD"]; password != "" {
				app.Admin = password // The new container has started.
			}
			if mode == "data lost" {
				app.Row = ""
			}
		case is("apps console") && !slices.Contains(args, "--"):
			code = shell(app)
		case is("apps console"):
			inside := args[slices.Index(args, "--")+1:]
			if app.Looks++; app.Looks < 3 || mode == "slow" {
				code = fail("Container db not found")
				return
			}
			container := option("--container")
			if container == "" && len(app.Env) == 1 { // With more than one, the CLI asks.
				container = "db"
			}
			code = command(app, container, strings.Join(inside, " "), mode)
		default:
			code = fail("unknown command")
		}
	})
	created := is("apps deploy") && !slices.Contains(args, "--dry-run")
	if mode == "wait" && created {
		must(0, os.WriteFile(filepath.Join(home, "deployed"), nil, 0o600))
	}
	if mode == "kill" && created {
		must(0, syscall.Kill(must(strconv.Atoi(string(must(os.ReadFile(filepath.Join(home, "pid")))))), syscall.SIGKILL))
		syscall.Kill(0, syscall.SIGKILL) // Also the shell of this command, so nothing writes after the kill.
	}
	if first, rest, _ := strings.Cut(mode, ":"); is(rest) { // The command did its work.
		switch first {
		case "lose":
			return fail("no answer")
		case "hang":
			return hang()
		}
	}
	return code
}

// zoneFits tells if the backups of an app have the values of a zone. Without a zone, they are off.
func (a *account) zoneFits(x *fakeApp) bool {
	env := x.Env["db"]
	if env["S3_BUCKET"]+env["S3_ENDPOINT"]+env["S3_SECRET_KEY"] == "" {
		return env["BACKUPS"] != "on"
	}
	key, ok := a.Zones[env["S3_BUCKET"]]
	return ok && key == env["S3_SECRET_KEY"] && env["S3_ENDPOINT"] == "https://"+strings.ToLower(a.Places[env["S3_BUCKET"]])+"-s3.storage.bunnycdn.com" && len(env["BACKUP_PASSPHRASE"]) == 48
}

func deploy(a *account, dry bool, mode string) int {
	text := regexp.MustCompile(`(?m)^\s*//.*$`).ReplaceAll(must(os.ReadFile("bunny.jsonc")), nil)
	var file struct {
		App struct {
			Name       string
			Regions    []string
			Containers map[string]struct {
				Image, Registry string
				Env             map[string]string
				Volumes         []struct {
					Name string
					Size int
				}
				Endpoints []struct{ Ports []struct{ Public int } }
			}
		}
	}
	if err := json.Unmarshal(text, &file, json.MatchCaseInsensitiveNames(true)); err != nil {
		fmt.Println("An unexpected error")
		return 1
	}
	if dry {
		fmt.Println("Dry run complete.")
		return 0
	}
	x := &fakeApp{ID: "id-" + file.App.Name, Name: file.App.Name, Region: strings.Join(file.App.Regions, " "), Env: map[string]map[string]string{}}
	x.Image, x.Registry = file.App.Containers["db"].Image, file.App.Containers["db"].Registry
	if v := file.App.Containers["db"].Volumes; len(v) > 0 {
		x.Volume = v[0].Name
	}
	if e := file.App.Containers["db"].Endpoints; len(e) > 0 && e[0].Ports[0].Public == 5432 || mode == "public" {
		x.Host = publicHost
	}
	var secrets map[string]string
	if strings.HasSuffix(x.Name, "-secret-name") {
		if _, err := os.Stat(".env"); !os.IsNotExist(err) || !platform.NameFirst(text) || len(file.App.Containers["db"].Endpoints) != 0 {
			return 1
		}
	} else {
		secrets = variables(".env")
	}
	for name, c := range file.App.Containers {
		x.Env[name] = map[string]string{}
		for key, value := range c.Env {
			if secret, ok := secrets[value]; ok {
				value = secret
			}
			x.Env[name][key] = value
		}
	}
	if !a.zoneFits(x) {
		fmt.Println("the zone is wrong")
		return 1
	}
	x.Admin = x.Env["db"]["POSTGRES_PASSWORD"]
	a.Apps[x.ID] = x
	if prefix := map[string]string{"second app": "second-", "second app is first": "first-"}[mode]; prefix != "" {
		second := *x // The list has the order of the IDs, so it is after or before the app "id-".
		second.ID = prefix + x.Name
		a.Apps[second.ID] = &second
	}
	must(0, os.MkdirAll(".bunny", 0o700))
	must(0, os.WriteFile(".bunny/app.json", must(json.Marshal(map[string]string{"id": x.ID})), 0o600))
	return 0
}

// command answers a command in a container.
func command(x *fakeApp, container, line, mode string) int {
	switch {
	case container == "db" && line == "magic-postgres status" && x.Env["db"]["S3_BUCKET"] == "" && mode != "backups before":
		fmt.Println("Database       running\nProtection     Backups are off. If you lose the volume, you lose all data.")
	case container == "db" && line == "magic-postgres status":
		days, last, state := x.Env["db"]["BACKUP_DAYS"], "20261226-101010F, from 2026-12-26T10:10:12Z", "Protected. S3 has your changes, except those of the last BACKUP_INTERVAL."
		if days == "" {
			days = "14"
		}
		if x.Looks < 6 {
			last, state = "none", "AT RISK. Read the lines below, and the log."
		}
		deletion := "on, for backups older than BACKUP_DAYS (" + days + "). MP318 in the log tells if old ones stay."
		if mode == "no-days" {
			deletion = "on, for backups older than BACKUP_DAYS. MP318 in the log tells if old ones stay."
		}
		if mode == "secret in the status" {
			deletion += " " + x.Env["db"]["S3_SECRET_KEY"]
		}
		fmt.Printf("Database       running\nProtection     %s\nStorage zone   %s\nBackup ID      %s\nLast backup    %s\nDeletion       %s\n", state, x.Env["db"]["S3_BUCKET"], x.ID, last, deletion)
	case container == "db" && strings.HasSuffix(line, "select run from before_backups"):
		fmt.Printf("    run\n------------\n %s\n", x.Row)
	case container == "db" && strings.Contains(line, "select version()"):
		fmt.Println(" PostgreSQL 19.0 on x86_64-pc-linux-gnu")
	case container == "app" && strings.Contains(line, "$DATABASE_URL"):
		if !x.Database || x.Env["app"]["DATABASE_URL"] != "postgres://app:"+x.App+"@localhost:5432/app" {
			fmt.Println("FATAL:  password authentication failed")
			return 2
		}
		fmt.Println("app")
	default:
		fmt.Println("unknown command")
		return 127
	}
	return 0
}

// shell is an interactive console, with a shell, psql, and the two questions for a password.
func shell(x *fakeApp) int {
	if _, err := os.Stdin.Stat(); err != nil || must(os.Readlink("/proc/self/fd/0"))[:9] != "/dev/pts/" {
		fmt.Println("apps console needs an interactive terminal.")
		return 1
	}
	var size [4]uint16
	if _, _, code := syscall.Syscall(syscall.SYS_IOCTL, 0, syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&size))); code != 0 || size[0] == 0 || size[1] == 0 {
		fmt.Println("the real CLI hangs in a terminal without a size.")
		return 1
	}
	in := bufio.NewReader(os.Stdin)
	ask := func(prompt string) (string, bool) {
		fmt.Print(prompt)
		line, err := in.ReadString('\n')
		return strings.TrimSpace(line), err == nil
	}
	login := regexp.MustCompile(`^psql -h localhost -U (app|postgres) -d (app|postgres)$`)
	for {
		line, ok := ask("\x1b[?2004h# ")
		if !ok {
			return 0
		}
		prompt := "postgres=# "
		if m := login.FindStringSubmatch(line); m != nil {
			password, _ := ask("Password for user " + m[1] + ": ")
			if password != map[string]string{"app": x.App, "postgres": x.Admin}[m[1]] || password == "" {
				fmt.Printf("psql: error: FATAL:  password authentication failed for user %q\n", m[1])
				continue
			}
			prompt = m[2] + "=> "
		} else if line != "psql -U postgres" {
			fmt.Println("sh: not found")
			continue
		}
		role := x.App != ""
		for {
			line, ok := ask(prompt)
			if !ok {
				break
			}
			switch line {
			case "create role app login;":
				role = true
				fmt.Println("CREATE ROLE")
			case "create database app owner app;":
				if x.Database = role; role {
					fmt.Println("CREATE DATABASE")
				} else {
					fmt.Println("ERROR:  role \"app\" does not exist")
				}
			case `\password app`:
				one, _ := ask("Enter new password for user \"app\": ")
				two, _ := ask("Enter it again: ")
				if one == two {
					x.App = one
				}
			default:
				fmt.Println("ERROR:  syntax error")
			}
		}
		fmt.Println()
	}
}
