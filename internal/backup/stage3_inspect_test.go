package backup

import (
	"fmt"
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/start"
)

func ok(text string) Output { return Output{Stdout: []byte(text)} }

// info is an answer of the backup tool, in the format of the recorded answers
// in testdata.
func info(code int, message, db, archive, backups string) Output {
	return ok(fmt.Sprintf(`[{"archive":[%s],"backup":[%s],"cipher":"none","db":[%s],"name":"main",
		"repo":[{"cipher":"none","key":1,"status":{"code":%d,"message":%q}}],
		"status":{"code":%[4]d,"lock":{"backup":{"held":false}},"message":%[5]q}}]`, archive, backups, db, code, message))
}

const (
	emptyRoot = `{".":{"type":"path"},"backup/":{"type":"file","size":0},"archive":{"type":"path"}}`
	oneFile   = `{"backup/main/backup.info.copy":{"type":"file","size":9}}`
)

func TestNoBackupNeedsProof(t *testing.T) {
	missing := info(1, "missing stanza path", "", "", "")
	const noZone = "HTTP request failed with 404 (Not Found):\n<Error><Code>NoSuchBucket</Code></Error>"
	for name, c := range map[string]struct {
		info    Output
		base    string
		listing Output
		state   State
		failure Failure
	}{
		"no stanza":       {missing, "", ok(emptyRoot), Empty, 0},
		"only markers":    {info(3, "missing stanza data", "", "", ""), "", ok(emptyRoot), Empty, 0},
		"no list entry":   {ok(`[]`), "", ok(`{}`), Empty, 0},
		"files exist":     {missing, "", ok(oneFile), Incomplete, 0},
		"files, no entry": {ok(`[]`), "", ok(oneFile), Incomplete, 0},
		// The tool cannot use a place where its own folders already exist.
		"empty folder of the tool": {info(3, "missing stanza data", "", "", ""), "", ok(`{"archive/main/":{"type":"file","size":0}}`), Incomplete, 0},
		"empty folder below":       {info(3, "missing stanza data", "", "", ""), "", ok(`{"backup/main/x/":{"type":"file","size":0}}`), Incomplete, 0},
		"own paths, empty":         {info(3, "missing stanza data", "", "", ""), "", ok(`{"archive":{"type":"path"},"archive/main":{"type":"path"},"backup/main":{"type":"path"}}`), Empty, 0},
		"path below":               {info(3, "missing stanza data", "", "", ""), "", ok(`{"backup":{"type":"path"},"backup/main":{"type":"path"},"backup/main/x":{"type":"path"}}`), Incomplete, 0},

		"listing is only a part": {missing, "backup", ok(`{}`), Unknown, 0},
		"listing denied":         {missing, "", Output{Exit: 41, Stderr: []byte("HTTP request failed with 403")}, Unknown, FailureDenied},
		"listing without zone":   {missing, "", Output{Exit: 39, Stderr: []byte(noZone)}, Unknown, FailureZone},
		"no zone":                {info(99, "[ProtocolError] HTTP request failed with 404 (Not Found):<Code>NoSuchBucket</Code>", "", "", ""), "", Output{Exit: 39, Stderr: []byte(noZone)}, Unknown, FailureZone},
		"zone appears":           {info(99, "[ProtocolError] HTTP request failed with 404 (Not Found):<Code>NoSuchBucket</Code>", "", "", ""), "", ok(`{}`), Unknown, FailureZone},
		"listing slow":           {missing, "", Output{Exit: 41, Stderr: []byte("ERROR: [101]: [503] Service Unavailable")}, Unknown, FailureTemporary},
		"listing without text":   {missing, "", Output{}, Unknown, 0},
		"both slow": {Output{Exit: 49, Stderr: []byte("timeout connecting to 'a'")}, "",
			Output{Exit: 49, Stderr: []byte("timeout connecting to 'a'")}, Unknown, FailureTemporary},
		"slow and unknown": {Output{Exit: 1}, "", Output{Exit: 49, Stderr: []byte("timeout connecting to 'a'")}, Unknown, 0},
		"slow and denied": {Output{Exit: 49, Stderr: []byte("timeout connecting to 'a'")}, "",
			Output{Exit: 41, Stderr: []byte("HTTP request failed with 403")}, Unknown, FailureDenied},

		"info failed, empty text":      {Output{Exit: 1}, "", ok(`{}`), Unknown, 0},
		"info failed, empty list":      {Output{Exit: 1, Stdout: []byte(`[]`)}, "", ok(`{}`), Unknown, 0},
		"info has no text":             {ok(``), "", ok(`{}`), Unknown, 0},
		"info is null":                 {ok(`null`), "", ok(`{}`), Unknown, 0},
		"info is an object":            {ok(`{}`), "", ok(`{}`), Unknown, 0},
		"info has two entries":         {ok(`[` + strings.Trim(string(missing.Stdout), "[]") + `,{"name":"other"}]`), "", ok(`{}`), Unknown, 0},
		"info is not complete":         {ok(`[{"name":"main"}]`), "", ok(`{}`), Unknown, 0},
		"info has no status":           {ok(`[{"name":"main","db":[],"repo":[{}]}]`), "", ok(`{}`), Unknown, 0},
		"info is cut":                  {ok(`[{"name":`), "", ok(`{}`), Unknown, 0},
		"info of a different database": {ok(strings.Replace(string(missing.Stdout), `"main"`, `"other"`, 1)), "", ok(`{}`), Unknown, 0},
		"good exit, S3 denied":         {info(99, "[ProtocolError] HTTP request failed with 403 (Forbidden):", "", "", ""), "", ok(`{}`), Unknown, FailureDenied},
		"good exit, S3 slow":           {info(99, "[ServiceError] [503] Service Unavailable", "", "", ""), "", ok(`{}`), Unknown, FailureTemporary},
		"good exit, wrong passphrase":  {info(99, "[CryptoError] cipher header invalid", "", "", ""), "", ok(oneFile), Unknown, FailurePassphrase},
		// A wrong passphrase gives random bytes, also in the answer.
		"answer with random bytes":   {ok("[{\"name\":\"main\",\"m\":\"key/value found outside of section at line 1: \x01\"}]"), "", ok(oneFile), Unknown, FailurePassphrase},
		"good exit, no such address": {info(99, "[HostConnectError] unable to get address for 'a': [-2] Name or service not known", "", "", ""), "", Output{Exit: 49, Stderr: []byte("unable to connect to 'a'")}, Unknown, FailureAddress},
		"good exit, other problem":   {info(99, "other", "", "", ""), "", ok(`{}`), Unknown, 0},
		"new status code":            {info(7, "new", "", "", ""), "", ok(`{}`), Unknown, 0},
		"ok, but nothing is there":   {info(0, "ok", "", "", ""), "", ok(`{}`), Unknown, 0},
		"no valid backup, no files":  {info(2, "no valid backups", "", "", ""), "", ok(`{}`), Unknown, 0},
		"database, but no files":     {info(2, "no valid backups", `{"id":1,"repo-key":1,"system-id":7,"version":"19"}`, "", ""), "", ok(`{}`), Unknown, 0},
	} {
		r := Inspect(c.info, c.base, c.listing, Want{Major: "19"})
		if r.State != c.state || r.Failure != c.failure {
			t.Errorf("%s: %v (%v), want %v (%v)", name, r.State, r.Failure, c.state, c.failure)
		}
	}
	if (Repository{}).State != Unknown {
		t.Error("a missing answer is not Unknown")
	}
}

