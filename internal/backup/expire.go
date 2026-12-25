package backup

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
)

const (
	// verifyMost is the largest repository that the image downloads for a
	// check. Nobody measured a larger one. Above it, old backups stay.
	verifyMost = 100 << 30
	// keepAll is the largest count that the tool accepts.
	keepAll = "9999999"
	// longestPause is the longest time between two backups that the image
	// explains with a normal schedule. After a longer one, the clock can be wrong.
	longestPause = 3 * smallEvery
)

// verifyLongest is the time for the check of all backups. No backup can start
// before its end, and the next one is due after a day. Only a test changes it.
var verifyLongest = 6 * time.Hour

// These are the reasons why the image ends this check.
var (
	errCheckLimit = errors.New("the check stopped at its time limit")
	errCheckGap   = errors.New("the check stopped, because there is a new gap in the changes")
)

// notConfirmed is the reason why old backups stay after a check. The detail never
// has a text of the tool.
func notConfirmed(detail string) string {
	return "the backup tool did not confirm the backups that stay: " + detail
}

// Old is one full backup that is too old, with everything that needs it.
//
// The tool can select old backups by time. But it counts a damaged full backup
// as a good one, and then deletes the good one before it. So the image selects,
// and the tool gets the name of one backup.
type Old struct {
	// Full is empty if nothing is too old.
	Full string
	// Labels are Full, and the backups that need it.
	Labels []string
	// Rest are files of an earlier deletion that did not end, and folders without
	// files. The tool deletes them too.
	Rest []string
	// Next is the oldest full backup after the deletion. The tool deletes the
	// change files before NextFirst.
	Next      string
	NextFirst Segment
	// Fulls is the number of full backups after the deletion.
	Fulls int
	// Stay are all other backups. Needed is the part of them that the customer
	// can restore from, and the first one is the base.
	Stay, Needed []string
}

// OldBackup selects the oldest backup that nobody needs. If the image is not
// sure, there is a reason, and everything stays. "last" is the newest change
// file from before the listing.
//
// The base is the newest full backup from before the kept days, because only
// this one can reach their first moment. The two newest full backups always
// stay.
func OldBackup(r Repository, j *Journal, last Segment, days int, now time.Time) (old Old, reason string) {
	switch {
	case r.State != Usable:
		return Old{}, "the repository is not safe to change: " + r.State.String()
	case days < 1:
		return Old{}, "the number of days is not correct"
	case r.Backups[len(r.Backups)-1].Stop.After(now.Add(clockError)):
		return Old{}, "the newest backup is in the future, so the clock is wrong"
	}
	var fulls []int
	for i, b := range r.Backups {
		if b.Full() {
			fulls = append(fulls, i)
		}
	}
	// A day has 24 hours here. A calendar day of a time zone can have 23.
	limit := now.Add(-time.Duration(days)*24*time.Hour - clockError)
	base := 0
	for n, i := range fulls {
		if n < len(fulls)-1 && r.Backups[i].Stop.Before(limit) {
			base = n
		}
	}
	if base == 0 {
		return Old{}, ""
	}
	oldest, next, needed := r.Backups[fulls[0]], r.Backups[fulls[1]], r.Backups[fulls[base]:]

	if fulls[0] != 0 || next.First == (Segment{}) {
		return Old{}, "the list of backups is not correct"
	}
	if needed[0].Good() && needed[0].First.Timeline < last.Timeline {
		// A restore began the newest timeline. The way from this base to its first
		// full backup needs files of both timelines, so all of them stay until a
		// full backup of the newest timeline is the base.
		return Old{}, ""
	}
	if reason := needs(needed, r, j, last); reason != "" {
		return Old{}, reason
	}
	before := needed[0]
	for _, b := range needed[1:] {
		if b.Start.Before(before.Start) || b.Start.Sub(before.Stop) > longestPause {
			return Old{}, "there is a long time between two backups, so the clock can be wrong"
		}
		before = b
	}
	if now.Sub(before.Stop) > longestPause {
		return Old{}, "the newest backup is old, so the clock can be wrong"
	}
	for _, b := range needed {
		if b.First.Timeline != last.Timeline {
			return Old{}, "the backups that stay have more than one timeline"
		}
	}
	for _, label := range r.Abandoned {
		if label >= needed[0].Label {
			return Old{}, "there is a backup that is not complete: " + label
		}
	}

	rest := append(slices.Clone(r.Abandoned), r.Emptied...)
	slices.Sort(rest)
	old = Old{Full: oldest.Label, Rest: rest, Next: next.Label, NextFirst: next.First, Fulls: len(fulls) - 1}
	for i, b := range r.Backups {
		switch {
		case i < fulls[1] && (b.Label == oldest.Label || strings.HasPrefix(b.Label, oldest.Label+"_")):
			old.Labels = append(old.Labels, b.Label)
		case i < fulls[1]:
			return Old{}, "the list of backups is not correct"
		default:
			old.Stay = append(old.Stay, b.Label)
		}
	}
	for _, b := range needed {
		old.Needed = append(old.Needed, b.Label)
	}
	return old, ""
}

