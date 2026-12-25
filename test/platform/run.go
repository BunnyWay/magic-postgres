package platform

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/scale"
)

// Kind is the type of a resource.
type Kind string

const (
	App    Kind = "app"
	Zone   Kind = "zone"
	Volume Kind = "volume"
)

// Resource is one item in a list of the platform.
type Resource struct {
	ID   string `json:"id,omitempty"`
	Name string `json:"name"`
	// App is the ID of the app of a volume.
	App string `json:"app,omitempty"`
}

// State is what we know about a resource.
type State string

const (
	// Planned has a name, and nobody created it.
	Planned State = "planned"
	// Sent means that the creation started. Without an ID, the resource can
	// exist or not.
	Sent State = "sent"
	// Owned has an ID.
	Owned State = "owned"
	// Deleting means that the deletion started.
	Deleting State = "deleting"
	// Gone means that a complete list did not have it.
	Gone State = "gone"
)

// Entry is a resource of the run. The file has it before the creation starts.
type Entry struct {
	Kind Kind `json:"kind"`
	Resource
	// Owner is the name of the app of a volume. The app creates the volume.
	Owner string `json:"owner,omitempty"`
	State State  `json:"state"`

	PlannedAt time.Time `json:"planned_at"`
	SentAt    time.Time `json:"sent_at,omitzero"`
	OwnedAt   time.Time `json:"owned_at,omitzero"`
	// SeenAt is the newest list with this ID and this name. A deletion needs it.
	SeenAt    time.Time `json:"seen_at,omitzero"`
	DeletedAt time.Time `json:"deleted_at,omitzero"`
	GoneAt    time.Time `json:"gone_at,omitzero"`
	Note      string    `json:"note,omitempty"`
	// Config is the sum of the checked file of an app. Without a file, it says
	// that the creation is only simulated.
	Config string `json:"config,omitempty"`
}

// Listing is one list of the platform.
type Listing struct {
	Kind Kind `json:"kind"`
	// App is the ID of the app, for volumes.
	App string `json:"app,omitempty"`
	// At is when the list was requested.
	At time.Time `json:"at"`
	// Complete tells that nothing is missing in the list.
	Complete bool `json:"complete"`
	// Unknown is the reason why nobody knows if the list is complete. Without it,
	// a list that is not complete surely misses something.
	Unknown   string     `json:"unknown,omitempty"`
	Source    string     `json:"source"`
	Resources []Resource `json:"resources"`
}

// Inventory is what the run keeps of the newest list. It has no name of a
// resource that belongs to somebody else.
type Inventory struct {
	Kind     Kind      `json:"kind"`
	App      string    `json:"app,omitempty"`
	At       time.Time `json:"at"`
	Complete bool      `json:"complete"`
	Unknown  string    `json:"unknown,omitempty"`
	Source   string    `json:"source"`
	// Others has the marks of all resources that never belong to this run. See
	// Run.mark.
	Others []string `json:"others"`
	// Unplanned has resources that look like a part of this run, but have no
	// plan. The run never deletes them.
	Unplanned []Resource `json:"unplanned"`
}

// Facts is what the platform says about an app. An empty field is unknown.
type Facts struct {
	App     string    `json:"app"`
	At      time.Time `json:"at"`
	Source  string    `json:"source"`
	Image   string    `json:"image"`
	Region  string    `json:"region"`
	Runtime string    `json:"runtime"`
	CPU     string    `json:"cpu"`
	Memory  string    `json:"memory"`
	Volume  string    `json:"volume"`
}

// Case is the result of one case on one app.
type Case struct {
	Name   string    `json:"name"`
	App    string    `json:"app"`
	Pass   bool      `json:"pass"`
	At     time.Time `json:"at"`
	Source string    `json:"source"`
	// SHA256 and Bytes identify the output. The run never copies the output,
	// because it can contain a password.
	SHA256 string `json:"sha256"`
	Bytes  int    `json:"bytes"`
}

// Pause stops the work, and not the cost.
type Pause struct {
	At      time.Time `json:"at"`
	Reason  string    `json:"reason"`
	Resumed time.Time `json:"resumed,omitzero"`
}

// Problem never disappears from a run.
type Problem struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
}

