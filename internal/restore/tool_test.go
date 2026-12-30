package restore

import (
	"slices"
	"strings"
	"testing"
)

func TestToolArgs(t *testing.T) {
	got := newestPlan().ToolArgs("/v/a.restoring/data")
	want := []string{"restore", "--pg1-path=/v/a.restoring/data", "--set=20261224-122000F", "--target-timeline=1", "--checksum-page-error", "--type=default"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	p := momentPlan()
	p.Target = p.Target.Add(5000)
	got = p.ToolArgs("/x")
	want = []string{"restore", "--pg1-path=/x", "--set=20261224-122000F", "--target-timeline=1", "--checksum-page-error", "--type=time",
		"--target=2026-12-24 12:30:00.000005+00", "--target-action=promote"}
	if !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// TestReplayOptions names each option that a safe replay needs.
func TestReplayOptions(t *testing.T) {
	got := map[string]string{}
	for _, o := range ReplayOptions() {
		if _, two := got[o[0]]; two {
			t.Errorf("%s is there two times", o[0])
		}
		got[o[0]] = o[1]
	}
	for option, want := range map[string]string{
		"listen_addresses": "", "ssl": "off", "event_triggers": "off", "shared_preload_libraries": "", "session_preload_libraries": "", "local_preload_libraries": "",
		"cron.launch_active_jobs": "off", "max_logical_replication_workers": "0", "primary_conninfo": "",
		"archive_mode": "on", "archive_command": "", "archive_library": "", "archive_cleanup_command": "", "recovery_end_command": "",
		"fsync": "on", "full_page_writes": "on", "ignore_invalid_pages": "off", "zero_damaged_pages": "off",
		"hot_standby": "off", "logging_collector": "off", "log_destination": "stderr", "log_min_messages": "warning", "log_line_prefix": "%m [%p] ",
		"log_timezone": "UTC", "TimeZone": "UTC", "lc_messages": "C",
	} {
		if value, ok := got[option]; !ok || value != want {
			t.Errorf("%s: %q, want %q", option, value, want)
		}
	}
	if held := HeldOptions(); !slices.Equal(held, [][2]string{{"cron.launch_active_jobs", "off"}}) {
		t.Errorf("%v", held)
	}
}

func TestParseContents(t *testing.T) {
	const label = "20261224-122000F"
	good := `[{"name":"main","backup":[{"label":"` + label + `","error":false,"info":{"size":23887488},"database-ref":[{"name":"postgres","oid":5}],"link":null,"tablespace":null}]}]`
	c, err := ParseContents([]byte(good), label)
	if err != nil || c.Label != label || c.Size != 23887488 || c.Tablespaces != 0 {
		t.Errorf("%+v %v", c, err)
	}
	with := strings.Replace(good, `"tablespace":null`, `"tablespace":[{"name":"fast","destination":"/fast","oid":16400}]`, 1)
	if c, err := ParseContents([]byte(with), label); err != nil || c.Tablespaces != 1 {
		t.Errorf("%+v %v", c, err)
	}
	// These are the answers for a link to a directory, and for one more to a file.
	with = strings.Replace(good, `"link":null`, `"link":[{"destination":"../pg_hba.conf","name":"pg_hba.conf"},{"destination":"../wal","name":"pg_wal"}]`, 1)
	if c, err := ParseContents([]byte(with), label); err != nil || !slices.Equal(c.Links, []string{"pg_hba.conf", "pg_wal"}) {
		t.Errorf("%+v %v", c, err)
	}
	for title, change := range map[string][2]string{
		"no answer":           {good, ""},
		"no database":         {good, "[]"},
		"other backup":        {label, "20261224-120200F"},
		"no size":             {"23887488", "0"},
		"not in detail":       {`,"tablespace":null`, ""},
		"no list of database": {`"database-ref":[{"name":"postgres","oid":5}],`, ""},
		"wrong tablespaces":   {`"tablespace":null`, `"tablespace":{}`},
		"no list of links":    {`"link":null,`, ""},
		"wrong links":         {`"link":null`, `"link":{}`},
		"link without a name": {`"link":null`, `"link":[{"destination":"../wal"}]`},
		"damaged":             {`"error":false`, `"error":true`},
		"no error field":      {`"error":false,`, ""},
		"list of damage":      {`"link":null`, `"error-list":["base/1/2"],"link":null`},
		"two databases":       {`"tablespace":null}]}]`, `"tablespace":null}]},{}]`},
	} {
		if c, err := ParseContents([]byte(strings.Replace(good, change[0], change[1], 1)), label); reasonOf(err) != ReasonDamaged {
			t.Errorf("%s: %+v %v", title, c, err)
		}
	}
}

// TestReplayLogEnd has the lines of a replay that did not get to its end. They
// come from Postgres 19.
func TestReplayLogEnd(t *testing.T) {
	var l ReplayLog
	l.Write([]byte(line + "redo done at 0/02549EE0 system usage: CPU: user: 0.07 s, system: 0.04 s, elapsed: 4.04 s\n"))
	if l.missed {
		t.Error("this is a normal end")
	}
	l.Write([]byte(strings.Replace(line, "LOG", "FATAL", 1) + "recovery ended before configured recovery target was reached\n"))
	if !l.missed {
		t.Error("nobody sees that Postgres did not get to the moment")
	}
}

// TestReplayLogDamage has the lines of Postgres 19 for a damaged change file. It
// then opens the database as after a good replay.
func TestReplayLogDamage(t *testing.T) {
	file := line + `restored log file "` + name(1, 39) + `" from archive` + "\n"
	redo := line + "redo done at 0/0277FD90 system usage: CPU: user: 0.10 s, system: 0.03 s, elapsed: 1.34 s\n"
	for title, c := range map[string]struct {
		text string
		good bool
	}{
		"good":             {file + redo + file, true},
		"progress":         {file + line + "redo in progress, elapsed time: 10.00 s, current LSN: 0/2700028\n" + redo, true},
		"other process":    {file + strings.Replace(line, "[39]", "[7]", 1) + "restartpoint complete\n" + redo, true},
		"text of the tool": {file + "WARN: repo1: something\n" + redo, true},
		"damaged":          {file + line + "invalid magic number D1DD in WAL segment 000000010000000000000027, LSN 0/02780000, offset 524288\n" + redo, false},
		"damaged, again":   {file + line + "incorrect resource manager data checksum in record at 0/02780000\n" + redo + file, false},
		"no end":           {file, false},
		"no file":          {redo, false},
	} {
		var l ReplayLog
		l.Write([]byte(c.text))
		if got := l.Evidence().ReadAll; got != c.good {
			t.Errorf("%s: %v", title, got)
		}
	}
}
