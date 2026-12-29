package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

const (
	secretName = "SECRET_BACKUP_PASSPHRASE"
	// The words of the real tool. TestPassphrase in test/image proves each case.
	notEncrypted = "[CryptoError] cipher header invalid\\nHINT: is or was the repo encrypted?"
	otherKey     = "[CryptoError] unable to flush\\nHINT: is or was the repo encrypted?"
	noKey        = "[FormatError] key/value found outside of section at line 1: Salted__"
)

// zone has the answers for each place, and the passphrase that opens it.
type zone map[string]struct {
	key string
	fake
}

// locked is a service whose tool reads its file, as the real one does. Without the
// correct passphrase, each question about a place with files fails.
func locked(t *testing.T, passphrase string, z zone) *Service {
	t.Helper()
	s, problems := service(t, "BACKUP_NAME=shop", "BACKUP_PASSPHRASE="+passphrase)
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	s.group, s.major, s.report = os.Getgid(), "19", func(message.Message, ...string) {}
	folder := t.TempDir()
	if err := os.Chmod(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	s.tool = Tool{Config: filepath.Join(folder, configFile), Command: func(ctx context.Context, name string, args ...string) *exec.Cmd {
		file := strings.TrimPrefix(args[0], "--config=")
		p, key := z[option(t, file, "repo1-path")], option(t, file, "repo1-cipher-pass")
		f := newFake(t)
		switch content, _ := os.ReadFile(filepath.Join(p.folder, "repo-ls")); {
		case key == p.key || string(content) == emptyRoot:
			f = p.fake
		case slices.Contains(args, "info"):
			text := otherKey
			if p.key == "" {
				text = notEncrypted
			} else if key == "" {
				text = noKey
			}
			f.put("info", strings.ReplaceAll(string(info(99, "X", "", "", "").Stdout), "X", text))
		default:
			// The names of the files are not encrypted.
			f.put("repo-ls", string(content))
		}
		return f.tool().Command(ctx, name, args...)
	}}
	return s
}

// option reads the file of the tool.
func option(t *testing.T, file, name string) string {
	t.Helper()
	content, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if found := regexp.MustCompile(`(?m)^` + name + `=(.*)$`).FindStringSubmatch(string(content)); found != nil {
		return found[1]
	}
	return ""
}

func placeOf(name string) string { return "/magic-postgres/" + name + "/repo" }

// TestPassphraseOfPlace has each setting with each place. Only the name of a secret
// can open a place in two ways, and it never encrypts a new one.
func TestPassphraseOfPlace(t *testing.T) {
	const (
		real    = "a real passphrase"
		refused = "MP304"
	)
	empty := func(f fake) {
		f.put("info", string(info(1, "missing stanza path", "", "", "").Stdout))
		f.put("repo-ls", emptyRoot)
	}
	full := func(f fake) { f.has("", goodRepo()) }
	files := func(f fake) { empty(f); f.put("repo-ls", oneFile) }
	away := func(f fake) { full(f); f.put("info-error", "HTTP request failed with 403 (Forbidden)") }
	odd := func(f fake) { full(f); f.put("info", string(info(99, "other", "", "", "").Stdout)) }
	for name, c := range map[string]struct {
		setting, key string
		fill         func(fake)
		// code is the refusal, or empty.
		code string
		// used is the passphrase in the file of the tool after a good look.
		used string
		want Encryption
	}{
		"real, new place":            {real, "", empty, "", real, Encrypted},
		"real, its place":            {real, real, full, "", real, Encrypted},
		"real, other passphrase":     {real, "other", full, refused, "", 0},
		"real, not encrypted":        {real, "", full, refused, "", 0},
		"real, encrypted with name":  {real, secretName, full, refused, "", 0},
		"none, new place":            {"", "", empty, "", "", NotEncrypted},
		"none, its place":            {"", "", full, "", "", NotEncrypted},
		"none, encrypted":            {"", real, full, refused, "", 0},
		"none, encrypted with name":  {"", secretName, full, refused, "", 0},
		"name, new place":            {secretName, "", empty, "", "", NotEncrypted},
		"name, not encrypted":        {secretName, "", full, "", "", NotEncrypted},
		"name, encrypted with name":  {secretName, secretName, full, "", secretName, EncryptedWithName},
		"name, other name":           {"SECRET_OTHER", secretName, full, refused, "", 0},
		"name, encrypted":            {secretName, real, full, refused, "", 0},
		"name, files of nobody":      {secretName, "", files, "MP307", "", NotEncrypted},
		"name, S3 refuses":           {secretName, secretName, away, refused, "", 0},
		"name, answer without sense": {secretName, secretName, odd, refused, "", 0},
	} {
		for _, id := range []server.Identity{{}, {SystemID: testSystemID, SegmentSize: mb}} {
			f := newFake(t)
			c.fill(f)
			s := locked(t, c.setting, zone{placeOf("shop"): {c.key, f}})
			r, err := s.Look(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			volume := start.Empty
			if id.SystemID != 0 {
				volume = start.HasData
			}
			action, reason := start.Decide(start.Facts{Volume: volume, BackupsOn: true, AutoRestore: true, Approved: r.State == Usable, Backup: r.Answer(id.SystemID)})
			if (action == start.Refuse) != (c.code != "") || reason.Code != c.code {
				t.Errorf("%s: action %v, %q (%v), want %q", name, action, reason.Code, r.Failure, c.code)
				continue
			}
			// With this reason, the log asks for a different passphrase.
			if other := name == "name, S3 refuses" || name == "name, answer without sense"; c.code == refused && (r.Failure == FailurePassphrase) == other {
				t.Errorf("%s: the reason is %v", name, r.Failure)
			}
			if s.empty != (r.State == Empty) {
				t.Errorf("%s: the place is empty: %v", name, s.empty)
			}
			if c.code != "" {
				if c.want == 0 && s.Encryption() != EncryptionUnknown {
					t.Errorf("%s: a refusal knows the encryption %v", name, s.Encryption())
				}
				continue
			}
			if got := option(t, s.tool.Config, "repo1-cipher-pass"); got != c.used || string(s.config.Passphrase) != c.used {
				t.Errorf("%s: the file has the passphrase %q, and the next one %q, want %q", name, got, string(s.config.Passphrase), c.used)
			}
			if s.Encryption() != c.want {
				t.Errorf("%s: encryption %v, want %v", name, s.Encryption(), c.want)
			}
		}
	}
}

// TestPassphraseOfSource copies between two places with a different passphrase. An
// older image can have encrypted only one of them with the name.
func TestPassphraseOfSource(t *testing.T) {
	for name, c := range map[string]struct {
		setting, own, source string
		state                restore.State
	}{
		"only the source has the name":    {secretName, "", secretName, restore.Usable},
		"only the own place has the name": {secretName, secretName, "", restore.Usable},
		"the source has a real one":       {secretName, "", "real", restore.Unknown},
		"both have the real one":          {"real", "real", "real", restore.Usable},
		"the source has a different one":  {"real", "real", secretName, restore.Unknown},
	} {
		own, from := newFake(t), newFake(t)
		own.has("", goodRepo())
		from.has("", goodRepo())
		s := locked(t, c.setting, zone{placeOf("shop"): {c.own, own}, placeOf("old"): {c.source, from}})
		if r, err := s.Look(t.Context(), server.Identity{}); err != nil || r.State != Usable {
			t.Fatalf("%s: %v %v", name, r.State, err)
		}
		source, err := s.Source("old")
		if err != nil {
			t.Fatal(err)
		}
		a, err := source.Look(t.Context())
		if a.State != c.state || (err == nil) != (c.state == restore.Usable) {
			t.Errorf("%s: %v %v", name, a.State, err)
		}
		if err != nil && !strings.Contains(err.Error(), FailurePassphrase.String()) {
			t.Errorf("%s: the reason is %v", name, err)
		}
		if err == nil && option(t, source.Backrest().Config, "repo1-cipher-pass") != c.source {
			t.Errorf("%s: the restore gets a wrong passphrase", name)
		}
		if got := option(t, s.tool.Config, "repo1-cipher-pass"); got != c.own {
			t.Errorf("%s: the own place has the passphrase %q, want %q", name, got, c.own)
		}
	}
}