// Run is the file of one run.
type Run struct {
	ID string `json:"run"`
	// Simulated tells that all answers are from a stand-in.
	Simulated bool `json:"simulated"`
	Spec      Spec `json:"spec"`
	// Estimate is the worst case in USD, or the allowance. Reserved is what older
	// runs can still cost, because the bill comes later.
	Estimate float64 `json:"estimate_usd"`
	Reserved float64 `json:"reserved_usd"`

	Started time.Time `json:"started"`
	// After WorkUntil, no creation starts. The cleanup must end before
	// CleanupUntil, but it also works later.
	WorkUntil    time.Time `json:"work_until"`
	CleanupUntil time.Time `json:"cleanup_until"`
	Closed       time.Time `json:"closed,omitzero"`

	Spend       []Spend      `json:"spend"`
	Image       *ImageCheck  `json:"image"`
	Entries     []*Entry     `json:"resources"`
	Inventories []*Inventory `json:"inventories"`
	Facts       []Facts      `json:"facts"`
	Cases       []Case       `json:"cases"`
	Pauses      []Pause      `json:"pauses"`
	Problems    []Problem    `json:"problems"`
}

const (
	// callLimit is the longest time for one command of the CLI.
	callLimit = 5 * time.Minute
	// listAge is how old a list can be for a creation or a deletion.
	listAge = 10 * time.Minute
	// imageAge is how old the check of the image can be, because a person can make
	// the package public.
	imageAge = time.Hour
	// settle is how long a resource can need to appear in a list, or to
	// disappear. The real time is unknown.
	settle = 15 * time.Minute
	// billingDelay is how long the cost of a closed run can be missing in the
	// measured cost. The real time is unknown.
	billingDelay = 48 * time.Hour
)

var roleName = regexp.MustCompile(`^[a-z][a-z0-9]{0,11}\z`)

func (r *Run) problem(now time.Time, format string, args ...any) {
	r.Problems = append(r.Problems, Problem{now, fmt.Sprintf(format, args...)})
}

// find returns the first entry with this name.
func (r *Run) find(kind Kind, name string) *Entry {
	for _, e := range r.Entries {
		if e.Kind == kind && e.Name == name {
			return e
		}
	}
	return nil
}

func (r *Run) byID(kind Kind, id string) *Entry {
	for _, e := range r.Entries {
		if id != "" && e.Kind == kind && e.ID == id {
			return e
		}
	}
	return nil
}

func (r *Run) inventory(kind Kind, app string) *Inventory {
	for _, i := range r.Inventories {
		if i.Kind == kind && i.App == app {
			return i
		}
	}
	return nil
}

// mark replaces the ID of a resource of somebody else, so the run can recognize
// it later and does not show it. It is no protection for a short number: somebody
// with the file can try all of them.
func (r *Run) mark(kind Kind, id string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(r.ID+" "+string(kind)+" "+id)))[:16]
}

// doubt tells why a list does not prove an absence, or nothing.
func (i *Inventory) doubt() string {
	switch {
	case i.Complete:
		return ""
	case i.Unknown != "":
		return "nobody knows if it is complete: " + i.Unknown
	}
	return "it is not complete"
}

func (r *Run) paused() bool {
	return len(r.Pauses) > 0 && r.Pauses[len(r.Pauses)-1].Resumed.IsZero()
}

// working refuses if the run is paused, or if the time is over.
func (r *Run) working(now time.Time) error {
	switch {
	case !r.Closed.IsZero():
		return errors.New("the run is closed")
	case !now.Add(callLimit).Before(r.WorkUntil):
		return fmt.Errorf("the time limit is %s. Start the cleanup", r.WorkUntil.Format(time.RFC3339))
	case r.paused():
		return ErrPaused
	}
	return nil
}

// newest returns the last amount of this kind, or nil.
func (r *Run) newest(basis scale.SpentBasis) *Spend {
	for i := len(r.Spend) - 1; i >= 0; i-- {
		if r.Spend[i].Basis == basis {
			return &r.Spend[i]
		}
	}
	return nil
}

// others is the cost of all runs before and beside this one.
func (r *Run) others() float64 {
	usd := *r.Spend[0].USD
	if a := r.newest(scale.SpentAllocated); a != nil {
		usd = max(usd, *a.USD)
	}
	return usd + r.Reserved
}

