package settings

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// TestReplicaWithOthers has a replica with the settings of a primary. Each wrong
// combination has its own problem, and no other one.
func TestReplicaWithOthers(t *testing.T) {
	const of, password = ReplicaOf + "=203.0.113.7", ReplicaPassword + "=a long password for tests"
	for name, c := range map[string]struct {
		env      []string
		problems []string
	}{
		"both":                    {[]string{of, password}, nil},
		"only the password":       {[]string{password}, nil},
		"no password":             {[]string{of}, []string{ReplicaNoPassword}},
		"backups":                 {append(slices.Clone(s3), of, password), []string{ReplicaBackups}},
		"a part of the storage":   {[]string{of, password, s3[0]}, []string{ReplicaBackups}},
		"two lines":               {[]string{of, password + "\nand more"}, []string{ReplicaPassword + " must be one line on a replica."}},
		"two lines, primary":      {[]string{password + "\nand more"}, nil},
		"backups off":             {append(slices.Clone(s3), of, password, "BACKUPS=off"), nil},
		"a source":                {[]string{of, password, "RESTORE_FROM=shop"}, []string{ReplicaRestore(RestoreFrom)}},
		"a moment":                {[]string{of, password, "RESTORE_TO=2020-01-01T10:00:00Z"}, []string{ReplicaRestore(RestoreTo)}},
		"an approval":             {[]string{of, password, "RESTORE_APPROVAL=" + approval}, []string{ReplicaRestore(RestoreApproval)}},
		"backups and no password": {append(slices.Clone(s3), of), []string{ReplicaBackups, ReplicaNoPassword}},
	} {
		_, problems, _ := Load(c.env)
		slices.Sort(problems)
		slices.Sort(c.problems)
		if !slices.Equal(problems, c.problems) {
			t.Errorf("%s: %q, want %q", name, problems, c.problems)
		}
	}
}

// TestFromPrimary: a replica never uses these values, so a wrong one must not
// stop it. Only a replica can ignore them.
func TestFromPrimary(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrong := []string{"POSTGRES_USER=owner", "POSTGRES_PASSWORD=SECRET_POSTGRES_PASSWORD", "POSTGRES_PASSWORD_FILE=/not-there", "POSTGRES_DB=pg_wrong"}
	v, problems, _ := Load(append(slices.Clone(wrong), ReplicaOf+"=203.0.113.7", ReplicaPassword+"=a long password for tests"))
	if len(problems) > 0 || !v.IsSet(Password) || !v.IsSet(Database) || v.Get(Password) != "" || v.Get(Database) != "owner" {
		t.Errorf("a replica has the problems %q and the database %q", problems, v.Get(Database))
	}
	for _, primary := range [][]string{wrong, append(slices.Clone(wrong), ReplicaOf+"_FILE="+empty)} {
		if _, problems, _ := Load(primary); len(problems) != 2 {
			t.Errorf("a primary has the problems %q", problems)
		}
	}
}
