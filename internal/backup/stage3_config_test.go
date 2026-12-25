package backup

import (
	"strings"
	"testing"
)

const (
	testKey        = "zone-password-93"
	testPassphrase = "correct = horse #7"
)

func testConfig() Config {
	return Config{
		Endpoint: "de-s3.storage.bunnycdn.com", Region: "de", Bucket: "a-zone", SecretKey: testKey,
		Name: "shop", Days: 14,
		Data: "/var/lib/postgresql/19/docker", Spool: "/var/lib/postgresql/magic/spool",
		Socket: "/run/postgresql", Port: "5432", User: "app",
	}
}

// options reads the generated file: section, name, value.
func options(t *testing.T, content string) map[string]string {
	t.Helper()
	out, section := map[string]string{}, ""
	for _, line := range strings.Split(content, "\n") {
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = line
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if _, twice := out[section+name]; !ok || twice || value == "" {
			t.Errorf("wrong line for %s", name)
		}
		out[section+name] = value
	}
	return out
}

func TestConfigOptions(t *testing.T) {
	content, err := testConfig().render()
	if err != nil {
		t.Fatal(err)
	}
	got := options(t, content)
	for name, want := range map[string]string{
		"[global]repo1-type":                "s3",
		"[global]repo1-path":                "/magic-postgres/shop/repo",
		"[global]repo1-s3-endpoint":         "de-s3.storage.bunnycdn.com",
		"[global]repo1-s3-region":           "de",
		"[global]repo1-s3-bucket":           "a-zone",
		"[global]repo1-s3-key":              "a-zone",
		"[global]repo1-s3-key-secret":       testKey,
		"[global]repo1-s3-uri-style":        "path",
		"[global]repo1-storage-verify-tls":  "y",
		"[global]repo1-cipher-type":         "none",
		"[global]repo1-retention-full-type": "count",
		"[global]repo1-retention-full":      "9999999",
		"[global]expire-auto":               "n",
		"[global]archive-async":             "y",
		"[global]spool-path":                "/var/lib/postgresql/magic/spool",
		"[global:archive-push]process-max":  "4",
		"[global:verify]process-max":        "2",
		"[main]pg1-path":                    "/var/lib/postgresql/19/docker",
		"[main]pg1-socket-path":             "/run/postgresql",
		"[main]pg1-port":                    "5432",
		"[main]pg1-user":                    "app",
	} {
		if got[name] != want {
			t.Errorf("%s: %q, want %q", name, got[name], want)
		}
	}
	// With this option, the tool drops changes and tells Postgres that they
	// are safe.
	if strings.Contains(content, "archive-push-queue-max") {
		t.Error("the tool can drop changes on its own")
	}
}

func TestConfigVariants(t *testing.T) {
	c := testConfig()
	c.Passphrase, c.Endpoint, c.CAFile = testPassphrase, "localhost:9000", "/etc/s3-ca.pem"
	content, err := c.render()
	if err != nil {
		t.Fatal(err)
	}
	got := options(t, content)
	for name, want := range map[string]string{
		"repo1-cipher-type":     "aes-256-cbc",
		"repo1-cipher-pass":     testPassphrase,
		"repo1-s3-endpoint":     "localhost",
		"repo1-storage-port":    "9000",
		"repo1-storage-ca-file": "/etc/s3-ca.pem",
		// Your own certificate does not turn the check off.
		"repo1-storage-verify-tls": "y",
	} {
		if got["[global]"+name] != want {
			t.Errorf("%s: %q, want %q", name, got["[global]"+name], want)
		}
	}
}

func TestConfigRefusesWrongValues(t *testing.T) {
	for name, change := range map[string]func(*Config){
		"SecretKey: new line":        func(c *Config) { c.SecretKey = "hidden\nrepo1-storage-verify-tls=n" },
		"SecretKey: empty":           func(c *Config) { c.SecretKey = "" },
		"SecretKey: space at end":    func(c *Config) { c.SecretKey = "hidden " },
		"Passphrase: carriage":       func(c *Config) { c.Passphrase = "hidden\r" },
		"Passphrase: zero":           func(c *Config) { c.Passphrase = "hidden\x00x" },
		"Passphrase: space at start": func(c *Config) { c.Passphrase = "\thidden" },
		"Passphrase: only spaces":    func(c *Config) { c.Passphrase = "  " },
		"Endpoint: empty":            func(c *Config) { c.Endpoint = "" },
		"Endpoint: port":             func(c *Config) { c.Endpoint = "host:hidden" },
		"Endpoint: scheme":           func(c *Config) { c.Endpoint = "http://hidden" },
		"Region: empty":              func(c *Config) { c.Region = "" },
		"Bucket: empty":              func(c *Config) { c.Bucket = "" },
		"Name: other place":          func(c *Config) { c.Name = "../hidden" },
		"Name: empty":                func(c *Config) { c.Name = "" },
		"Days: zero":                 func(c *Config) { c.Days = 0 },
		"Data: relative":             func(c *Config) { c.Data = "hidden/data" },
		"Data: not clean":            func(c *Config) { c.Data = "/hidden/../data" },
		"Data: root":                 func(c *Config) { c.Data = "/" },
		"Spool: same as data":        func(c *Config) { c.Spool = c.Data },
		"Spool: inside data":         func(c *Config) { c.Spool = c.Data + "/spool" },
		"Spool: around data":         func(c *Config) { c.Spool = "/var/lib/postgresql/19" },
		"Socket: relative":           func(c *Config) { c.Socket = "hidden" },
		"Port: text":                 func(c *Config) { c.Port = "hidden" },
		"Port: too large":            func(c *Config) { c.Port = "65536" },
		"User: new line":             func(c *Config) { c.User = "a\nhidden" },
		"CAFile: relative":           func(c *Config) { c.CAFile = "hidden.pem" },
	} {
		c := testConfig()
		change(&c)
		content, err := c.render()
		field, _, _ := strings.Cut(name, ":")
		if err == nil || content != "" {
			t.Errorf("%s: accepted", name)
		} else if !strings.HasPrefix(err.Error(), field+" ") || strings.Contains(err.Error(), "hidden") {
			t.Errorf("%s: the error does not name the field, or it shows the value: %v", name, err)
		}
	}
	// A folder that only starts with the same letters is a different folder.
	c := testConfig()
	c.Spool = c.Data + "-spool"
	if _, err := c.render(); err != nil {
		t.Error(err)
	}
}