// allocation is what this run takes from the total. Resources that exist after
// the planned time continue to cost money, so it grows until the end.
func (r *Run) allocation(now time.Time) float64 {
	if !r.Closed.IsZero() {
		now = r.Closed
	}
	return r.Estimate * max(1, float64(now.Sub(r.Started))/float64(r.CleanupUntil.Sub(r.Started)))
}

// committed is the worst case of all runs until this one, in full cents. The
// next run inherits it. A bill can only make it larger.
func (r *Run) committed(now time.Time) float64 {
	usd := r.others() + r.allocation(now)
	if m := r.newest(scale.SpentMeasured); m != nil {
		usd = max(usd, *m.USD)
	}
	return math.Ceil(usd*100-1e-6) / 100
}

// affordable compares the worst case until the end of the cleanup with both
// limits. It needs one amount that is not old. An older bill still counts.
func (r *Run) affordable(now time.Time) error {
	first, bill, others := r.Spend[0], r.newest(scale.SpentMeasured), r.newest(scale.SpentAllocated)
	billed := bill != nil && bill.check(now) == nil
	if !billed && (others == nil || others.check(now) != nil) {
		return fmt.Errorf("the cost is not known now: %w", r.Spend[len(r.Spend)-1].check(now))
	}
	open, known := r.Spec.Cost(max(0, r.CleanupUntil.Sub(now).Hours()))
	if !known {
		return errors.New("the cost is unknown")
	}
	own := open
	if first.Basis == scale.SpentMeasured {
		own += *bill.USD - *first.USD
	}
	if r.Spec.Allowance != nil || first.Basis != scale.SpentMeasured || !billed {
		own = max(own, r.Estimate) // Nothing proves that the run is cheaper.
	}
	if !(own <= r.Spec.Limit) {
		return fmt.Errorf("this run can cost %.2f USD, and its limit is %.2f USD. Start the cleanup", own, r.Spec.Limit)
	}
	all := r.others() + own
	if bill != nil {
		all = max(all, *bill.USD+r.Reserved+open)
	}
	if !(all <= TotalLimit) {
		return fmt.Errorf("all runs can cost %.2f USD, and the limit is %d USD. Start the cleanup", all, TotalLimit)
	}
	return nil
}

func (r *Run) recordSpend(s Spend, now time.Time) error {
	if err := s.check(now); err != nil {
		return err
	}
	last := r.Spend[len(r.Spend)-1]
	if !s.At.After(last.At) {
		return errors.New("spent: a newer amount exists")
	}
	if old := r.newest(s.Basis); old != nil && *s.USD < *old.USD {
		return errors.New("spent: less than before. Give the cost of all runs since the first one, and not of one month")
	}
	r.Spend = append(r.Spend, s)
	return nil
}

func (r *Run) plan(kind Kind, role string, now time.Time) (string, error) {
	if err := r.working(now); err != nil {
		return "", err
	}
	if kind != App && kind != Zone {
		return "", errors.New("plan an app or a zone. An app creates its volume")
	}
	if !roleName.MatchString(role) {
		return "", errors.New("role: use up to 12 small letters and digits")
	}
	live := 0
	for _, e := range r.Entries {
		if e.Kind == kind && e.State != Gone {
			live++
		}
	}
	// The cost has one set of stored data, so it has one zone.
	if most := map[Kind]int{App: copies, Zone: 1}[kind]; live >= most {
		return "", fmt.Errorf("the budget is for at most %d of the kind %s at the same time", most, kind)
	}
	name := r.ID + "-" + role
	for i := 2; r.find(kind, name) != nil; i++ {
		name = fmt.Sprintf("%s-%s-%d", r.ID, role, i)
	}
	r.Entries = append(r.Entries, &Entry{Kind: kind, Resource: Resource{Name: name}, State: Planned, PlannedAt: now})
	if kind == App {
		r.Entries = append(r.Entries, &Entry{Kind: Volume, Resource: Resource{Name: name + "-data"}, Owner: name, State: Planned, PlannedAt: now})
	}
	return name, nil
}

// fresh returns a complete list that is not old, or an error.
func (r *Run) fresh(kind Kind, app string, now time.Time) (*Inventory, error) {
	i := r.inventory(kind, app)
	if i == nil || now.Sub(i.At) >= listAge {
		return nil, fmt.Errorf("a complete list of the kind %s from the last %v is necessary", kind, listAge)
	}
	if !i.Complete {
		return nil, fmt.Errorf("a complete list of the kind %s is necessary. The newest one: %s", kind, i.doubt())
	}
	return i, nil
}

