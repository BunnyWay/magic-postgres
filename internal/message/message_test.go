package message

import (
	"regexp"
	"strings"
	"testing"
)

// TestRules checks each message in the catalogue against the message rules.
func TestRules(t *testing.T) {
	code := regexp.MustCompile(`^MP[1-7][0-9]{2}$`)
	seen := map[string]bool{}
	for _, m := range All {
		if !code.MatchString(m.Code) || seen[m.Code] {
			t.Errorf("%s: the code is wrong, or used two times", m.Code)
		}
		seen[m.Code] = true
		for part, text := range map[string]string{"What": m.What, "Data": m.Data, "Next": m.Next} {
			if !strings.HasSuffix(text, ".") {
				t.Errorf("%s: %s is empty or has no full stop: %q", m.Code, part, text)
			}
			for _, sentence := range strings.Split(text, ". ") {
				if n := len(strings.Fields(sentence)); n > 20 {
					t.Errorf("%s: a sentence has %d words, more than 20: %q", m.Code, n, sentence)
				}
			}
		}
		if m.Level == Refusal && m.Data != Unchanged {
			t.Errorf("%s: a refusal must say that the data did not change", m.Code)
		}
	}
	if len(All) == 0 {
		t.Error("the catalogue is empty")
	}
}

// TestHistoryCauses checks the parts of MP327 that are not in the catalogue.
func TestHistoryCauses(t *testing.T) {
	for cause, want := range map[HistoryCause][]string{
		HistoryConflict:     {"conflict", "BACKUP_NAME to a new, random", "MP308"},
		HistoryConflictName: {"conflict", "BACKUP_NAME alone turns the encryption off", "real BACKUP_PASSPHRASE", "MP308"},
		HistoryConflictOnly: {"conflict", "pg_dump", "BACKUP_NAME does not help"},
		HistoryNoSource:     {"no source", "pg_dump", "BACKUP_NAME does not help"},
		HistoryUpload:       {"upload", "S3 works", "key can write", "start the container again"},
	} {
		m, detail := HistoryWrong.For(cause)
		text := m.Text(detail)
		want = append(want, "WARNING MP327", "The database runs.", "The data on the volume did not change.", "No existing file in S3 changed.",
			"cannot restore from this location", "Keep the volume")
		for _, part := range want {
			if !strings.Contains(text, part) {
				t.Errorf("no %q in:\n%s", part, text)
			}
		}
		for _, part := range []string{"RESTORE_APPROVAL", "delete", "remove"} {
			if strings.Contains(strings.ToLower(text), strings.ToLower(part)) {
				t.Errorf("%q is in:\n%s", part, text)
			}
		}
		for _, sentence := range strings.Split(cause.Text+" "+cause.Step, ". ") {
			if n := len(strings.Fields(sentence)); n > 20 {
				t.Errorf("a sentence has %d words, more than 20: %q", n, sentence)
			}
		}
	}
}

// TestDeploy: on Magic Containers, a deploy ignores a changed setting. Only a
// message about the image or the volume can ask for one.
func TestDeploy(t *testing.T) {
	permitted := map[string]bool{OtherVersion.Code: true, WrongMount.Code: true}
	for _, m := range All {
		if text := strings.ToLower(m.What + m.Data + m.Next); strings.Contains(text, "deploy") && !permitted[m.Code] {
			t.Errorf("%s asks for a deploy: %q", m.Code, m.Next)
		}
	}
}

func TestText(t *testing.T) {
	got := SettingsWrong.Text("A is wrong.", "B is\nwrong.")
	want := `[magic] REFUSED MP101: The database does not start, because some settings are wrong.
[magic] - A is wrong.
[magic] - B is wrong.
[magic] Data: The existing data did not change.
[magic] Next: Correct the settings above, then start the container again.
`
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
