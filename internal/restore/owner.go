package restore

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
)

// Claim is what an instance says before a write.
type Claim struct {
	// Approval is the digest of the approval that permits the restore.
	Approval string
	// Record is the receipt as this instance read or wrote it last. It is empty
	// if there was none. After the begin, it has the open attempt.
	Record []byte
}

// Owner tells if this instance may change the own place now. The engine asks
// directly before each write to S3, and before the database gets its name.
type Owner interface {
	Check(ctx context.Context, c Claim) error
}

// Approved is the Owner of the image. The approval of an operator says that the
// old instance stopped, and that this volume is the only one that restores.
// Each check then proves that no other restore changed the record.
//
// It is not a lock, because S3 has none. Two approved volumes can both pass a
// check at the same moment. The next check of one of them then fails.
type Approved struct{ Receipts Receipts }

func (a Approved) Check(ctx context.Context, c Claim) error {
	if !digestPattern.MatchString(c.Approval) {
		return problem(ReasonNoApproval, "")
	}
	content, err := a.Receipts.Read(ctx)
	if ctx.Err() == nil && errors.Is(err, fs.ErrNotExist) {
		content, err = nil, nil
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return because(ReasonReceipt, "the image cannot read it", err)
	}
	if !bytes.Equal(content, c.Record) {
		return problem(ReasonOwner, "a different restore changed the record")
	}
	return nil
}
