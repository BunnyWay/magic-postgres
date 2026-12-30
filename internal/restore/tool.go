package restore

import (
	"encoding/json"
	"strconv"
)

// ToolArgs returns the command of pgBackRest 2.60.2 that follows the plan. It
// has no secret. The caller adds the file with the options of the source.
//
// Each decision is explicit: the tool can select a different backup and a
// different timeline on its own.
func (p Plan) ToolArgs(folder string) []string {
	args := []string{"restore", "--pg1-path=" + folder, "--set=" + p.Backup,
		"--target-timeline=" + strconv.FormatUint(uint64(p.Timeline), 10),
		// Without this, damaged data is only a warning.
		"--checksum-page-error"}
	if p.Target.IsZero() {
		return append(args, "--type=default")
	}
	return append(args, "--type=time", "--target="+p.Target.UTC().Format("2006-01-02 15:04:05.000000")+"+00", "--target-action=promote")
}

// ReplayOptions are the options of Postgres for the replay. They must win over
// each file, because the files come from the backup. The caller adds the socket,
// the access rules, and the folder.
func ReplayOptions() [][2]string {
	return append(HeldOptions(), [][2]string{
		// Nobody can connect, and nothing goes out. The files for TLS are not in a
		// backup, so Postgres would not start with them.
		{"listen_addresses", ""},
		{"ssl", "off"},
		{"event_triggers", "off"},
		{"hot_standby", "off"},
		{"primary_conninfo", ""},
		// Scheduled jobs and subscriptions would begin directly after the replay.
		{"shared_preload_libraries", ""},
		{"session_preload_libraries", ""},
		{"local_preload_libraries", ""},
		{"max_logical_replication_workers", "0"},
		// Postgres marks its files for the archive, but sends nothing. With "off",
		// the history of the new timeline would never go to the archive.
		{"archive_mode", "on"},
		{"archive_command", ""},
		{"archive_library", ""},
		{"archive_cleanup_command", ""},
		{"recovery_end_command", ""},
		// The result must be safe on the volume, and damage must be an error.
		{"fsync", "on"},
		{"full_page_writes", "on"},
		{"ignore_invalid_pages", "off"},
		{"zero_damaged_pages", "off"},
		// ReplayLog needs these.
		{"logging_collector", "off"},
		{"log_destination", "stderr"},
		{"log_min_messages", "warning"},
		{"log_line_prefix", "%m [%p] "},
		{"log_timezone", "UTC"},
		{"TimeZone", "UTC"},
		{"lc_messages", "C"},
	}...)
}

// HeldOptions are the options for each start of a copy that nobody adopted.
func HeldOptions() [][2]string { return [][2]string{{"cron.launch_active_jobs", "off"}} }

// Contents is what the backup tool knows about the files of one backup.
type Contents struct {
	Label string
	// Tablespaces is the number of tablespaces.
	Tablespaces int
	// Links are the names of the links to directories and files.
	Links []string
	// Size is the size of the database on the volume.
	Size int64
}

// ParseContents reads "info --set=<label> --output=json" of pgBackRest 2.60.2.
// Without "--set", the answer does not have the tablespaces. Then this is an
// error, and not a backup without tablespaces.
func ParseContents(content []byte, label string) (Contents, error) {
	var answers []struct{ Backup []map[string]json.RawMessage }
	wrong := func(detail string, err error) (Contents, error) {
		return Contents{}, because(ReasonDamaged, detail, err)
	}
	if err := json.Unmarshal(content, &answers); err != nil || len(answers) != 1 || len(answers[0].Backup) != 1 {
		return wrong("the backup tool gives no details about the backup", err)
	}
	b := answers[0].Backup[0]
	var c Contents
	var info struct{ Size int64 }
	var tablespaces, databases []json.RawMessage
	var links []struct{ Name string }
	var damaged *bool
	for name, v := range map[string]any{"label": &c.Label, "info": &info, "tablespace": &tablespaces, "link": &links, "database-ref": &databases, "error": &damaged} {
		if b[name] == nil {
			return wrong("the backup tool gives no complete details about the backup", nil)
		}
		if err := json.Unmarshal(b[name], v); err != nil {
			return wrong("the backup tool gives details that the image does not understand", err)
		}
	}
	if list := b["error-list"]; damaged == nil || *damaged || list != nil && string(list) != "null" {
		return wrong("the backup has damaged data", nil)
	}
	if c.Label != label || info.Size <= 0 {
		return wrong("the backup tool gives details about a different backup", nil)
	}
	for _, l := range links {
		if l.Name == "" {
			return wrong("the backup tool gives a link without a name", nil)
		}
		c.Links = append(c.Links, l.Name)
	}
	c.Size, c.Tablespaces = info.Size, len(tablespaces)
	return c, nil
}