// begin is the only way to a creation. After it, the resource can exist.
func (r *Run) begin(kind Kind, name string, now time.Time) error {
	if err := r.working(now); err != nil {
		return err
	}
	if err := r.affordable(now); err != nil {
		return err
	}
	if r.Image == nil || now.Sub(r.Image.At) > imageAge {
		return fmt.Errorf("the image was not verified in the last %v", imageAge)
	}
	for _, k := range []Kind{App, Zone} {
		if _, err := r.fresh(k, "", now); err != nil {
			return err
		}
	}
	e := r.find(kind, name)
	if e == nil || kind == Volume || e.State != Planned {
		return fmt.Errorf("the %s has no open plan. Use a new plan for each creation", kind)
	}
	for _, other := range r.Entries {
		if other.State == Sent {
			return fmt.Errorf("the creation of the %s %s is uncertain. Record a new list first", other.Kind, other.Name)
		}
	}
	for _, i := range r.Inventories {
		if len(i.Unplanned) > 0 {
			return fmt.Errorf("the %s %s is not planned. A person must look at it", i.Kind, i.Unplanned[0].ID)
		}
	}
	for _, x := range r.Entries {
		if x == e || x.Kind == Volume && kind == App && x.Owner == name {
			x.State, x.SentAt = Sent, now
		}
	}
	return nil
}

// created records the answer of a creation. If anything is strange, then the
// resource stays uncertain until the next list.
func (r *Run) created(kind Kind, name string, found []Resource, now time.Time) error {
	e := r.find(kind, name)
	if e == nil || e.State != Sent {
		return errors.New("nobody waits for this answer")
	}
	if len(found) != 1 || found[0].Name != name || !word.MatchString(found[0].ID) {
		return errors.New("the answer does not have exactly this name and one ID")
	}
	id := found[0].ID
	if i := r.inventory(kind, ""); r.byID(kind, id) != nil || i == nil || slices.Contains(i.Others, r.mark(kind, id)) {
		return errors.New("the answer has the ID of a different resource")
	}
	e.ID, e.State, e.OwnedAt = id, Owned, now
	return nil
}

func (r *Run) observe(l Listing, now time.Time) error {
	var app *Entry
	switch l.Kind {
	case App, Zone:
		if l.App != "" {
			return errors.New("list: only volumes belong to an app")
		}
	case Volume:
		if app = r.byID(App, l.App); app == nil {
			return errors.New("list: the run does not own this app")
		}
	default:
		return errors.New("list: unknown kind")
	}
	if err := checkText("list: source", l.Source); err != nil {
		return err
	}
	if l.Unknown != "" {
		if l.Complete {
			return errors.New("list: it cannot be complete and unknown")
		}
		if err := checkText("list: unknown", l.Unknown); err != nil {
			return err
		}
	}
	if l.At.Before(r.Started) || l.At.After(now.Add(skew)) {
		return errors.New("list: wrong time")
	}
	previous := r.inventory(l.Kind, l.App)
	if previous != nil && !l.At.After(previous.At) {
		return errors.New("list: a newer one exists")
	}
	ids := map[string]bool{}
	for _, f := range l.Resources {
		if !word.MatchString(f.ID) || strings.TrimSpace(f.Name) == "" || ids[f.ID] {
			return errors.New("list: each resource needs its own ID and a name")
		}
		ids[f.ID] = true
	}

	next := &Inventory{Kind: l.Kind, App: l.App, At: l.At, Complete: l.Complete, Unknown: l.Unknown, Source: l.Source}
	if previous != nil {
		next.Others = slices.Clone(previous.Others)
	}
	seen := map[*Entry]bool{}
	for _, f := range l.Resources {
		f.App = l.App
		if e := r.recognize(l, f, app, next, now); e != nil {
			seen[e] = true
		}
	}
	if l.Complete {
		for _, e := range r.Entries {
			mine := e.Kind == l.Kind && (l.Kind != Volume || e.App == l.App || e.App == "" && e.Owner == app.Name)
			if mine && !seen[e] {
				r.absent(e, l.At, now)
			}
		}
	}
	r.Inventories = slices.DeleteFunc(r.Inventories, func(i *Inventory) bool { return i == previous })
	r.Inventories = append(r.Inventories, next)
	return nil
}

