package supervisor

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const folder = "PGDATA=/var/lib/postgresql/19/docker"

// check reads settings, and returns the log and the problems.
func check(environ, args []string) (log, problems string) {
	var b bytes.Buffer
	err := (&supervisor{log: &b}).settings(environ, args)
	var p *problem
	if errors.As(err, &p) {
		problems = strings.Join(p.details, "\n")
	}
	return b.String(), problems
}

func TestIgnoredConfigurationFile(t *testing.T) {
	log, problems := check([]string{folder}, []string{"-c", "config_file=/etc/postgresql/my.conf"})
	if problems != "" || !strings.Contains(log, "WARNING MP104") || !strings.Contains(log, "- config_file") {
		t.Errorf("problems %q, log:\n%s", problems, log)
	}
	if log, _ := check([]string{folder}, []string{"-c", "work_mem=9MB"}); log != "" {
		t.Errorf("a good command gives:\n%s", log)
	}
}

// TestPasswordIsName: the message stays the same with other problems, and lists
// only them.
func TestPasswordIsName(t *testing.T) {
	const name = "POSTGRES_PASSWORD=SECRET_POSTGRES_PASSWORD"
	for want, environ := range map[string][]string{
		"":                                       {folder, name},
		"BACKUPS must be one of: auto, on, off.": {folder, name, "BACKUPS=yes"},
		"BACKUP_NAME must have a value, because the image does not know the ID of the app.": {folder, name,
			"S3_ENDPOINT=de-s3.storage.bunnycdn.com", "S3_BUCKET=my-zone", "S3_SECRET_KEY=x"},
	} {
		err := (&supervisor{log: io.Discard}).settings(environ, nil)
		var p *problem
		if !errors.As(err, &p) || p.message != message.PasswordIsName || strings.Join(p.details, "\n") != want {
			t.Errorf("%q: %+v", environ, err)
		}
	}
}

func TestDataFolder(t *testing.T) {
	for data, good := range map[string]bool{
		"/var/lib/postgresql/19/docker":          true,
		"/var/lib/postgresql/data":               true,
		"/var/lib/postgresql":                    false,
		"/var/lib/postgresql/":                   false,
		"/tmp/data":                              false,
		"/var/lib/postgresql/19/docker.creating": false,
		"/var/lib/postgresql/a.creating/data":    false,
		// An older image has no rule for this name, so a database can be there.
		"/var/lib/postgresql/19/docker.replica": true,
		"/var/lib/postgresql/a.replica/data":    true,
	} {
		if _, problems := check([]string{"PGDATA=" + data}, nil); good != (problems == "") {
			t.Errorf("%s: %q", data, problems)
		}
	}
}

func TestMisspelledSecretIsNotInTheLog(t *testing.T) {
	log, _ := check([]string{folder, "WEBHOK_URL=do-not-print"}, nil)
	if !strings.Contains(log, "WARNING MP102") || strings.Contains(log, "do-not-print") {
		t.Errorf("log:\n%s", log)
	}
}

// TestConnection shows that the log has a connection text only if it works.
func TestConnection(t *testing.T) {
	all := []string{"MP603", "MP604", "MP219"}
	for name, c := range map[string]struct {
		user  bool
		found server.Databases
		works bool
		codes string
	}{
		"normal":                  {true, server.Databases{Selected: true, Jobs: true}, true, ""},
		"database missing":        {true, server.Databases{}, false, "MP604 MP219"},
		"other database for jobs": {true, server.Databases{Jobs: true}, false, "MP604"},
		"only jobs have none":     {true, server.Databases{Selected: true}, true, "MP219"},
		"user missing":            {false, server.Databases{}, false, "MP603 MP219"},
	} {
		var log bytes.Buffer
		values, _, _ := settings.Load([]string{"POSTGRES_USER=shop", "POSTGRES_DB=orders"})
		s := &supervisor{log: &log, values: values, server: &server.Server{Port: "5432"}}
		line := s.connection(c.user, c.found)
		if works := strings.Contains(line, "postgres://shop:PASSWORD@localhost:5432/orders"); works != c.works || line == "" {
			t.Errorf("%s: %q", name, line)
		}
		for _, code := range all {
			if strings.Contains(log.String(), " "+code+": ") != strings.Contains(c.codes, code) {
				t.Errorf("%s: want only %q in:\n%s", name, c.codes, log.String())
			}
		}
		// Each warning names what the customer must correct.
		want := "orders"
		switch {
		case c.codes == "":
			want = ""
		case !c.user:
			want = "shop"
		case c.found.Selected:
			want = "cron.database_name"
		}
		if !strings.Contains(log.String(), want) || want == "orders" && strings.Contains(log.String(), "cron.database_name") {
			t.Errorf("%s: no %q in:\n%s", name, want, log.String())
		}
	}
}

func TestReplicaPassword(t *testing.T) {
	for value, want := range map[string]string{
		"12345678901234é":         "REFUSED MP501: REPLICA_PASSWORD has fewer than 16 characters.",
		"SECRET_REPLICA_PASSWORD": "REFUSED MP502: REPLICA_PASSWORD contains the name of a secret.",
	} {
		var log bytes.Buffer
		if Run(t.Context(), []string{folder, "REPLICA_PASSWORD=" + value}, nil, &log) != 1 ||
			!strings.Contains(log.String(), want) ||
			!strings.Contains(log.String(), "start_refused") || strings.Contains(log.String(), value) {
			t.Errorf("missing %s or unsafe output", want)
		}
	}
}

func TestSlotLimit(t *testing.T) {
	for gb, want := range map[int64]int64{1: 128, 10: 512, 100: 2048} {
		space := backup.Space{Total: gb << 30}
		if got := space.SlotLimitMB(); got != want {
			t.Errorf("%d GB: got %d MB, want %d MB", gb, got, want)
		}
	}
}
