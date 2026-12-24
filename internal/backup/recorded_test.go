package backup

import (
	"os"
	"slices"
	"testing"

	"github.com/BunnyWay/magic-postgres/internal/start"
)

// answerOf reads an answer that the real tool gave. TestToolAnswers in
// test/image records it.
func answerOf(t *testing.T, name string) Output {
	t.Helper()
	content, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return Output{Stdout: content}
}

func TestRecordedAnswers(t *testing.T) {
	inspect := func(name string, want Want) Repository {
		return Inspect(answerOf(t, name+"-info"), "", answerOf(t, name+"-files"), want)
	}
	if r := inspect("empty", Want{Major: "19"}); r.State != Empty {
		t.Errorf("empty: %v (%v)", r.State, r.Failure)
	}

	created := inspect("created", Want{Major: "19"})
	if created.State != Incomplete || created.SystemID == 0 || created.Major != "19" || created.ArchiveID != "19-1" || len(created.Backups) != 0 {
		t.Errorf("created: %+v", created)
	}
	mine := Want{SystemID: created.SystemID, Major: "19", SegmentSize: mb}
	if r := inspect("created", mine); r.Answer(mine.SystemID) != start.BackupStarted || created.Answer(0) != start.BackupUnclear {
		t.Errorf("created: %v for its own database, %v for an empty volume", r.Answer(mine.SystemID), created.Answer(0))
	}

	r := inspect("backups", mine)
	if r.State != Usable || len(r.Backups) != 2 || len(r.Abandoned) != 0 {
		t.Fatalf("backups: %+v", r)
	}
	full, small := r.Backups[0], r.Backups[1]
	if !full.Good() || !full.Full() || !small.Good() || small.Full() || full.Stop.Before(full.Start) || small.Start.Before(full.Stop) {
		t.Errorf("%+v", r.Backups)
	}
	// The list has the change files of both backups.
	stored := r.Files.Stored(r.ArchiveID)
	if !stored[full.First] || !stored[full.Last] || !stored[small.First] || !stored[small.Last] || len(stored) != 4 {
		t.Errorf("change files: %v", stored)
	}

	for name, c := range map[string]struct {
		want  Want
		state State
	}{
		"other database": {Want{SystemID: mine.SystemID + 1, Major: "19", SegmentSize: mb}, Foreign},
		"other version":  {Want{SystemID: mine.SystemID, Major: "20", SegmentSize: mb}, OtherMajor},
	} {
		if r := inspect("backups", c.want); r.State != c.state {
			t.Errorf("%s: %v", name, r.State)
		}
	}
	// The answers of two different moments do not fit, so no backup is good.
	mixed := Inspect(answerOf(t, "backups-info"), "", answerOf(t, "created-files"), mine)
	if mixed.State != Incomplete || slices.ContainsFunc(mixed.Backups, Backup.Good) {
		t.Errorf("mixed: %+v", mixed)
	}
}