// needs tells what is missing to restore each moment from the first backup to
// the newest change file. The list of S3 decides, and the journal must agree.
func needs(needed []Backup, r Repository, j *Journal, last Segment) (reason string) {
	for _, b := range needed {
		if !b.Good() {
			return "the backup " + b.Label + " is not good: " + b.Problem
		}
	}
	base, newest := needed[0], needed[len(needed)-1]
	if base.First.Timeline != last.Timeline && last != (Segment{}) {
		return "the backups have more than one timeline"
	}
	from, ok1 := base.First.number(j.SegmentSize)
	first, ok2 := j.First.number(j.SegmentSize)
	to, ok3 := last.number(j.SegmentSize)
	end, ok4 := newest.Last.number(j.SegmentSize)
	if !ok1 || !ok2 || !ok3 || !ok4 || last == (Segment{}) || j.First.Timeline > base.First.Timeline || first > from || to < end {
		return "the record of the change files does not have the complete time"
	}
	if _, open := j.open(); open || j.NeedsFull(r.Backups) || slices.ContainsFunc(j.Gaps, func(g Gap) bool {
		_, to := j.numbers(g)
		return to >= from
	}) {
		return "there is a gap in the changes"
	}
	if !r.Files.covers("archive/"+Stanza+"/"+r.ArchiveID) || !complete(r.Files.Stored(r.ArchiveID), base.First, last, j.SegmentSize) {
		return "change files are missing in S3"
	}
	return ""
}

// command deletes exactly one full backup, and the backups that need it. The
// count of 9999999 turns the selection of the tool off. The number of full
// backups that stay is the limit for the change files.
func (o Old) command(dry bool) []string {
	args := []string{"expire", "--set=" + o.Full,
		"--repo1-retention-full-type=count", "--repo1-retention-full=" + keepAll,
		"--repo1-retention-archive-type=full", "--repo1-retention-archive=" + strconv.Itoa(o.Fulls),
		"--log-level-console=detail"}
	if dry {
		args = append(args, "--dry-run")
	}
	return args
}

var (
	expireLine    = regexp.MustCompile(`^\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+ P\d+ +(?:INFO|DETAIL): (\[DRY-RUN\] )?(.*)$`)
	retentionLine = regexp.MustCompile(`^repo1: [0-9]+-[0-9]+ archive retention on backup (\S+), start = ([0-9A-F]{24})$`)
	// The tool names a folder, and not its files, if it deletes the complete folder.
	// One folder has 4 GB of changes.
	removeLine  = regexp.MustCompile(`^repo1: [0-9]+-[0-9]+ remove archive, start = ([0-9A-F]{16}(?:[0-9A-F]{8})?), stop = ([0-9A-F]{16}(?:[0-9A-F]{8})?)$`)
	folderLine  = regexp.MustCompile(`^repo1: [0-9]+-[0-9]+ remove archive path ([0-9A-F]{16})$`)
	historyLine = regexp.MustCompile(`^repo1: [0-9]+-[0-9]+ remove history file ([0-9A-F]{8})\.history(?:-\S+)?$`)
	nothingLine = regexp.MustCompile(`^repo1: [0-9]+-[0-9]+ no archive to remove$`)
)

