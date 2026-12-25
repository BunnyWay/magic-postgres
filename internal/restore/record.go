package restore

import (
	"errors"
	"io/fs"
	"path/filepath"
)

const (
	// recordFile is inside the database folder, so it appears together with the
	// database, and goes into its backups. A copy of a copy, or a restored copy,
	// then still knows what it is.
	recordFile  = "magic-restore.json"
	recordDraft = "magic-restore.tmp"
)

// Record tells how a database came to the volume. The administrator of the
// database can change it, so it protects from accidents, and not from them.
type Record struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	Kind    Kind   `json:"kind"`
	// Request is empty for the newest data without an approval. The image does
	// not make such a restore now, but a volume can have it.
	Request string `json:"request,omitempty"`
	// Approval is the approval in the receipt.
	Approval string `json:"approval,omitempty"`
	Place    string `json:"place"`
	SystemID uint64 `json:"system_id,string"`
	Timeline uint32 `json:"timeline"`
	Backup   string `json:"backup"`
	// Settled means that the receipt has the result.
	Settled bool `json:"settled"`
	// Copy is the ID of the restore that made the database a copy. It stays in
	// later restores.
	Copy string `json:"copy,omitempty"`
	// Adopted means that the customer accepted the copy.
	Adopted bool `json:"adopted,omitempty"`
}

func (r *Record) valid() bool {
	return r.Version == formatVersion && idPattern.MatchString(r.ID) && r.Place != "" && r.SystemID != 0 && r.Timeline > 1 &&
		(r.Approval == "" || digestPattern.MatchString(r.Approval)) &&
		(r.Copy == "" || idPattern.MatchString(r.Copy)) &&
		(r.Kind == Newest && r.Request == "" || (r.Kind == Moment || r.Kind == Copy || r.Kind == Recovery) && digestPattern.MatchString(r.Request))
}

// readRecord returns nothing if the database did not come from a restore.
func readRecord(data string) (*Record, error) {
	content, err := readFile(filepath.Join(data, recordFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var r Record
	if err == nil {
		err = decode(content, &r)
	}
	if err != nil || !r.valid() {
		return nil, because(ReasonReceipt, "the file "+recordFile+" is damaged, or from a different version of the image", err)
	}
	return &r, nil
}

func writeRecord(data string, r Record, own func(string) error) error {
	r.Version = formatVersion
	if err := replace(filepath.Join(data, recordDraft), filepath.Join(data, recordFile), encode(r), own); err != nil {
		return because(ReasonVolume, "the image cannot write "+recordFile, err)
	}
	return nil
}
