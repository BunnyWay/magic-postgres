package backup

import (
	"errors"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Stanza is the name of the database inside its own place in S3.
const Stanza = "main"

// Config is what the backup tool must know. SecretKey and Passphrase are in
// the generated file, and nowhere else.
type Config struct {
	// Endpoint is a host name, with an optional port.
	Endpoint, Region, Bucket string
	SecretKey                Secret
	// Passphrase is empty for a backup without encryption.
	Passphrase Secret
	// Name separates the databases in one bucket.
	Name string
	// Days is how far back a restore must be possible.
	Days int
	// Data is the folder of the database. Spool holds the state of uploads. It
	// must be on the volume, but outside Data.
	Data, Spool        string
	Socket, Port, User string
	// CAFile is an extra certificate to trust. Empty means those of the system.
	CAFile string
}

// Root is the place of one database in the bucket. Only the backup tool writes
// there. Any other object there makes the place not empty.
func (c Config) Root() string { return "/magic-postgres/" + c.Name + "/repo" }

var (
	namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}$`)
	hostPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)
)

// check finds values that the file cannot hold, or that are dangerous. An
// error names the field, and never the value.
func (c Config) check() error {
	host, port, hasPort := strings.Cut(c.Endpoint, ":")
	switch {
	case !hostPattern.MatchString(host) || hasPort && !isPort(port):
		return errors.New("Endpoint must be a host name, with an optional port")
	case !hostPattern.MatchString(c.Region):
		return errors.New("Region must be the name of an S3 region")
	case !hostPattern.MatchString(c.Bucket):
		return errors.New("Bucket must be the name of a bucket")
	case !namePattern.MatchString(c.Name):
		return errors.New("Name must have only letters, numbers, dashes, and underscores")
	case c.Days < 1:
		return errors.New("Days must be 1 or more")
	case !isPort(c.Port):
		return errors.New("Port must be a number from 1 to 65535")
	}
	for _, f := range []struct {
		name, value    string
		path, optional bool
	}{
		{"SecretKey", string(c.SecretKey), false, false},
		{"Passphrase", string(c.Passphrase), false, true},
		{"User", c.User, false, false},
		{"Data", c.Data, true, false},
		{"Spool", c.Spool, true, false},
		{"Socket", c.Socket, true, false},
		{"CAFile", c.CAFile, true, true},
	} {
		switch {
		case f.value == "" && f.optional:
		case f.value == "":
			return errors.New(f.name + " must have a value")
		// A new line adds an option. The tool removes spaces at the ends, so
		// the value is then a different one.
		case strings.ContainsFunc(f.value, unicode.IsControl) || strings.TrimSpace(f.value) != f.value:
			return errors.New(f.name + " must be one line, without a space at the start or the end")
		case f.path && (!filepath.IsAbs(f.value) || filepath.Clean(f.value) != f.value || f.value == "/"):
			return errors.New(f.name + " must be a full path")
		}
	}
	if inside(c.Data, c.Spool) || inside(c.Spool, c.Data) {
		return errors.New("Spool must be outside the folder of the database")
	}
	return nil
}

func isPort(v string) bool {
	n, err := strconv.ParseUint(v, 10, 16)
	return err == nil && n > 0
}

// inside tells if a path is a folder, or is in it.
func inside(folder, path string) bool {
	return path == folder || strings.HasPrefix(path, strings.TrimSuffix(folder, "/")+"/")
}

// render returns the configuration file. It contains the secrets.
func (c Config) render() (string, error) {
	if err := c.check(); err != nil {
		return "", err
	}
	var b strings.Builder
	line := func(name, value string) { b.WriteString(name + "=" + value + "\n") }

	b.WriteString("[global]\n")
	line("repo1-type", "s3")
	line("repo1-path", c.Root())
	host, port, _ := strings.Cut(c.Endpoint, ":")
	line("repo1-s3-endpoint", host)
	if port != "" {
		line("repo1-storage-port", port)
	}
	line("repo1-s3-region", c.Region)
	line("repo1-s3-bucket", c.Bucket)
	// Bunny S3 uses the name of the zone as the access key.
	line("repo1-s3-key", c.Bucket)
	line("repo1-s3-key-secret", string(c.SecretKey))
	line("repo1-s3-uri-style", "path")
	line("repo1-storage-verify-tls", "y")
	if c.CAFile != "" {
		line("repo1-storage-ca-file", c.CAFile)
	}
	if c.Passphrase == "" {
		line("repo1-cipher-type", "none")
	} else {
		line("repo1-cipher-type", "aes-256-cbc")
		line("repo1-cipher-pass", string(c.Passphrase))
	}
	line("repo1-bundle", "y")
	// The tool never selects a backup to delete, also if a person runs it. The
	// type Old has the reason.
	line("repo1-retention-full-type", "count")
	line("repo1-retention-full", keepAll)
	line("expire-auto", "n")
	line("start-fast", "y")
	// There is no archive-push-queue-max. With it, the tool drops changes and
	// tells Postgres that they are safe. Journal does this in the open.
	line("archive-async", "y")
	line("spool-path", c.Spool)
	// The standard output must contain only the answer.
	line("log-level-console", "off")
	line("log-level-stderr", "warn")
	line("log-level-file", "off")

	b.WriteString("\n[global:archive-push]\n")
	line("process-max", "4")

	// The check before a deletion reads every file, and most of its time is CPU.
	// Two processes use about one CPU, so that the database keeps the rest.
	b.WriteString("\n[global:verify]\n")
	line("process-max", "2")

	b.WriteString("\n[" + Stanza + "]\n")
	line("pg1-path", c.Data)
	line("pg1-socket-path", c.Socket)
	line("pg1-port", c.Port)
	line("pg1-user", c.User)
	return b.String(), nil
}