// before tells if all change files with this beginning of their name are older
// than the oldest one that stays. An older timeline is always older.
func (o Old) before(name string) bool { return name < o.NextFirst.String()[:len(name)] }

// matches tells if the tool names exactly this deletion. One line that is
// different, or not known, is enough for a no.
func (o Old) matches(out Output, dry bool) bool {
	if out.failed() || len(strings.TrimSpace(string(out.Stderr))) > 0 {
		return false
	}
	var set, removed []string
	retention, ended := false, false
	for _, line := range strings.Split(strings.TrimRight(string(out.Stdout), "\n"), "\n") {
		m := expireLine.FindStringSubmatch(line)
		if m == nil || (m[1] != "") != dry {
			return false
		}
		text := m[2]
		if list, ok := strings.CutPrefix(text, "repo1: expire adhoc backup "); ok && set == nil {
			// The tool writes the word "set" only for two backups or more.
			list, many := strings.CutPrefix(list, "set ")
			set = strings.Split(list, ", ")
			if many != (len(set) > 1) {
				return false
			}
			continue
		}
		if label, ok := strings.CutPrefix(text, "repo1: remove expired backup "); ok {
			removed = append(removed, label)
			continue
		}
		if m := retentionLine.FindStringSubmatch(text); m != nil && !retention {
			if m[1] != o.Next || m[2] != o.NextFirst.String() {
				return false
			}
			retention = true
			continue
		}
		if m := removeLine.FindStringSubmatch(text); m != nil {
			if m[1] > m[2] || !o.before(m[2]) {
				return false
			}
			continue
		}
		if m := folderLine.FindStringSubmatch(text); m != nil && o.before(m[1]) {
			continue
		}
		if m := historyLine.FindStringSubmatch(text); m != nil && o.before(m[1]) {
			continue
		}
		switch {
		case nothingLine.MatchString(text), strings.HasPrefix(text, "expire command begin 2."), strings.HasPrefix(text, "statistics: "):
		case strings.HasPrefix(text, "expire command end: completed successfully"):
			ended = true
		default:
			return false
		}
	}
	slices.Sort(set)
	slices.Sort(removed)
	removed = slices.DeleteFunc(removed, func(label string) bool { return slices.Contains(o.Rest, label) })
	return ended && retention && slices.Equal(set, o.Labels) && slices.Equal(removed, o.Labels)
}

// look reads S3 again, and selects the oldest backup that nobody needs. If it
// did not read S3, r.known is an old list, and proves nothing.
func (r *Runner) look(ctx context.Context) (old Old, reason string, read bool) {
	before, err := r.Store.Read()
	if err != nil {
		return Old{}, "the image cannot read its record of the change files", false
	}
	found := r.Tool.inspect(ctx, r.Want)
	if found.State == Unknown {
		return Old{}, "the image cannot read S3: " + found.Failure.String(), false
	}
	j, err := r.Store.Read()
	if err != nil {
		return Old{}, "the image cannot read its record of the change files", false
	}
	r.known = found
	old, reason = OldBackup(found, j, before.Last, r.Days, r.Now())
	return old, reason, true
}

// deletion is one run of the tool. ended tells if the tool reported success.
type deletion struct {
	old   Old
	ended bool
}

// check compares S3 with the plan after a deletion, and reports the result. The
// list must be from after the deletion.
func (r *Runner) check(d deletion) (ok bool) {
	if missing := r.missing(d.old, d.ended); missing != "" {
		r.wrong = true
		r.say("deletion_wrong", message.DeletionWrong, facts{"reason": missing}, "The reason: "+missing+".")
		return false
	}
	if d.ended {
		r.say("backups_deleted", message.BackupsDeleted, facts{"backups": strings.Join(d.old.Labels, ","), "base": d.old.Needed[0]},
			"The image deleted "+strings.Join(d.old.Labels, ", ")+".")
	}
	return true
}

