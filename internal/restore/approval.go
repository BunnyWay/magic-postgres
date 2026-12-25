package restore

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Approval is the decision of an operator to restore a backup to one empty
// volume, after the operator stopped the old instance. Each restore needs one,
// also with an Owner.
//
// The empty volume issues the ID for one request, so a copy of the settings has
// no effect on a different volume, and a new moment needs a new approval. An
// approval ends with its first clear result: a restored database, or a failure.
// After a crash or a stop, the same approval continues. If its volume is lost, a
// new approval gives the open attempt up.
//
// It is not a proof that the old instance ended, and it is not a lock. Two
// volumes with one approval each, or a copy of a volume, can both begin. The
// Owner then usually finds the second one, but S3 cannot promise this.
type Approval struct {
	// App is the ID of the app on the platform. Name is the name of the backups.
	App, Name string
	// ID is from the ticket on the volume.
	ID string
}

// ParseApproval reads the text of String. An error never has the value.
func ParseApproval(text string) (Approval, error) {
	parts := strings.Split(text, "/")
	if len(parts) != 3 {
		return Approval{}, problem(ReasonApproval, "it must have an app, a backup name, and an ID")
	}
	a := Approval{App: parts[0], Name: parts[1], ID: parts[2]}
	return a, a.check()
}

func (a Approval) String() string { return a.App + "/" + a.Name + "/" + a.ID }

func (a Approval) check() error {
	if !namePattern.MatchString(a.App) || !namePattern.MatchString(a.Name) || !idPattern.MatchString(a.ID) {
		return problem(ReasonApproval, "it must have an app, a backup name, and an ID")
	}
	return nil
}

// ticket is on the empty volume, next to the database folder, so no backup has
// it. It has the facts that the operator approves.
type ticket struct {
	Version  int    `json:"version"`
	ID       string `json:"id"`
	App      string `json:"app"`
	Place    string `json:"place"`
	SystemID uint64 `json:"system_id,string"`
	// Highest is the highest timeline in the backups. A higher one proves that a
	// different instance opened the database later.
	Highest uint32 `json:"highest"`
	// Request names the moment or the source. It is empty for the newest data.
	Request string `json:"request,omitempty"`
	// After is the ID of the last result in the receipt, or empty.
	After string `json:"after,omitempty"`
	// GivesUp is the ID of an open attempt that ends when this one begins. Its
	// volume is lost, or the operator does not want it.
	GivesUp string `json:"gives_up,omitempty"`
}

func (v Volume) ticketPath(end string) string { return v.Data + ".recovery." + end }

// ticket returns fs.ErrNotExist if the volume has none.
func (v Volume) ticket() (t ticket, err error) {
	content, err := readFile(v.ticketPath("json"))
	if err != nil {
		return ticket{}, err
	}
	if err := decode(content, &t); err != nil {
		return ticket{}, err
	}
	if t.Version != formatVersion || !idPattern.MatchString(t.ID) {
		return ticket{}, errors.New("the ticket is not valid")
	}
	return t, nil
}

func (v Volume) issue(t ticket) error {
	err := os.MkdirAll(filepath.Dir(v.Data), 0o755)
	if err == nil {
		err = replace(v.ticketPath("tmp"), v.ticketPath("json"), encode(t), nil)
	}
	if err != nil {
		return because(ReasonVolume, "the image cannot write the ID of the approval", err)
	}
	return nil
}

// retire deletes the ticket, so its approval never works again.
func (v Volume) retire() error {
	err := os.Remove(v.ticketPath("json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = syncFolder(filepath.Dir(v.Data))
	}
	if err != nil {
		return because(ReasonVolume, "the image cannot delete the used approval", err)
	}
	return nil
}

// facts is a ticket without an ID, for the state now.
func (e *Engine) facts(p Plan, request Request, r *Receipt) ticket {
	t := ticket{Version: formatVersion, App: e.App, Place: e.Own.Place().String(), SystemID: p.SystemID, Highest: p.Highest}
	if own := e.Own.Place(); !request.newest(own) {
		t.Request = request.digest(own)
	}
	if r.Done != nil {
		t.After = r.Done.ID
	}
	if r.Open != nil && !r.Open.Failed {
		t.GivesUp = r.Open.ID
	}
	return t
}

// Offer is an approval that an operator can give.
type Offer struct {
	Approval Approval
	// Consumed means that the request already ran one time, so the approval is
	// for the newest data.
	Consumed bool
	// GivesUp is an open attempt that ends with this approval, or nil.
	GivesUp *Attempt
}

// Offer returns the approval that an operator can give for a request on this
// empty volume. It restores nothing, and writes only the ticket. A second call
// returns the same approval, as long as the facts are the same.
func (e *Engine) Offer(ctx context.Context, r Request) (Offer, error) {
	r.Approval = nil
	receipt, err := e.readable(ctx)
	if err != nil {
		return Offer{}, err
	}
	own := e.Own.Place()
	r, kind, consumed, err := e.resolve(r, receipt)
	if err != nil {
		return Offer{}, err
	}
	p, _, err := e.find(ctx, r, kind, receipt)
	if err != nil {
		return Offer{}, err
	}

	offer := Offer{Approval: Approval{App: e.App, Name: own.Name}, Consumed: consumed}
	want, open := e.facts(p, r, receipt), receipt.Open
	if want.GivesUp != "" {
		offer.GivesUp = open
	}
	if old, err := e.Volume.ticket(); err == nil {
		offer.Approval.ID = old.ID
		digest, now := offer.Approval.digest(own), want
		mine := open != nil && open.Approval == digest
		if now.ID = old.ID; mine {
			now.GivesUp = old.GivesUp
		}
		if old == now && !receipt.consumed(digest) && !receipt.givenUp(digest) && !(mine && open.Failed) {
			if mine {
				offer.GivesUp = nil
			}
			return offer, nil
		}
	}
	want.ID = rand.Text()
	offer.Approval.ID = want.ID
	if err := errors.Join(ctx.Err(), e.Volume.issue(want)); err != nil {
		return Offer{}, err
	}
	return offer, nil
}

// readable checks what an approval needs, without an owner, and returns the
// receipt.
func (e *Engine) readable(ctx context.Context) (*Receipt, error) {
	if e.Own == nil || e.Receipts == nil || e.Major == "" {
		return nil, problem(ReasonSetup, "")
	}
	if same, _ := e.Own.Place().same(e.Receipts.Place()); !same {
		return nil, problem(ReasonSetup, "the record belongs to a different place")
	}
	if err := e.Own.Place().check(); err != nil {
		return nil, err
	}
	if !namePattern.MatchString(e.App) {
		return nil, problem(ReasonApproval, "the platform does not name the app")
	}
	if _, err := e.Volume.inspect(); err != nil {
		return nil, err
	}
	return e.receipt(ctx)
}

// approved finds the ticket of an approval on this volume. Without a clear
// match, there is no restore.
func (e *Engine) approved(a Approval) (ticket, error) {
	if a.App != e.App || a.Name != e.Own.Place().Name {
		return ticket{}, problem(ReasonApproval, "it is for a different app or backup name")
	}
	t, err := e.Volume.ticket()
	if err != nil {
		return ticket{}, because(ReasonApproval, "this volume has no clear ID for it", err)
	}
	if t.ID != a.ID {
		return ticket{}, problem(ReasonApproval, "a different volume issued it, or it is too old")
	}
	return t, nil
}

// digest names an approval in the receipt.
func (a Approval) digest(own Place) string {
	content, _ := json.Marshal([]any{1, Recovery, own.Bucket, a.Name, a.App, a.ID})
	return sum(content)
}
