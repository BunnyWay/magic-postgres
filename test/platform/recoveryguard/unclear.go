package recoveryguard

import (
	"context"
	"strconv"
	"time"
)

const (
	codeUnclear = "MP307"
	unclearText = "part of a backup"
)

// An interrupted backup can leave a data file without the backup metadata.
// TestUnclearPlace in test/image also checks this case.
func unclearFile(place string) string {
	return objects + place + "/repo/backup/main/20261201-000000F/bundle/1"
}

// UnclearNotProven is in each plan and each result of the group.
var UnclearNotProven = []string{
	"The state of the volume after the refusal. The run checks only the log and S3.",
	"An interrupted first backup. The run writes one file that such a backup can leave.",
	"Other ambiguous backup locations and a volume with a database. TestUnclearPlace in test/image checks these cases.",
}

func (r *Restore) unclear(ctx context.Context) error {
	place := placeName(r.source.Book.Run)
	r.plain, r.source.env = true, named(place)
	for _, p := range []part{
		{"Create one zone without a pull zone", func() (map[string]string, error) { return r.zone(ctx) }},
		{"Write a part of a backup into the zone", func() (map[string]string, error) { return r.leavePart(ctx, unclearFile(place)) }},
		{"Check that the image refuses the ambiguous backup location", func() (map[string]string, error) {
			return r.startRefused(ctx, r.source, codeUnclear, quietLooks)
		}},
		{"Stop the app, and compare all files of the zone", func() (map[string]string, error) {
			if err := r.stopUnit(ctx, r.source); err != nil {
				return nil, err
			}
			facts := map[string]string{}
			return facts, r.checkFiles(ctx, "", r.zoneFiles, facts)
		}},
	} {
		if err := r.source.Step(p.name, p.do); err != nil {
			return err
		}
	}
	return nil
}

// Confirm the upload before deployment. Two empty lists would also match.
func (r *Restore) leavePart(ctx context.Context, key string) (map[string]string, error) {
	if _, err := r.store.Ready(ctx, r.Time.Ready, min(r.Time.Poll, 2*time.Second)); err != nil {
		return nil, err
	}
	r.store.Write = true
	err := r.store.Put(ctx, key, []byte(unclearText))
	r.store.Write = false
	if err != nil {
		return nil, err
	}
	r.zoneFiles, err = r.stored(ctx, "")
	if err == nil && r.zoneFiles[key].Size != int64(len(unclearText)) {
		err = stop("the list of the zone does not show the file of the run")
	}
	return map[string]string{"files": strconv.Itoa(len(r.zoneFiles))}, err
}
