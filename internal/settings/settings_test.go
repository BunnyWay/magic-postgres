package settings

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/start"
)

var s3 = []string{
	S3Endpoint + "=https://de-s3.storage.bunnycdn.com/",
	S3Bucket + "=my-zone",
	S3SecretKey + "=secret-key",
}

func TestNoSettings(t *testing.T) {
	v, problems, warnings := Load([]string{"PATH=/bin", "POSTGRES_PASSWORD="})
	if len(problems) != 0 || len(warnings) != 0 {
		t.Fatalf("problems %v, warnings %v", problems, warnings)
	}
	if v.Get(User) != "postgres" || v.Get(Database) != "postgres" || v.BackupsOn() || v.IsSet(Password) {
		t.Fatalf("wrong defaults: %+v", v)
	}
}

func TestDefaultsAreValid(t *testing.T) {
	for _, s := range All {
		// Each user of the image can read its ENV.
		if s.Secret && s.Default != "" {
			t.Errorf("the secret %s has a default", s.Name)
		}
		if s.Default != "" && s.check != nil {
			if wrong := s.check(s.Default); wrong != "" {
				t.Errorf("default of %s %s", s.Name, wrong)
			}
		}
	}
}

func TestDatabaseFollowsUser(t *testing.T) {
	v, _, _ := Load([]string{"POSTGRES_USER=shop"})
	if v.Get(Database) != "shop" {
		t.Fatalf("database is %q", v.Get(Database))
	}
}

func TestBackupsSwitch(t *testing.T) {
	for _, c := range []struct {
		env      []string
		on       bool
		problems int
	}{
		{nil, false, 0},
		{s3, true, 0},
		{append([]string{Backups + "=off"}, s3...), false, 0},
		{append([]string{Backups + "=on"}, s3...), true, 0},
		{[]string{Backups + "=on"}, true, 1},
		{s3[:2], false, 1},
		{append([]string{Backups + "=off"}, s3[:2]...), false, 0},
	} {
		v, problems, _ := Load(c.env)
		if v.BackupsOn() != c.on || len(problems) != c.problems {
			t.Errorf("%v: on=%v, problems %v", c.env, v.BackupsOn(), problems)
		}
	}
	v, _, _ := Load(s3)
	if got := v.Get(S3Endpoint); got != "de-s3.storage.bunnycdn.com" {
		t.Errorf("endpoint is %q", got)
	}
}

func TestEveryProblemAtOneTime(t *testing.T) {
	_, problems, _ := Load([]string{
		BackupDays + "=zero",
		BackupInterval + "=2s",
		AllowedIPs + "=10.0.0.0/8, nonsense",
		RestoreTo + "=yesterday",
		TLSKey + "=hunter2",
	})
	text := strings.Join(problems, "\n")
	for _, name := range []string{BackupDays, BackupInterval, AllowedIPs, RestoreTo, TLSKey} {
		if !strings.Contains(text, name) {
			t.Errorf("no problem for %s in:\n%s", name, text)
		}
	}
}