// deleteOld deletes the backups that are too old. It needs each proof, in this
// order, without a backup at the same time:
//
//  1. The list of S3 has all files of the backups that stay, and all change
//     files after the first of them.
//  2. The tool read all these files, and their checksums are correct.
//  3. S3 did not change during this time.
//  4. The tool says in a dry run that it deletes only what the image selected.
//
// After the deletion, the first proof must be true again. If the image cannot
// read S3 then, this check comes before the next deletion.
//
// A problem here is only a message. It never stops the next backup.
func (r *Runner) deleteOld(ctx context.Context) {
	if !r.DeleteOld || r.tidied && r.unproven == nil || r.wrong {
		return
	}
	r.tidied = true
	old, reason, read := r.look(ctx)
	if d := r.unproven; d != nil && read {
		r.unproven = nil
		if !r.check(*d) {
			return
		}
	}
	if reason == "" && old.Full == "" {
		return
	}
	if reason == "" {
		reason = r.deleteAll(ctx, old)
	}
	if reason != "" && ctx.Err() == nil {
		r.say("backups_kept", message.BackupsKept, facts{"reason": reason}, "The reason: "+reason+".")
	}
}

// deleteAll returns the reason why it stopped.
func (r *Runner) deleteAll(ctx context.Context, old Old) (reason string) {
	if r.known.Files.Bytes() > verifyMost {
		return fmt.Sprintf("the backups have more than %d GB. The image does not check so much, and without a check it never deletes", verifyMost>>30)
	}
	o, ended := r.verifyAll(ctx)
	switch {
	case o.failed() && ended != nil:
		return notConfirmed(ended.Error())
	case o.failed():
		return notConfirmed(o.reason())
	}
	checked := ParseVerify(o)
	if problem := checked.problem(old.Needed...); problem != "" {
		return notConfirmed(problem)
	}
	again, reason, _ := r.look(ctx)
	if reason != "" {
		return reason
	}
	if !reflect.DeepEqual(old, again) {
		return "the backups changed during the check"
	}
	for old.Full != "" {
		if problem := checked.problem(old.Needed...); problem != "" {
			return notConfirmed(problem)
		}
		if ctx.Err() != nil || !old.matches(r.Tool.Run(ctx, old.command(true)...), true) {
			return "the backup tool wants to delete something different"
		}
		o := r.Tool.Run(ctx, old.command(false)...)
		if ctx.Err() != nil {
			return "the container stops"
		}
		done := deletion{old, !o.failed()}
		next, reason, read := r.look(ctx)
		if !read {
			r.unproven = &done
			return reason
		}
		if !r.check(done) {
			return ""
		}
		if o.failed() {
			return "the deletion did not end: " + o.reason()
		}
		if reason != "" {
			return reason
		}
		old = next
	}
	return ""
}

// missing compares S3 with the plan after a deletion.
func (r *Runner) missing(old Old, gone bool) string {
	found := map[string]Backup{}
	for _, b := range r.known.Backups {
		found[b.Label] = b
	}
	for _, label := range old.Stay {
		if _, ok := found[label]; !ok {
			return "the backup " + label + " is gone"
		}
	}
	if gone && slices.ContainsFunc(old.Labels, func(label string) bool { _, ok := found[label]; return ok }) {
		return "a deleted backup is still there"
	}
	var needed []Backup
	for _, label := range old.Needed {
		needed = append(needed, found[label])
	}
	j, err := r.Store.Read()
	if err != nil {
		return ""
	}
	// Files that arrived after the look are not in the list.
	return needs(needed, r.known, j, needed[len(needed)-1].Last)
}

// verifyAll reads the complete repository. A new gap ends it, because then a
// new full backup is more important. "ended" is why the image ended the tool.
func (r *Runner) verifyAll(ctx context.Context) (o Output, ended error) {
	ctx, stop := context.WithTimeoutCause(ctx, verifyLongest, errCheckLimit)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	var gaps sync.WaitGroup
	gaps.Go(func() {
		r.each(ctx, func() {
			if r.newGap() {
				cancel(errCheckGap)
			}
		})
	})
	defer gaps.Wait()
	defer cancel(nil)
	o = r.Tool.verify(ctx, "")
	return o, context.Cause(ctx)
}
