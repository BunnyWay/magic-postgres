package scale

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/writer"
)

// Order is one write. Confirmed is zero if the result is unknown.
type Order struct {
	N         int64
	Sent      time.Time
	Confirmed time.Time
}

// Journal is the record of all writes, outside the database.
type Journal struct {
	Orders []Order
	// Lost is when the volume was lost, or zero.
	Lost time.Time
}

// lineType is the type of one line in the file.
type lineType string

const (
	// Intent is on the disk before the order goes to Postgres.
	Intent lineType = "intent"
	// Confirmed is the answer of Postgres. Only this line makes an order
	// confirmed.
	Confirmed lineType = "confirmed"
	// Unknown is an error or no answer. The order can exist or not. An intent
	// without a second line means the same.
	Unknown lineType = "unknown"
	// VolumeLost is the volume loss.
	VolumeLost lineType = "lost"
)

type line struct {
	Type lineType  `json:"type"`
	N    int64     `json:"n,omitzero"`
	At   time.Time `json:"at"`
}

// ReadJournal reads the file. A file that does not exist is an empty journal.
//
// Text after the last line break is a line that a crash or a full disk cut. It
// does not count: a cut intent was never sent, and a cut answer is an unknown
// result. Each other line that does not fit is an error, because a damaged
// record proves nothing.
func ReadJournal(path string) (j Journal, _ error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return j, nil
	}
	if err != nil {
		return j, err
	}
	defer f.Close()
	if err := lockFile(f, syscall.LOCK_SH); err != nil {
		return j, err
	}
	j, _, err = parseJournal(f)
	return j, err
}

// parseJournal also returns the length of all complete lines.
func parseJournal(f *os.File) (j Journal, size int64, _ error) {
	index := map[int64]int{}
	answered := map[int64]bool{}
	r := bufio.NewReader(f)
	for number := 1; ; number++ {
		text, err := r.ReadBytes('\n')
		if err == io.EOF {
			return j, size, nil
		}
		if err == nil {
			err = j.add(text, index, answered)
		}
		if err != nil {
			return Journal{}, 0, fmt.Errorf("%s: line %d: %w", f.Name(), number, err)
		}
		size += int64(len(text))
	}
}

func (j *Journal) add(text []byte, index map[int64]int, answered map[int64]bool) error {
	var l line
	d := json.NewDecoder(bytes.NewReader(text))
	d.DisallowUnknownFields()
	if err := d.Decode(&l); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("more than one value")
	}
	if l.At.IsZero() {
		return errors.New("no time")
	}
	if (l.N > 0) == (l.Type == VolumeLost) || l.N < 0 {
		return fmt.Errorf("wrong number %d", l.N)
	}
	i, sent := index[l.N]
	switch l.Type {
	case Intent:
		if sent {
			return fmt.Errorf("order %d is there twice", l.N)
		}
		index[l.N] = len(j.Orders)
		j.Orders = append(j.Orders, Order{N: l.N, Sent: l.At})
	case Confirmed, Unknown:
		if !sent || answered[l.N] || l.At.Before(j.Orders[i].Sent) {
			return fmt.Errorf("the answer for order %d does not fit", l.N)
		}
		answered[l.N] = true
		if l.Type == Confirmed {
			j.Orders[i].Confirmed = l.At
		}
	case VolumeLost:
		if !j.Lost.IsZero() {
			return errors.New("a second volume loss")
		}
		j.Lost = l.At
	default:
		return fmt.Errorf("unknown type %q", l.Type)
	}
	return nil
}

// repairJournal opens a journal for new lines, and removes a cut line at its
// end. It holds the lock of the file while then runs.
func repairJournal(path string, then func(*os.File, Journal) error) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFile(f, syscall.LOCK_EX); err != nil {
		return err
	}
	j, size, err := parseJournal(f)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Truncate(size), then(f, j), f.Sync()); err != nil {
		return err
	}
	return syncDir(filepath.Dir(path))
}

func writeLine(f *os.File, l line) error {
	text, err := json.Marshal(l)
	if err == nil {
		_, err = f.Write(append(text, '\n'))
	}
	return err
}