func TestValues(t *testing.T) {
	good := map[string][]string{
		BackupInterval:  {"5s", "1m30s", "1h"},
		AllowedIPs:      {"203.0.113.7", "203.0.113.0/24, 198.51.100.7", "0.0.0.0/0"},
		RestoreTo:       {"2020-01-01T10:00:00Z", "2020-01-01T10:00:00+02:00"},
		RestoreApproval: {"app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		S3Endpoint:      {"de-s3.storage.bunnycdn.com", "https://localhost:9000"},
		SortOrder:       {"builtin", "sv", "de-AT"},
		ReplicaOf:       {"db.example.com", "db.example.com:5433", "203.0.113.7", "203.0.113.7:5432", "primary"},
		ReplicaPassword: {"sixteen: letters", "`~!@#$%^&*()\\:'\"", "sixteen letters and a new line\n"},
		TLSDomain:       {"db.example.com"},
		WebhookURL:      {"https://example.com/hook?x=1"},
	}
	bad := map[string][]string{
		User:            {"pg_shop", strings.Repeat("a", 64), `a"b`, "a'b", "a$b", `a\b`},
		BackupDays:      {"0", "-1", "1.5", "366"},
		BackupInterval:  {"30", "4s", "2h", "5.5s"},
		AllowedIPs:      {"10.0.0.0/33", "1.2.3.4,", "example.com", "0.0.0.0", "2001:db8::1", "0.0.0.0/0, ::/0", "::ffff:203.0.113.7"},
		RestoreTo:       {"2020-01-01 10:00:00", "2999-01-01T00:00:00Z"},
		RestoreApproval: {"true", "on", "yes", "1", "app-1/shop", "app-1/shop/x/y", "/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ", "app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ "},
		S3Endpoint:      {"http://x", "host/path", "a b"},
		S3Bucket:        {"abc", "my_zone"},
		BackupName:      {"../other", "a/b", "-x"},
		SortOrder:       {"Swedish", "sv_SE.utf8"},
		ReplicaOf: {"db.example.com:", "db.example.com:0", "db.example.com:65536", "db.example.com:x", "postgres://db.example.com", "a b", "a,b",
			"a host=b", "2001:db8::1", "[2001:db8::1]:5432", ":5432", "user@db.example.com"},
		ReplicaPassword: {"short"},
		TLSDomain:       {"localhost", "203.0.113.7"},
		WebhookURL:      {"example.com", "ftp://example.com", "http://example.com/", "https://127.0.0.1/", "https://10.0.0.1/x", "https://localhost/", "https://user:secret@example.com/"},
		Backups:         {"yes", "ON"},
	}
	for name, values := range good {
		s, _ := find(name)
		for _, value := range values {
			if wrong := s.check(value); wrong != "" {
				t.Errorf("%s=%q is good, but %s", name, value, wrong)
			}
		}
	}
	for name, values := range bad {
		s, _ := find(name)
		for _, value := range values {
			if s.check(value) == "" {
				t.Errorf("%s=%q is bad, but passes", name, value)
			}
		}
	}
}

// TestSortOrderTexts: the texts name only values that can create a database, and
// say that the image refuses a language.
func TestSortOrderTexts(t *testing.T) {
	creates := func(order string) bool {
		action, _ := start.Decide(start.Facts{Volume: start.Empty, Backup: start.BackupNone, SortOrder: order})
		return action == start.Create
	}
	if creates("sv") {
		t.Fatal("the image accepts a language now: change the texts and this test")
	}
	s, _ := find(SortOrder)
	for name, text := range map[string]string{"help": s.Help, "check": s.check("Swedish")} {
		if !strings.Contains(text, "`builtin`") || !strings.Contains(text, "The image refuses a language") {
			t.Errorf("the %s does not say what works: %s", name, text)
		}
		if strings.Count(text, "language") != 1 {
			t.Errorf("the %s says more about a language than the refusal: %s", name, text)
		}
		for _, value := range regexp.MustCompile("`([^`]+)`").FindAllStringSubmatch(text, -1) {
			if !creates(value[1]) {
				t.Errorf("the %s offers %s, but the image refuses it: %s", name, value[1], text)
			}
		}
	}
}

func TestSecretsStaySecret(t *testing.T) {
	const secret = "do-not-print"
	var env []string
	for _, s := range All {
		if s.Secret {
			env = append(env, s.Name+"="+secret)
		}
	}
	_, problems, warnings := Load(env)
	if len(problems) == 0 {
		t.Fatal("the test needs problems")
	}
	if text := strings.Join(append(problems, warnings...), "\n"); strings.Contains(text, secret) {
		t.Fatalf("a secret appears in:\n%s", text)
	}
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(path, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	v, problems, _ := Load([]string{"POSTGRES_PASSWORD_FILE=" + path})
	if len(problems) != 0 || v.Get(Password) != "from-file" {
		t.Fatalf("password %q, problems %v", v.Get(Password), problems)
	}
	if _, problems, _ = Load([]string{"POSTGRES_PASSWORD_FILE=" + path, "POSTGRES_PASSWORD=x"}); len(problems) != 1 {
		t.Fatalf("both set: problems %v", problems)
	}
	if _, problems, _ = Load([]string{"POSTGRES_PASSWORD_FILE=/does/not/exist"}); len(problems) != 1 {
		t.Fatalf("missing file: problems %v", problems)
	}
}

// TestPasswordIsName: the CLI sends the name of a secret that .env does not have.
func TestPasswordIsName(t *testing.T) {
	path := filepath.Join(t.TempDir(), "password")
	for value, name := range map[string]bool{
		"SECRET_POSTGRES_PASSWORD":   true,
		"SECRET_A":                   true,
		"SECRET_2_B":                 true,
		"SECRET_":                    false,
		"SECRET_abc":                 false,
		"SECRET_POSTGRES_PASSWORd":   false,
		"SECRET_A-B":                 false,
		"SECRET_A ":                  false,
		"SECRET_A\nB":                false,
		"secret_POSTGRES_PASSWORD":   false,
		"MY_SECRET_A":                false,
		"x SECRET_POSTGRES_PASSWORD": false,
		"POSTGRES_PASSWORD":          false,
	} {
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, line := range []string{Password + "=" + value, Password + "_FILE=" + path} {
			v, problems, _ := Load([]string{line})
			if name && !slices.Equal(problems, []string{PasswordIsName}) {
				t.Errorf("%q: problems %q", line, problems)
			}
			if !name && (len(problems) != 0 || v.Get(Password) != value) {
				t.Errorf("%q: password %q, problems %q", line, v.Get(Password), problems)
			}
		}
	}
}

func TestUnknownNameWarns(t *testing.T) {
	for name, want := range map[string]string{
		"BACKUP_DAY":        "Did you mean BACKUP_DAYS?",
		"POSTGRES_PASWORD":  "Did you mean POSTGRES_PASSWORD?",
		"ALOWED_IPS":        "Did you mean ALLOWED_IPS?",
		"S3_REGION":         "S3_REGION is not a known setting.",
		"BACKUP_SOMETHING":  "BACKUP_SOMETHING is not a known setting.",
		"S3_SECRET_KEYFILE": "is not a known setting.",
	} {
		_, problems, warnings := Load([]string{name + "=1"})
		if len(problems) != 0 || len(warnings) != 1 || !strings.Contains(warnings[0], want) {
			t.Errorf("%s: problems %v, warnings %v", name, problems, warnings)
		}
	}
}

// TestNormalNamesDoNotWarn uses names from the official image, the platform,
// and common tools.
func TestNormalNamesDoNotWarn(t *testing.T) {
	var env []string
	for _, name := range []string{
		"PATH", "HOME", "HOSTNAME", "TZ", "LANG", "PWD", "GOSU_VERSION", "PG_MAJOR", "PG_VERSION", "PGDATA",
		"POSTGRES_INITDB_ARGS", "POSTGRES_INITDB_WALDIR", "POSTGRES_HOST_AUTH_METHOD",
		"BUNNYNET_MC_REGION", "BUNNYNET_MC_PODID", "DATABASE_URL", "POSTGRES_HOST", "POSTGRES_PORT",
	} {
		env = append(env, name+"=1")
	}
	if _, _, warnings := Load(env); len(warnings) != 0 {
		t.Errorf("warnings: %v", warnings)
	}
}

func TestNamesAreUnique(t *testing.T) {
	var names []string
	for _, s := range All {
		if slices.Contains(names, s.Name) {
			t.Errorf("%s appears two times", s.Name)
		}
		names = append(names, s.Name)
		if s.Help == "" {
			t.Errorf("%s has no help text", s.Name)
		}
	}
}

// TestTables finds each setting of the customer one time, in the table of its group.
func TestTables(t *testing.T) {
	first, others, _ := strings.Cut(Tables(), "### All other settings")
	for _, s := range All {
		row, in, out := "| `"+s.Name+"` |", first, others
		if !s.First {
			in, out = others, first
		}
		want := 1
		if s.Test {
			want = 0
		}
		if strings.Count(in, row) != want || strings.Contains(out, row) {
			t.Errorf("%s is not %d times in its table, or is in the other one", s.Name, want)
		}
	}
}