// recognize returns the entry of a found resource. It puts each other resource
// into the inventory.
func (r *Run) recognize(l Listing, f Resource, app *Entry, i *Inventory, now time.Time) *Entry {
	if e := r.byID(l.Kind, f.ID); e != nil {
		if e.Name != f.Name || e.App != f.App {
			e.SeenAt = time.Time{}
			r.problem(now, "the %s %s has a different name on the platform. The run does not delete it", l.Kind, f.ID)
			return e
		}
		if e.State == Gone {
			e.State, e.GoneAt = Owned, time.Time{}
			r.problem(now, "the %s %s exists again", l.Kind, f.ID)
		}
		e.SeenAt = l.At
		return e
	}
	mark := r.mark(l.Kind, f.ID)
	var same []*Entry
	for _, e := range r.Entries {
		if e.Kind == l.Kind && e.Name == f.Name && (app == nil || e.Owner == app.Name) {
			same = append(same, e)
		}
	}
	unplanned := func() *Entry {
		i.Unplanned = append(i.Unplanned, f)
		return nil
	}
	if len(same) == 0 {
		if l.Kind == Volume || strings.HasPrefix(f.Name, r.ID+"-") {
			return unplanned()
		}
		if !slices.Contains(i.Others, mark) {
			i.Others = append(i.Others, mark)
		}
		return nil
	}
	if same[0].SentAt.IsZero() || slices.Contains(i.Others, mark) {
		r.problem(now, "the %s %s has a name of this run, but it existed before the creation", l.Kind, f.ID)
		return unplanned()
	}
	if k := slices.IndexFunc(same, func(e *Entry) bool { return e.ID == "" }); k >= 0 {
		e := same[k]
		if e.State == Gone {
			r.problem(now, "the %s %s appeared late", l.Kind, f.ID)
			for _, v := range r.Entries {
				if l.Kind == App && v.Kind == Volume && v.Owner == e.Name && v.ID == "" {
					v.State, v.SentAt, v.GoneAt = Sent, l.At, time.Time{}
				}
			}
		}
		e.Resource, e.State, e.OwnedAt, e.SeenAt, e.GoneAt = f, Owned, l.At, l.At, time.Time{}
		return e
	}
	note := "new volume after a deletion"
	if l.Kind != Volume || slices.ContainsFunc(same, func(e *Entry) bool { return e.DeletedAt.IsZero() }) {
		note = "second resource with this name"
		r.problem(now, "the %s %s is a second one with the same name", l.Kind, f.ID)
	}
	e := &Entry{Kind: l.Kind, Resource: f, Owner: same[0].Owner, State: Owned,
		PlannedAt: same[0].PlannedAt, SentAt: same[0].SentAt, OwnedAt: l.At, SeenAt: l.At, Note: note}
	r.Entries = append(r.Entries, e)
	return e
}

// absent handles an entry that a complete list does not have.
func (r *Run) absent(e *Entry, at, now time.Time) {
	gone := func(note string) { e.State, e.GoneAt, e.Note = Gone, at, note }
	switch e.State {
	case Sent:
		if at.Before(e.SentAt.Add(settle)) {
			return
		}
		gone("never appeared")
		for _, v := range r.Entries {
			if e.Kind == App && v.Kind == Volume && v.Owner == e.Name && v.State == Sent && v.App == "" {
				v.State, v.GoneAt, v.Note = Gone, at, "its app never appeared"
			}
		}
	case Owned:
		if at.Before(e.OwnedAt.Add(settle)) {
			return
		}
		gone("disappeared")
		r.problem(now, "the %s %s disappeared, and this run did not delete it", e.Kind, e.ID)
	case Deleting:
		if at.After(e.DeletedAt) {
			gone("deleted")
		}
	}
}

// target returns an entry that the run can stop or delete: a fresh list has its
// ID together with its name.
func (r *Run) target(kind Kind, id string, now time.Time) (*Entry, error) {
	e := r.byID(kind, id)
	if e == nil || !strings.HasPrefix(e.Name, r.ID+"-") || e.State != Owned && e.State != Deleting {
		return nil, fmt.Errorf("the run does not own this %s", kind)
	}
	if e.SeenAt.IsZero() || now.Sub(e.SeenAt) >= listAge {
		return nil, fmt.Errorf("the %s %s: a list from the last %v with this ID and name is necessary", kind, id, listAge)
	}
	return e, nil
}