// MarkLost records the volume loss. Call it directly after the database
// stopped, and before a new database starts. The writer can still run.
func MarkLost(path string, at time.Time) error {
	if at.After(time.Now().Add(skew)) {
		return fmt.Errorf("the volume loss at %v is in the future", at)
	}
	return repairJournal(path, func(f *os.File, j Journal) error {
		if !j.Lost.IsZero() {
			return fmt.Errorf("the journal already has a volume loss at %v", j.Lost)
		}
		return writeLine(f, line{Type: VolumeLost, At: at})
	})
}

// journalFile adds lines to a journal. Only one writer can have it open, so no
// order number appears twice. After the first error, it accepts nothing.
type journalFile struct {
	mu      sync.Mutex // for f.f, err, and written
	f       *os.File
	owner   *os.File
	err     error
	written int64 // lines in the file

	syncing sync.Mutex // for sync and synced. Take it before mu.
	sync    func() error
	synced  int64 // lines on the disk

	last int64 // the highest order number
}

// ownJournal takes the lock of the only writer.
func ownJournal(path string) (*os.File, error) {
	owner, err := openLock(path+".lock", syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("%s: a different writer is active, or a verification of the copy. Stop it first", path)
	}
	return owner, err
}

// HoldWrites refuses if a writer is active, and prevents a new one until the
// call of release.
func HoldWrites(path string) (release func() error, _ error) {
	owner, err := ownJournal(path)
	if err != nil {
		return nil, err
	}
	return func() error { return closeLock(owner) }, nil
}

func openJournal(path string) (*journalFile, error) {
	owner, err := ownJournal(path)
	if err != nil {
		return nil, err
	}
	j := &journalFile{owner: owner}
	err = repairJournal(path, func(_ *os.File, record Journal) error {
		for _, o := range record.Orders {
			j.last = max(j.last, o.N)
		}
		return nil
	})
	if err == nil {
		j.f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	}
	if err != nil {
		closeLock(owner)
		return nil, err
	}
	j.sync = j.f.Sync
	return j, nil
}

// write returns when the line is on the disk.
func (f *journalFile) write(l line) error {
	number, err := f.add(l)
	if err == nil {
		err = f.flush(number)
	}
	if err != nil {
		return fmt.Errorf("the journal is broken: %w", err)
	}
	return nil
}

// add returns the number of the new line in the file.
func (f *journalFile) add(l line) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil {
		f.err = lockFile(f.f, syscall.LOCK_EX)
		if f.err == nil {
			f.err = errors.Join(writeLine(f.f, l), lockFile(f.f, syscall.LOCK_UN))
		}
	}
	if f.err == nil {
		f.written++
	}
	return f.written, f.err
}

// flush puts all lines until the number on the disk. Only one sync runs at a
// time, and it serves all lines that wait. Linux reports a failed sync only
// once, so each worker checks for an earlier failure under the same lock.
func (f *journalFile) flush(number int64) error {
	f.syncing.Lock()
	defer f.syncing.Unlock()
	f.mu.Lock()
	err, written := f.err, f.written
	f.mu.Unlock()
	if err != nil || f.synced >= number {
		return err
	}
	if err := f.sync(); err != nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.err = errors.Join(f.err, err)
		return f.err
	}
	f.synced = written
	return nil
}

// Close waits for the write and the sync that run, and keeps an earlier failure.
// A line that is not on the disk yet gets an error. The lock of the only writer
// ends last, so the next writer sees all lines.
func (f *journalFile) Close() error {
	f.syncing.Lock()
	defer f.syncing.Unlock()
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err == nil {
		f.err = os.ErrClosed
	}
	return errors.Join(f.f.Close(), closeLock(f.owner))
}

const (
	// maxPause is the longest time between two confirmed orders. A longer pause
	// can hide a loss.
	maxPause = 5 * time.Second
	// skew is the largest expected difference between two clocks.
	skew = 2 * time.Second
)

