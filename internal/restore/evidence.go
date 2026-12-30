package restore

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Evidence is what Postgres itself says about a replay. The exit code of the
// backup tool is not a part of it. The zero value proves nothing.
//
// The first group comes from SQL after the promotion, the second one from the
// log (see ReplayLog), and the last one from pg_controldata after the stop.
type Evidence struct {
	// SystemID is "select system_identifier from pg_control_system()".
	SystemID uint64
	// Promoted is "select not pg_is_in_recovery()".
	Promoted bool
	// Timeline is the first part of "select pg_walfile_name(pg_current_wal_lsn())".
	Timeline uint32
	// TargetTime and TargetTimeline are the values that Postgres used, from
	// current_setting. TargetTime is zero for an empty value.
	TargetTime     time.Time
	TargetTimeline string
	// LastCommit is "select pg_last_xact_replay_timestamp()", or zero.
	LastCommit time.Time
	// Subscriptions is "select count(*) from pg_subscription". It is empty if
	// nobody looked.
	Subscriptions *int

	// Complete means that Postgres ended the replay on its own.
	Complete bool
	// StoppedBefore is the time of the first transaction that Postgres did not
	// repeat. Without it, Postgres did not reach the target.
	StoppedBefore time.Time
	// LastFile is the last change file that Postgres received.
	LastFile string
	// ReadAll means that Postgres reported nothing between this file and the end
	// of the replay. If a file is damaged, there is a line, and the changes after
	// the damage are missing.
	ReadAll bool

	// CleanStop means that Postgres ended without an error, and that the state in
	// the control file is "shut down".
	CleanStop bool
}

// judge compares the evidence with the plan.
func (p Plan) judge(e Evidence) error {
	no := func(detail string) error { return problem(ReasonEvidence, detail) }
	switch {
	case e.SystemID == 0 || e.SystemID != p.SystemID:
		return no("Postgres reports a different database")
	case !e.Promoted || !e.Complete:
		return no("Postgres did not end the replay")
	case e.Timeline <= p.Highest:
		return no("Postgres did not begin a new timeline")
	case e.TargetTimeline != strconv.FormatUint(uint64(p.Timeline), 10) && (e.TargetTimeline != "current" || p.Timeline != p.BackupTimeline):
		return no("Postgres followed a different timeline")
	case !e.TargetTime.Equal(p.Target):
		return no("Postgres used a different moment")
	case !e.CleanStop:
		return no("Postgres did not stop cleanly")
	case e.Subscriptions == nil:
		return no("nobody looked for subscriptions")
	}
	if p.Target.IsZero() {
		if !e.StoppedBefore.IsZero() {
			return no("Postgres stopped before the end of the changes")
		}
		if err := p.reached(e.LastFile); err != nil {
			return err
		}
		if !e.ReadAll {
			return no("Postgres did not read the last change file to its end")
		}
	} else if !e.StoppedBefore.After(p.Target) || e.LastCommit.After(p.Target) {
		return no("Postgres did not stop at the moment")
	}
	if p.Kind == Copy && *e.Subscriptions > 0 {
		return problem(ReasonReplication, fmt.Sprintf("%d subscriptions", *e.Subscriptions))
	}
	return nil
}

// reached tells if a replay of the newest data got to the end. Postgres reports
// success too if it stops at a damaged file. A source that still works can have
// newer files now.
func (p Plan) reached(last string) error {
	end, err1 := parseSegment(p.End)
	got, err2 := parseSegment(last)
	n, _ := end.number(p.SegmentSize)
	m, ok := got.number(p.SegmentSize)
	if err1 != nil || err2 != nil || !ok || got.timeline != end.timeline || m < n {
		return problem(ReasonEvidence, "Postgres did not get to the last change file "+p.End)
	}
	return nil
}

// checkRestored looks at the files that the backup tool wrote. Without these,
// Postgres can start and leave the changes out. A link instead of pg_wal would
// lead out of the folder of the restore.
func checkRestored(folder, major string) error {
	if info, err := os.Lstat(filepath.Join(folder, walFolder)); err != nil || !info.IsDir() {
		return because(ReasonTool, "pg_wal is not a normal directory", err)
	}
	return checkFiles(ReasonTool, folder, major,
		[]string{"backup_label", "recovery.signal"},
		[]string{"standby.signal", "tablespace_map", "postmaster.pid"})
}

// checkReplayed looks at the files after Postgres stopped.
func checkReplayed(folder, major string, timeline uint32) error {
	history := fmt.Sprintf("%08X.history", timeline)
	return checkFiles(ReasonEvidence, folder, major,
		// The mark "ready" makes Postgres send the history to the archive later.
		// If it does not arrive, no later restore can follow this timeline.
		[]string{"pg_wal/" + history, "pg_wal/archive_status/" + history + ".ready"},
		[]string{"backup_label", "tablespace_map", "recovery.signal", "standby.signal", "postmaster.pid"})
}

func checkFiles(reason Reason, folder, major string, needed, wrong []string) error {
	version, err := readFile(filepath.Join(folder, "PG_VERSION"))
	if err != nil || major == "" || strings.TrimSpace(string(version)) != major {
		return because(reason, "the version of the database files is not correct", err)
	}
	for _, name := range append([]string{"global/pg_control"}, needed...) {
		if info, err := os.Lstat(filepath.Join(folder, name)); err != nil || !info.Mode().IsRegular() {
			return because(reason, "the file "+name+" is missing", err)
		}
	}
	for _, name := range wrong {
		if _, err := os.Lstat(filepath.Join(folder, name)); !errors.Is(err, fs.ErrNotExist) {
			return because(reason, "the file "+name+" must not be there", err)
		}
	}
	spaces, err := os.ReadDir(filepath.Join(folder, "pg_tblspc"))
	if err != nil {
		return because(reason, "the folder pg_tblspc is missing", err)
	}
	if len(spaces) > 0 {
		return problem(ReasonTablespace, "")
	}
	return nil
}