// beginDelete works at any time, also after all limits and during a pause.
func (r *Run) beginDelete(kind Kind, id string, now time.Time) (*Entry, error) {
	e, err := r.target(kind, id, now)
	if err != nil {
		return nil, err
	}
	if kind == App {
		// After the deletion of the app, nobody can list its volumes.
		volumes, err := r.fresh(Volume, id, now)
		if err != nil {
			return nil, err
		}
		if len(volumes.Unplanned) > 0 {
			return nil, fmt.Errorf("the volume %s of this app is not planned. A person must look at it", volumes.Unplanned[0].ID)
		}
		for _, v := range r.Entries {
			if v.Kind == Volume && v.State != Gone && (v.App == id || v.App == "" && v.Owner == e.Name) {
				return nil, fmt.Errorf("the volume %s of this app is not deleted yet", v.Name)
			}
		}
	}
	e.State, e.DeletedAt = Deleting, now
	return e, nil
}

func (r *Run) pause(reason string, now time.Time) error {
	if r.paused() {
		return errors.New("the run is already paused")
	}
	if !r.Closed.IsZero() {
		return errors.New("the run is closed")
	}
	if err := checkText("reason", reason); err != nil {
		return err
	}
	r.Pauses = append(r.Pauses, Pause{At: now, Reason: reason})
	return nil
}

// resume needs new observations, because everything can change during a pause.
func (r *Run) resume(now time.Time) error {
	if !r.paused() {
		return errors.New("the run is not paused")
	}
	p := &r.Pauses[len(r.Pauses)-1]
	p.Resumed = now
	if err := r.working(now); err != nil {
		return err
	}
	// A pause changes a bill, but not an allocation: it is for the whole run.
	if r.newest(scale.SpentAllocated) == nil && !r.Spend[len(r.Spend)-1].At.After(p.At) {
		return errors.New("measure the cost again after the pause")
	}
	if err := r.affordable(now); err != nil {
		return err
	}
	if r.Image == nil || !r.Image.At.After(p.At) {
		return errors.New("verify the image again after the pause")
	}
	return r.listedAfter(p.At, "after the pause")
}

// listedAfter needs a complete list of everything from after a moment.
func (r *Run) listedAfter(at time.Time, when string) error {
	missing := func(kind Kind, app string) error {
		if i := r.inventory(kind, app); i == nil || !i.Complete || !i.At.After(at) {
			return fmt.Errorf("a complete list of the kind %s from %s is necessary", kind, when)
		}
		return nil
	}
	err := errors.Join(missing(App, ""), missing(Zone, ""))
	for _, e := range r.Entries {
		if e.Kind == App && e.ID != "" && e.State != Gone {
			err = errors.Join(err, missing(Volume, e.ID))
		}
	}
	return err
}

// close needs the proof that nothing is left.
func (r *Run) close(now time.Time) error {
	if !r.Closed.IsZero() {
		return errors.New("the run is already closed")
	}
	var left []string
	var last time.Time
	for _, e := range r.Entries {
		if e.State == Planned {
			e.State, e.Note = Gone, "never sent"
			continue
		}
		if e.State != Gone {
			left = append(left, fmt.Sprintf("%s %s %q is %s", e.Kind, e.Name, e.ID, e.State))
		}
		if e.GoneAt.After(last) {
			last = e.GoneAt
		}
	}
	for _, i := range r.Inventories {
		for _, u := range i.Unplanned {
			left = append(left, fmt.Sprintf("%s %q is not planned. A person must look at it", i.Kind, u.ID))
		}
	}
	if len(left) > 0 {
		return fmt.Errorf("not everything is gone:\n- %s", strings.Join(left, "\n- "))
	}
	if !last.IsZero() {
		if err := r.listedAfter(last.Add(settle), fmt.Sprintf("%v after the last deletion", settle)); err != nil {
			return err
		}
		if last.After(r.CleanupUntil) {
			r.problem(now, "the cleanup ended after the time that the cost contains")
		}
	}
	r.Closed = now
	return nil
}