func TestAnswerForStart(t *testing.T) {
	for _, c := range []struct {
		state State
		id    uint64
		mine  uint64
		want  start.Backup
	}{
		{Unknown, 0, 0, start.BackupNotKnown},
		{State(99), 7, 7, start.BackupNotKnown},
		{Empty, 0, 0, start.BackupNone},
		{Empty, 0, 7, start.BackupNone},
		{Usable, 7, 0, start.BackupExists},
		{Usable, 7, 7, start.BackupExists},
		// Inspect gives Foreign for this. A mistake there must not start.
		{Usable, 7, 8, start.BackupForeign},
		{Foreign, 7, 8, start.BackupForeign},
		{OtherMajor, 7, 0, start.BackupForeign},
		// The first backup of our own database did not end.
		{Incomplete, 7, 7, start.BackupStarted},
		{Incomplete, 7, 0, start.BackupUnclear},
		{Incomplete, 0, 7, start.BackupUnclear},
		{Incomplete, 0, 0, start.BackupUnclear},
		{Incomplete, 7, 8, start.BackupUnclear},
	} {
		if got := (Repository{State: c.state, SystemID: c.id}).Answer(c.mine); got != c.want {
			t.Errorf("%v of %d for %d: %v, want %v", c.state, c.id, c.mine, got, c.want)
		}
	}
}