// Loss is what the volume loss did cost.
type Loss struct {
	// Lost and Backup say what was measured: the moment of the loss, and the end
	// of the backup before it.
	Lost   time.Time `json:"lost,omitzero"`
	Backup time.Time `json:"backup,omitzero"`

	// Confirmed and Uncertain are all orders. Uncertain orders have no answer, so
	// they never count for or against the database.
	Confirmed int `json:"confirmed"`
	Uncertain int `json:"uncertain"`
	Missing   int `json:"missing"`
	// Survived is how many confirmed orders from before the loss exist.
	// AfterBackup is how many of them were sent after the backup, so they come
	// from change files.
	Survived    int `json:"survived"`
	AfterBackup int `json:"after_backup"`
	// Active is how long orders were confirmed without a pause, after the backup
	// and until the loss.
	Active time.Duration `json:"active_ns"`
	// Window is the measured RPO: the age of the oldest lost order at the
	// moment of the loss.
	Window time.Duration `json:"window_ns"`
	// Longest is the longest time that one confirmed order took.
	Longest  time.Duration `json:"longest_ns"`
	Problems []string      `json:"problems"`
}

// Compare measures the loss, and finds the orders that no volume loss explains.
// The rules are those of the package writer, but several orders can run at the
// same time:
//
//   - Without a volume loss, no confirmed order is missing.
//   - A loss costs only the newest orders. If an order survived, then so did each
//     order that was confirmed before it was sent.
//   - The writer sent each order that exists.
//
// It does not say if the measurement is enough. See Gate.
func (j Journal) Compare(found map[int64]bool, backup time.Time) Loss {
	l := Loss{Lost: j.Lost, Backup: backup}
	kinds := map[string][]int64{}
	add := func(kind string, n int64) { kinds[kind] = append(kinds[kind], n) }
	var newest time.Time // when the newest surviving order was sent
	sent := map[int64]bool{}
	for _, o := range j.Orders {
		sent[o.N] = true
		if found[o.N] && o.Sent.Before(j.Lost) && o.Sent.After(newest) {
			newest = o.Sent
		}
	}
	afterBackup := backup.Add(skew)
	var active []time.Time
	for _, o := range j.Orders {
		if o.Confirmed.IsZero() {
			l.Uncertain++
			continue
		}
		l.Confirmed++
		l.Longest = max(l.Longest, o.Confirmed.Sub(o.Sent))
		before := o.Confirmed.Before(j.Lost)
		if before && o.Sent.After(afterBackup) {
			active = append(active, o.Confirmed)
		}
		if found[o.N] {
			if before {
				l.Survived++
				if o.Sent.After(afterBackup) {
					l.AfterBackup++
				}
			}
			continue
		}
		l.Missing++
		if !before {
			add("were confirmed, but are missing without a volume loss", o.N)
			continue
		}
		l.Window = max(l.Window, j.Lost.Sub(o.Confirmed))
		if o.Confirmed.Before(newest) {
			add("are missing in the middle: newer orders survived", o.N)
		}
	}
	for n := range found {
		if !sent[n] {
			add("exist, but the writer did not send them", n)
		}
	}
	for kind, numbers := range kinds {
		l.Problems = append(l.Problems, fmt.Sprintf("%d orders %s, for example order %d", len(numbers), kind, slices.Min(numbers)))
	}
	slices.Sort(l.Problems)

	// Go back from the loss until the first pause.
	slices.SortFunc(active, time.Time.Compare)
	next := j.Lost
	for _, at := range slices.Backward(active) {
		if next.Sub(at) > maxPause {
			break
		}
		next = at
		l.Active = active[len(active)-1].Sub(at)
	}
	return l
}

// Gate returns all reasons why this is no proof of the promise. An empty or
// short measurement is no proof, even if nothing was lost.
func (l Loss) Gate() []string {
	problems := slices.Clone(l.Problems)
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if l.Lost.IsZero() {
		add("no volume loss is recorded")
	}
	if l.Backup.IsZero() {
		add("no backup is recorded before the loss")
	}
	switch {
	case l.Confirmed <= 0:
		add("no confirmed order")
	case l.Survived <= 0:
		add("no confirmed order survived the loss")
	case l.AfterBackup <= 0:
		add("no order from after the backup survived, so the change files are not proven")
	}
	if l.Active <= writer.MaxLoss {
		add("after the backup and until the loss, orders ran only %v without a pause of %v. More than %v is necessary",
			l.Active.Round(time.Millisecond), maxPause, writer.MaxLoss)
	}
	if l.Window > writer.MaxLoss {
		add("the loss is %v, and the limit is %v", l.Window, writer.MaxLoss)
	}
	return problems
}
