package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestDockerfileIsCurrent(t *testing.T) {
	dockerfile, err := os.ReadFile("../../Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	updated, err := UpdateDockerfile(string(dockerfile))
	if err != nil {
		t.Fatal(err)
	}
	if updated != string(dockerfile) {
		t.Fatal("ENV in the Dockerfile is old: run `make generate`")
	}
}

// TestEnvChangesNothing shows that ENV of the image is the same as no settings.
func TestEnvChangesNothing(t *testing.T) {
	v, problems, warnings := Load(Env())
	if len(problems)+len(warnings) > 0 {
		t.Errorf("problems %v, warnings %v", problems, warnings)
	}
	if none, _, _ := Load(nil); !reflect.DeepEqual(v, none) {
		t.Errorf("got %+v, want %+v", v, none)
	}
}

// TestFileWithEnv reads each setting from a file, with ENV of the image. The
// result is the same as with the value itself, and without ENV.
func TestFileWithEnv(t *testing.T) {
	const pair = "-----BEGIN X-----\n-----END X-----"
	samples := map[string]string{
		User: "shop", Password: "secret", Database: "orders",
		S3Endpoint: "de-s3.storage.bunnycdn.com", S3Bucket: "my-zone", S3SecretKey: "secret-key",
		Backups: "off", BackupDays: "7", BackupInterval: "5s", BackupName: "shop", BackupPassphrase: "phrase",
		AutoRestore: "off", RestoreFrom: "other", RestoreTo: "2020-01-01T10:00:00Z", RestoreApproval: approval,
		ReplicaOf: "db.example.com:5433", ReplicaPassword: "synthetic-password", AllowedIPs: "203.0.113.7", TLSAutoCert: "off", TLSDomain: "db.example.com", TLSCertificate: pair, TLSKey: pair,
		ACMEDirectory: authority, WebhookURL: "https://example.com/hook", SortOrder: "sv", PostgresConfig: "work_mem = '9MB'",
	}
	for _, s := range All {
		value := samples[s.Name]
		path := filepath.Join(t.TempDir(), "value")
		if err := os.WriteFile(path, []byte(value+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		v, problems, _ := Load(append(Env(), s.Name+"_FILE="+path))
		if value == "" || v.Get(s.Name) != value || !v.IsSet(s.Name) {
			t.Errorf("%s_FILE gives %q, want %q", s.Name, v.Get(s.Name), value)
		}
		same, others, _ := Load([]string{s.Name + "=" + value})
		if !reflect.DeepEqual(v, same) || !slices.Equal(problems, others) {
			t.Errorf("%s_FILE gives %+v %v, and the value gives %+v %v", s.Name, v, problems, same, others)
		}
		if _, problems, _ = Load([]string{s.Name + "=" + value, s.Name + "_FILE=" + path}); !slices.Contains(problems, s.Name+" and "+s.Name+"_FILE must not both have a value.") {
			t.Errorf("%s and its file: %v", s.Name, problems)
		}
	}
}
