package server

import (
	"slices"
	"strings"
	"testing"
)

// TestStandbyOptions: the customer, and the files from the volume of the primary,
// cannot end the standby state, start a job, or reach S3.
func TestStandbyOptions(t *testing.T) {
	const connection = "host=203.0.113.7 passfile=/x"
	want := map[string]string{
		"hot_standby": "on", "primary_conninfo": connection, "primary_slot_name": "slot", "archive_mode": "off", "restore_command": "",
		"archive_cleanup_command": "", "recovery_end_command": "",
		"recovery_target": "", "recovery_target_lsn": "", "recovery_target_name": "", "recovery_target_time": "", "recovery_target_xid": "",
		"recovery_target_timeline": "latest", "cron.launch_active_jobs": "off", "default_transaction_read_only": "on",
	}
	s := &Server{Extra: "archive_mode = on\nrestore_command = 'mine'", Args: []string{"-c", "hot_standby=off"}}
	if slices.ContainsFunc(s.fixed(), func(o [2]string) bool { _, ours := want[o[0]]; return ours }) {
		t.Errorf("a primary has an option of a replica: %v", s.fixed())
	}
	if !strings.Contains(s.configuration("/v"), "cron.database_name = ''\n") {
		t.Error("a primary has no database for its jobs")
	}
	s.Standby = &Standby{Connection: connection, Slot: "slot"}
	config := s.configuration("/v")
	if strings.Contains(config, "cron.database_name") {
		t.Error("the replica has a database for jobs")
	}
	for name, value := range want {
		if got := last(s.fixed(), name); got != value {
			t.Errorf("%s is %q, want %q", name, got, value)
		}
		line := "\n" + name + " = " + quote(value) + "\n"
		if at := strings.LastIndex(config, "\n"+name+" = "); at < 0 || !strings.HasPrefix(config[at:], line) {
			t.Errorf("the configuration does not end with %q", line)
		}
	}

	// A look at the volume before the start connects to nobody, and stays a replica.
	private := s.private("/private").fixed()
	for name, value := range map[string]string{"primary_conninfo": "", "primary_slot_name": "", "hot_standby": "on", "cron.launch_active_jobs": "off"} {
		if got := last(private, name); got != value {
			t.Errorf("in private, %s is %q, want %q", name, got, value)
		}
	}
	if last(s.fixed(), "primary_conninfo") != connection {
		t.Error("the private server changed the normal one")
	}
}

// TestFollowed has a part of a real answer of pg_controldata.
func TestFollowed(t *testing.T) {
	const answer = `Database cluster state:               in archive recovery
Latest checkpoint's TimeLineID:       2
Min recovery ending loc's timeline:   3
max_connections setting:              200
max_worker_processes setting:         8
max_wal_senders setting:              10
max_prepared_xacts setting:           0
max_locks_per_xact setting:           128
`
	f, err := followed(answer)
	want := []Setting{{"max_connections", 200}, {"max_worker_processes", 8}, {"max_wal_senders", 10}, {"max_prepared_transactions", 0}, {"max_locks_per_transaction", 128}}
	if err != nil || f.Timeline != 3 || !slices.Equal(f.Settings, want) {
		t.Errorf("%+v %v", f, err)
	}
	for _, missing := range []string{"max_locks_per_xact", "TimeLineID:       2\nMin recovery ending loc's timeline"} {
		if f, err := followed(strings.Replace(answer, missing, "other", 1)); err == nil {
			t.Errorf("without %q: %+v", missing, f)
		}
	}
}
