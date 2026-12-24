package restore

import "context"

// Fresh tells if nobody ever asked for a restore to the own place. Call it
// before the image creates an empty database there. S3 can have no backup of a
// restored database yet, and then only the record says that there was one.
func (e *Engine) Fresh(ctx context.Context) error {
	if e.Receipts == nil {
		return nil
	}
	receipt, err := e.receipt(ctx)
	if err != nil {
		return err
	}
	if receipt.Open != nil || receipt.Done != nil || receipt.Adopted != "" {
		return problem(ReasonConflict, "the record is at "+e.Receipts.Place().Receipt())
	}
	return nil
}
