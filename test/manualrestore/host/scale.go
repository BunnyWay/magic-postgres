package host

import (
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// The large run has up to 10 GB of data, or 80 GB, and uses only the normal ways of the
// image: its schedule makes the full backup, and it restores itself with RESTORE_APPROVAL.
// recover.sh has no part in it. The data and its check come from the package scale. The
// apps have no address, so psql does the work in detached jobs, and only sums and numbers
// leave the container.

//go:embed parts.sh
var partsFile []byte

const (
	partsName = "parts.sh"

	loadPartsJob  = "load-parts"
	tailJob       = "tail"
	checkPartsJob = "check-parts"
	archivedJob   = "archived"
	// These are only for the crash test.
	loadJob        = "load"
	checkSourceJob = "check-source"
	checkCopyJob   = "check-copy"

	// The next two are no jobs: the image works, and the driver waits.
	scheduled = "backup by the schedule"
	approved  = "restore with the approval"

	// maxScale and the next limits keep a run without full_volume and its cost small.
	maxScale      scale.Bytes = 10e9
	maxScaleGB                = 40
	maxScaleHours             = 12
	maxScaleUSD               = 25
	maxFullUSD                = 300
	// roomFactor is the size of a volume, as a multiple of the data, without full_volume.
	roomFactor = 3
	runtime    = "magic-containers"
	// fullCleanup is longer, because the deletion of 200 GB can be slow.
	fullCleanup = 2 * time.Hour

	// orders is how many orders the driver sends after the backup, and again after the
	// last upload. More orders go out at each look between the two.
	orders = 10
	// imageRestore is the only restore of this run, and imageClass is its class.
	imageRestore = "restore-approval"
	imageClass   = "image-remote-storage"

	codeCreating = "MP202"
	codeReady    = "MP201"
	codeBegins   = "MP406"
	codeRestored = "MP407"
	codeNeeded   = "MP420"
)

// scaleLimits and fullLimits only end a step that hangs. They are no target for the speed.
var (
	scaleLimits = map[string]time.Duration{
		loadPartsJob: 3 * time.Hour, tailJob: time.Hour, checkPartsJob: 2 * time.Hour, archivedJob: time.Hour,
		scheduled: 2 * time.Hour, approved: 4 * time.Hour,
	}
	fullLimits = map[string]time.Duration{
		loadPartsJob: 12 * time.Hour, tailJob: 3 * time.Hour, checkPartsJob: 6 * time.Hour, archivedJob: time.Hour,
		scheduled: 6 * time.Hour, approved: 8 * time.Hour,
	}
)

var (
	seed          = regexp.MustCompile(`^[a-z0-9-]{1,32}\z`)
	appRegionCode = regexp.MustCompile(`^[A-Z]{2,3}\z`)
	backupID      = regexp.MustCompile(`(?m)^Backup ID +(\S+)\s*$`)
	lastFull      = regexp.MustCompile(`(?m)^Last backup +([0-9]{8}-[0-9]{6}F), from ([0-9TZ:-]{20})\s*$`)
	calmFiles     = regexp.MustCompile(`(?m)^Changes +[0-9]+ files wait for S3\s*$`)
	noGaps        = regexp.MustCompile(`(?m)^Gaps +none\s*$`)
	// logWords are the only words that the driver looks for in the log of the copy.
	logWords = []string{codeCreating, codeReady, codeBegins, codeRestored, codeNeeded, AnyRefusal, ApprovalName, "setting"}
)

func (c Config) full() bool { return c.Scale != nil && c.Scale.Full }

// checkScale reports all problems at once.
func (c Config) checkScale() error {
	s := c.Scale
	problems := s.Preflight()
	add := func(bad bool, format string, args ...any) {
		if bad {
			problems = append(problems, fmt.Sprintf(format, args...))
		}
	}
	add(s.Layout().Chunks < 2, "size: the run needs two chunks, so 75 MB")
	add(!seed.MatchString(s.Seed), "seed: use small letters and numbers")
	add(s.Runtime != runtime, "runtime: only %s", runtime)
	add(!appRegionCode.MatchString(s.Region) || c.full() && s.Region != region, "region: use a code such as %s, and only %s for 80 GB", region, region)
	add(s.Image != c.Image, "image: not the one of the apps")
	add(s.SourceVolume != scale.Bytes(c.GB)*1e9 || s.RestoreVolume != s.SourceVolume, "source_volume and restore_volume: use the same number of whole GB")
	if c.full() {
		// Preflight checks the size, the volumes, and the hours.
		add(s.Budget != nil && !(s.Budget.Limit <= maxFullUSD), "budget: limit: %d USD at most", maxFullUSD)
	} else {
		add(s.Size > maxScale, "size: %v at most", maxScale)
		add(c.GB > maxScaleGB, "source_volume: %d GB at most", maxScaleGB)
		add(s.SourceVolume < roomFactor*s.Size, "source_volume: %v at least", roomFactor*s.Size)
		add(!(s.MaxHours <= maxScaleHours), "max_hours: %d at most", maxScaleHours)
		add(s.Budget != nil && !(s.Budget.Limit <= maxScaleUSD), "budget: limit: %d USD at most", maxScaleUSD)
	}
	if len(problems) > 0 {
		return platform.Plain("the specification is refused:\n- " + strings.Join(problems, "\n- "))
	}
	return nil
}

// ScaleConfig takes the image and the size of the volumes from the specification.
func ScaleConfig(profile, registry string, s scale.Spec) Config {
	return Config{Profile: profile, Registry: registry, Image: s.Image, GB: int(min(s.SourceVolume, 1e12) / 1e9), Scale: &s}
}

// split returns the chunks before the backup, and how many change files of 1 MB can
// wait. The source writes the rest of the chunks while the backup runs.
func (c Config) split() (l scale.Layout, head, waiting int) {
	l = c.Scale.Layout()
	if c.full() {
		return l, l.Chunks - scale.FullTail, scale.FullWaiting
	}
	return l, l.Chunks - max(1, l.Chunks/20), max(32, int(c.Scale.Size/5e6))
}

// scaleFiles returns all files that the package scale and this program make for one
// container. They depend only on the ledger.
func (c Config) scaleFiles(source bool) (map[string][]byte, error) {
	l, head, waiting := c.split()
	check, err := scale.CheckParts(l)
	files := map[string][]byte{partsName: partsFile, "check.sql": []byte(check)}
	if !source {
		return files, err
	}
	load, err1 := scale.LoadParts(l, head)
	tail, err2 := scale.LoadScript(l, head, l.Chunks, waiting)
	files["load.sql"], files["tail.sql"] = []byte(load), []byte(tail)
	files["archived.sql"], files["order.sql"] = []byte(scale.ArchivedScript()), []byte(scale.OrderScript())
	return files, errors.Join(err, err1, err2)
}

func (c Config) scalePlan() string {
	l, head, waiting := c.split()
	room := c.Scale.Room(l.Chunks-head, waiting)
	cleanup := c.cleanupLimit()
	var b strings.Builder
	fmt.Fprintf(&b, "Large run, only with the normal ways of the image:\n- data: %v in %d chunks, and %d of them while the backup runs\n- volumes: 2 with %d GB\n"+
		"- backup: by the schedule of the image, after the load\n- loss: the app and its volume are deleted\n- restore: by the image, with %s\n"+
		"- time: at most %v hours, and then %v hours for the cleanup, so %v hours together\n",
		l.Size(), l.Chunks, l.Chunks-head, c.GB, ApprovalName, c.Scale.MaxHours, cleanup.Hours(), c.Scale.MaxHours+cleanup.Hours())
	if e := c.Scale.Estimate(); e.Cost != nil {
		fmt.Fprintf(&b, "- estimated cost: at most %.2f USD (%s), never measured\n", *e.Cost, e.Basis)
	}
	b.WriteString("- limits against a step that hangs:")
	for _, step := range []string{loadPartsJob, scheduled, tailJob, checkPartsJob, archivedJob, approved} {
		fmt.Fprintf(&b, " %s %v,", step, c.limit(step))
	}
	fmt.Fprintf(&b, "\n- free space: %v expected on an empty volume, the source needs %v at most, and the copy %v. Below %v, the run stops\n",
		room.Free, room.Source, room.Copy, c.Scale.Floor())
	return b.String()
}

// cleanupLimit is the limit after the end of the run.
func (c Config) cleanupLimit() time.Duration {
	if c.full() {
		return fullCleanup
	}
	return Normal.Cleanup
}

// ScaleSummary has the numbers of the large run. report.json has the times of all
// phases, manifest.json all sums, and journal.jsonl all orders.
type ScaleSummary struct {
	Report string   `json:"report"`
	Costs  []string `json:"costs"`
	// Data is measured by Postgres, without the orders.
	Target scale.Bytes `json:"target"`
	Data   scale.Bytes `json:"data"`
	// Label is the full backup of the schedule, and Next the one after the restore.
	Label string `json:"backup_label"`
	Next  string `json:"next_backup_label"`
	// Needs is the most free space that one of the two sides can need.
	Needs       scale.Bytes `json:"needs"`
	Source      *Space      `json:"source_volume"`
	Destination *Space      `json:"destination_volume"`
	// Tail is the change files of the last chunks.
	Tail    scale.Bytes  `json:"wal_of_last_chunks"`
	Seconds ScaleSeconds `json:"seconds"`
	// During is how many orders were confirmed while the backup ran. Uploaded is how many
	// were confirmed before the last proven upload: none of them can be missing. Late is
	// how many of the later ones are missing.
	Confirmed int      `json:"orders_confirmed"`
	Uncertain int      `json:"orders_uncertain"`
	During    int      `json:"orders_during_backup"`
	Writes    bool     `json:"writes_during_backup"`
	Uploaded  int      `json:"orders_before_last_upload"`
	Missing   int      `json:"orders_missing"`
	Late      int      `json:"later_orders_missing"`
	Integrity string   `json:"integrity"`
	RPO       string   `json:"rpo"`
	RPOReason string   `json:"rpo_reason"`
	Open      []string `json:"not_proven"`
}

// ScaleSeconds are the times next to each other. Zero is not measured.
type ScaleSeconds struct {
	Load        float64 `json:"load"`
	Backup      float64 `json:"backup"`
	Tail        float64 `json:"load_during_backup"`
	CheckSource float64 `json:"check_source"`
	// Restore is from the approval until the first query, and Ready from the loss.
	Restore   float64 `json:"restore"`
	Ready     float64 `json:"ready_after_loss"`
	CheckCopy float64 `json:"check_copy"`
	Next      float64 `json:"next_backup"`
	// All is the complete run without the cleanup.
	All float64 `json:"all"`
}

// large is the state of a large run.
type large struct {
	d        *Driver
	report   *scale.Report
	manifest scale.Manifest
	source   scale.Result
	out      ScaleSummary
	// writing sends an order at each look.
	writing bool
	// uploaded is directly before the last proven upload, and lost before the deletion.
	uploaded, lost time.Time
	// approved is directly before the approval, so before the restore.
	approved time.Time
}

func newLarge(d *Driver) (*large, error) {
	report, err := scale.NewReport(filepath.Join(d.Dir, evidenceDir), *d.Config.Scale)
	if err != nil {
		return nil, err
	}
	for _, line := range report.Costs() {
		d.say(line)
	}
	return &large{d: d, report: report, out: ScaleSummary{Report: report.Run, Costs: report.Costs(), Target: report.Spec.Size,
		Integrity: "not-proven", RPO: "not-measured",
		RPOReason: "the platform stops the source before it deletes it. A measurement needs a writer that runs until a sudden loss",
	}}, nil
}

func (l *large) hours() time.Duration {
	return time.Duration(l.report.Spec.MaxHours * float64(time.Hour))
}

func (l *large) path(name string) string { return filepath.Join(l.d.Dir, evidenceDir, name) }

// run does the complete test after the creation of the zone.
func (l *large) run(ctx context.Context, s *Summary) error {
	d, began := l.d, time.Now()
	source, destination := d.book.Source, d.book.Destination
	d.say("Save the password of the zone in a private folder")
	key, err := d.credentials(ctx, d.book.Zone, writeDir)
	if err != nil {
		return err
	}
	password, passphrase := randomHex(24), randomHex(24)
	d.secrets = append(d.secrets, password, passphrase)

	d.say("Deploy the source, still without backups")
	if err := d.deploy(ctx, source, loadEnv(), map[string]string{"SECRET_POSTGRES_PASSWORD": password}); err != nil {
		return err
	}
	if err := l.load(ctx, source); err != nil {
		return err
	}
	if err := l.protect(ctx, source, key, passphrase); err != nil {
		return err
	}
	if err := l.write(ctx, source); err != nil {
		return err
	}
	if err := l.lose(ctx, source); err != nil {
		return err
	}
	s.Stopped = now()
	err = d.launch(ctx, destination, copyEnv(key.endpoint, d.book.Zone.Name, source.ID), map[string]string{
		"SECRET_POSTGRES_PASSWORD": password, "SECRET_BACKUP_PASSPHRASE": passphrase, "SECRET_S3_SECRET_KEY": key.secret})
	if err != nil {
		return err
	}
	if err := l.restore(ctx, destination, source.ID); err != nil {
		return fmt.Errorf("restore: %w", err)
	}
	if err := l.check(ctx, destination); err != nil {
		return fmt.Errorf("check of the copy: %w", err)
	}
	if err := l.next(ctx, destination); err != nil {
		return err
	}
	l.out.Seconds.All = time.Since(began).Seconds()
	s.Passed = append(s.Passed, imageRestore)
	return nil
}

// The looks -------------------------------------------------------------------

// beat is one look during each wait. It also sends an order, if the source must write.
func (l *large) beat(ctx context.Context, r *Resource) error {
	if _, err := l.room(ctx, r); err != nil || !l.writing {
		return err
	}
	return l.send(ctx, r, 1)
}

// send writes orders, and records each answer. The journal is on this computer, so it does
// not depend on the source. An order without an answer is uncertain, and no error.
func (l *large) send(ctx context.Context, r *Resource, count int) error {
	err := scale.WriteEach(ctx, l.path(journalName), count, func(ctx context.Context, n int64) error {
		out, err := l.d.inside(ctx, r, l.d.Time.Call, "order", orderScript(strconv.FormatInt(n, 10)))
		if err == nil && out != fmt.Sprintf("confirmed=%d\n", n) {
			err = platform.Plain("the answer for an order does not have the known form")
		}
		return err
	})
	if errors.Is(err, scale.ErrNoneConfirmed) {
		return nil
	}
	return err
}

const journalName = "journal.jsonl"

// put copies some of the files into a container.
func (l *large) put(ctx context.Context, r *Resource, names ...string) error {
	files, err := l.d.Config.scaleFiles(r == l.d.book.Source)
	if err != nil {
		return err
	}
	files[jobName] = jobFile
	for _, name := range names {
		if err := l.d.put(ctx, r, name, files[name]); err != nil {
			return err
		}
		if _, err := l.room(ctx, r); err != nil { // Each copy needs many commands.
			return err
		}
	}
	return nil
}

// scan runs a script of the package scale as a job.
func (d *Driver) scan(ctx context.Context, r *Resource, job string) (s scale.Scan, out string, err error) {
	if out, err = d.job(ctx, r, job); err != nil {
		return s, "", err
	}
	if d.leaks(out) {
		return s, "", stop("a secret is in the output of the job " + job)
	}
	if s, err = scale.ParseScan(out); err != nil {
		err = fmt.Errorf("the job %s: %w", job, err)
	}
	return s, out, err
}

// measure saves one phase. After an error, the report shows it as incomplete.
func (l *large) measure(name scale.PhaseName, seconds *float64, work func(*scale.Phase) (func(*scale.Report), error)) error {
	attempt, err := l.report.Begin(name)
	if err != nil {
		return err
	}
	p := scale.Phase{Name: name, Source: "clock of the database"}
	evidence, err := work(&p)
	if err == nil {
		err = l.report.Finish(attempt, p, evidence)
	}
	if err == nil {
		*seconds = p.Seconds()
	}
	return err
}

// verify checks all data of an app, and compares it with the manifest.
func (l *large) verify(ctx context.Context, r *Resource, name scale.PhaseName, seconds *float64, source *scale.Result, save func(*scale.Report, *scale.Result)) (s scale.Scan, result scale.Result, err error) {
	err = l.measure(name, seconds, func(p *scale.Phase) (func(*scale.Report), error) {
		if s, _, err = l.d.scan(ctx, r, checkPartsJob); err != nil {
			return nil, err
		}
		if result, err = s.Result(l.manifest, source); err != nil {
			return nil, err
		}
		p.Start, p.End, p.Bytes = s.Began, s.Ended, result.Size
		return func(r *scale.Report) { save(r, &result) }, refuse(result.Problems)
	})
	return s, result, err
}

// refuse makes an error from the first problems.
func refuse(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems[:min(len(problems), 5)], "; "))
}

// The source ------------------------------------------------------------------

// load writes the first chunks. The backups are still off, so no change file waits, and
// the first full backup of the schedule has all of this data.
func (l *large) load(ctx context.Context, r *Resource) error {
	if err := l.d.answers(ctx, r); err != nil {
		return err
	}
	if err := l.prove(ctx, r); err != nil {
		return err
	}
	if err := l.put(ctx, r, jobName, partsName, "load.sql"); err != nil {
		return err
	}
	l.d.say("Load the data")
	err := l.measure(scale.PhaseLoad, &l.out.Seconds.Load, func(p *scale.Phase) (func(*scale.Report), error) {
		s, _, err := l.d.scan(ctx, r, loadPartsJob)
		p.Start, p.End = s.Began, s.Ended
		return nil, err
	})
	if err != nil {
		return err
	}
	return l.report.Skip(0, scale.PhaseArchive, "the backups are off during the load, so no change file waits")
}

// protect gives the S3 settings to the app. The platform then starts a new container on the
// same volume. The secrets are only in a file, and never an argument.
func (l *large) protect(ctx context.Context, r *Resource, key credential, passphrase string) error {
	d := l.d
	d.say("Turn on the backups. The schedule of the image then makes the full backup")
	path := filepath.Join(d.Dir, privateDir, backupsDir)
	if err := os.Mkdir(path, 0o700); err != nil {
		return err
	}
	defer os.RemoveAll(path)
	text := fmt.Sprintf("BACKUPS=on\nBACKUP_PASSPHRASE=%s\nS3_BUCKET=%s\nS3_ENDPOINT=%s\nS3_SECRET_KEY=%s\n", passphrase, d.book.Zone.Name, key.endpoint, key.secret)
	if err := os.WriteFile(filepath.Join(path, backupsFile), []byte(text), 0o600); err != nil {
		return err
	}
	if there, err := d.mine(ctx, r); err != nil || !there {
		return cmp.Or[error](err, platform.Plain("the source does not exist now"))
	}
	// After an error, only the container tells if it has the settings.
	failed := d.change(ctx, emptyDir, pushArgs(d.Dir, d.Config.Profile, r))
	os.RemoveAll(path)
	err := d.steady(ctx, d.Time.Ready, "start with backups", func() (bool, error) {
		r.Pod = "" // The old one can still be there.
		if ok, err := d.live(ctx, r); err != nil || !ok {
			return false, err
		}
		if _, err := l.room(ctx, r); err != nil { // Soon, because the new container has no program yet.
			return false, err
		}
		out, err := d.inside(ctx, r, d.Time.Call, "status", statusScript)
		m := backupID.FindStringSubmatch(out) // Without backups, there is none.
		return m != nil && m[1] == r.ID, err
	})
	if err != nil {
		return errors.Join(err, failed)
	}
	return nil
}

// write sends orders and loads the last chunks while the backup runs, checks the source,
// and then proves the last upload.
func (l *large) write(ctx context.Context, r *Resource) error {
	// The orders come first, because a small backup is fast.
	if err := l.put(ctx, r, "order.sql"); err != nil {
		return err
	}
	l.d.say("Send orders at each look, and record each answer here")
	if err := l.send(ctx, r, 2); err != nil {
		return err
	}
	l.writing = true
	if err := l.put(ctx, r, jobName, partsName, "tail.sql", "check.sql", "archived.sql"); err != nil {
		return err
	}
	l.d.say("Load the rest of the data")
	s, _, err := l.d.scan(ctx, r, tailJob)
	if err != nil {
		return err
	}
	l.out.Tail, l.out.Seconds.Tail = s.WAL, s.Ended.Sub(s.Began).Seconds()
	if l.manifest, err = s.Manifest(l.report.Run, l.report.Spec.Layout()); err == nil {
		err = l.manifest.Check(l.report.Run, l.report.Spec)
	}
	if err == nil {
		err = scale.WriteManifest(l.path("manifest.json"), l.manifest)
	}
	if err != nil {
		return err
	}
	l.out.Data = l.manifest.Data

	l.d.say("Check all data of the source")
	_, l.source, err = l.verify(ctx, r, scale.PhaseVerifySource, &l.out.Seconds.CheckSource, nil, func(to *scale.Report, result *scale.Result) {
		to.Manifest, to.Source = l.manifest.Sum(), result
	})
	if err != nil {
		return err
	}

	l.d.say("Wait for the full backup of the schedule")
	var began, ended time.Time
	err = l.measure(scale.PhaseBackup, &l.out.Seconds.Backup, func(p *scale.Phase) (_ func(*scale.Report), err error) {
		l.out.Label, began, ended, err = l.fullBackup(ctx, r, "")
		p.Start, p.End, p.Source = began, whole(began, ended), "label of the backup, and status of the image"
		return nil, err
	})
	if err != nil {
		return err
	}

	l.d.say("Send orders after the backup, and prove the last upload")
	if err := l.send(ctx, r, orders); err != nil {
		return err
	}
	l.uploaded = time.Now().UTC()
	if _, _, err := l.d.scan(ctx, r, archivedJob); err != nil {
		return err
	}
	// Perhaps these orders do not arrive in S3.
	if err := l.send(ctx, r, orders); err != nil {
		return err
	}
	l.writing = false
	if _, err := l.room(ctx, r); err != nil {
		return err
	}

	j, err := scale.ReadJournal(l.path(journalName))
	if err != nil {
		return err
	}
	for _, o := range j.Orders {
		if o.Confirmed.IsZero() {
			continue
		}
		if o.Confirmed.After(began) && o.Confirmed.Before(ended) {
			l.out.During++
		}
		if o.Confirmed.After(ended) && o.Confirmed.Before(l.uploaded) {
			l.out.Uploaded++
		}
	}
	l.out.Writes = l.out.During > 0
	if l.out.Uploaded == 0 {
		return platform.Plain("the source confirmed no order between the backup and the last upload")
	}
	return nil
}

// whole is the end for a length. Both times have whole seconds, and zero is not measured.
func whole(began, ended time.Time) time.Time {
	if ended.Equal(began) {
		return began.Add(time.Second)
	}
	return ended
}

// fullBackup waits for a good full backup that is newer than the old one, without a gap.
// The label has its start. A failed try is no error, because the image tries again.
func (l *large) fullBackup(ctx context.Context, r *Resource, old string) (label string, began, ended time.Time, _ error) {
	err := l.d.steady(ctx, l.d.Config.limit(scheduled), "full backup", func() (bool, error) {
		if err := l.beat(ctx, r); err != nil {
			return false, err
		}
		out, err := l.d.inside(ctx, r, l.d.Time.Call, "status", statusScript)
		m := lastFull.FindStringSubmatch(out)
		if err != nil || m == nil || m[1] <= old || !calmFiles.MatchString(out) || !noGaps.MatchString(out) {
			return false, err
		}
		label = m[1]
		began, err = time.Parse("20060102-150405F", label)
		if err == nil {
			ended, err = time.Parse(time.RFC3339, m[2])
		}
		return err == nil, err
	})
	return label, began, ended, err
}

// lose deletes the app and its volume, and proves it.
func (l *large) lose(ctx context.Context, r *Resource) error {
	l.d.say("Lose the volume: delete the source, and prove it")
	l.lost = time.Now().UTC()
	if err := scale.MarkLost(l.path(journalName), l.lost); err != nil {
		return err
	}
	return l.d.remove(ctx, r)
}

// The restore -----------------------------------------------------------------

// search returns how many entries in the log of the app have each code.
func (d *Driver) search(ctx context.Context, r *Resource, word string) (map[string]int, error) {
	reply, err := d.logs(ctx, r, word)
	if err != nil {
		return nil, err
	}
	return LogCodes(reply, word)
}

func (d *Driver) logs(ctx context.Context, r *Resource, word string) ([]byte, error) {
	args := logArgs(d.Config.Profile, r, word)
	reply, err := d.call(ctx, emptyDir, d.Time.Call, args, strings.Join(args, " "))
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("log: the CLI ended with the code %d", reply.Code))
	}
	return reply.Out, err
}

// refusedBy is a final error if the image refused for a reason that is not the approval.
func (l *large) refusedBy(ctx context.Context, r *Resource) error {
	found, err := l.d.search(ctx, r, AnyRefusal)
	if err != nil {
		return err
	}
	delete(found, codeNeeded)
	for code := range found {
		return stop("the image refused the restore with " + code)
	}
	return nil
}

// restore waits for the refusal, gives the approval of the log, and waits for the first
// query. place is the backup name of the source.
func (l *large) restore(ctx context.Context, r *Resource, place string) error {
	d := l.d
	d.say("The empty volume must refuse, and show the approval")
	value := ""
	err := d.steady(ctx, d.Time.Ready, "approval in the log", func() (bool, error) {
		for _, code := range []string{codeCreating, codeReady, codeBegins} {
			if found, err := d.search(ctx, r, code); err != nil {
				return false, err
			} else if found[code] > 0 {
				return false, stop("the image did not wait for the approval: " + code)
			}
		}
		if err := l.refusedBy(ctx, r); err != nil {
			return false, err
		}
		if found, err := d.search(ctx, r, codeNeeded); err != nil || found[codeNeeded] == 0 {
			return false, err
		}
		for _, word := range []string{ApprovalName, "setting"} { // A search can split the name.
			answer, err := d.logs(ctx, r, word)
			if err == nil {
				value, err = LogApproval(answer, r.ID, place)
			}
			if errors.Is(err, ErrOtherApproval) {
				return false, fatal{err}
			}
			if err != nil || value != "" {
				return err == nil, err
			}
		}
		return false, nil
	})
	if err != nil {
		return err
	}

	d.say("Give the approval. The image restores")
	if there, err := d.mine(ctx, r); err != nil || !there {
		return cmp.Or[error](err, platform.Plain("the new app does not exist now"))
	}
	l.approved = time.Now().UTC()
	failed := d.change(ctx, emptyDir, approveArgs(d.Config.Profile, r, value))
	if failed != nil {
		d.say("No good answer. The log decides")
	}
	look := func() (bool, error) {
		r.Pod = "" // The approval makes a new one.
		if ok, err := d.live(ctx, r); err != nil || !ok {
			return false, err
		}
		return true, l.beat(ctx, r)
	}
	err = d.steady(ctx, d.Time.Ready, "start of the restore", func() (bool, error) {
		// The first look comes as soon as the new container has a console.
		if _, err := look(); err != nil {
			if _, final := errors.AsType[fatal](err); final {
				return false, err
			}
		}
		if err := l.refusedBy(ctx, r); err != nil {
			return false, err
		}
		found, err := d.search(ctx, r, codeBegins)
		return found[codeBegins] > 0, err
	})
	if err != nil {
		return errors.Join(err, failed)
	}
	var first time.Time
	err = d.until(ctx, d.Config.limit(approved), "first query", func() (bool, error) {
		if err := l.refusedBy(ctx, r); err != nil {
			return false, err
		}
		if ok, err := look(); err != nil || !ok {
			return false, err
		}
		out, err := d.inside(ctx, r, d.Time.Call, "first query", firstScript)
		first = time.Now().UTC()
		return out == "42\n", err
	})
	if err != nil {
		return err
	}
	l.out.Seconds.Restore = first.Sub(l.approved).Seconds()
	err = l.measure(scale.PhaseReady, &l.out.Seconds.Ready, func(p *scale.Phase) (func(*scale.Report), error) {
		p.Start, p.End, p.Source = l.lost, first, "clock of the driver, from the command to delete the source to the first query"
		return nil, nil
	})
	if err != nil {
		return err
	}
	for _, name := range []scale.PhaseName{scale.PhaseTransfer, scale.PhaseReplay} {
		if err := l.report.Skip(0, name, "the image restores by itself, and the driver sees only its start and its end"); err != nil {
			return err
		}
	}
	return d.steady(ctx, d.Time.Ready, "end of one restore in the log", func() (bool, error) {
		found, err := d.search(ctx, r, codeRestored)
		if found[codeRestored] > 1 {
			return false, stop("the image restored the database two times")
		}
		return found[codeRestored] == 1, err
	})
}

// check compares the restored database with the manifest and the journal.
func (l *large) check(ctx context.Context, r *Resource) error {
	if err := l.put(ctx, r, jobName, partsName, "check.sql"); err != nil {
		return err
	}
	l.d.say("Check all data of the restored database")
	s, _, err := l.verify(ctx, r, scale.PhaseVerifyRestored, &l.out.Seconds.CheckCopy, &l.source, func(to *scale.Report, result *scale.Result) {
		to.Restored, to.Ready = result, &result.Server
	})
	if err != nil {
		return err
	}
	j, err := scale.ReadJournal(l.path(journalName))
	if err != nil {
		return err
	}
	loss := s.Orders(j, time.Time{})
	missing := s.Lacks(j, l.uploaded)
	l.out.Confirmed, l.out.Uncertain, l.out.Missing, l.out.Late = loss.Confirmed, loss.Uncertain, len(missing), loss.Missing-len(missing)
	if len(missing) > 0 {
		loss.Problems = append(loss.Problems, fmt.Sprintf("%d orders are missing, for example order %d, but they were confirmed before the last upload", len(missing), missing[0]))
	}
	return refuse(loss.Problems)
}

// next waits for the full backup that the image makes after the restore. A backup reads all
// pages, and the image does not accept one with a wrong page checksum.
func (l *large) next(ctx context.Context, r *Resource) error {
	l.d.say("Wait for the next full backup")
	label, began, ended, err := l.fullBackup(ctx, r, l.out.Label)
	if err != nil {
		return fmt.Errorf("after the restore: %w", err)
	}
	l.out.Next, l.out.Seconds.Next = label, whole(began, ended).Sub(began).Seconds()

	// The report must miss exactly the part that this run cannot measure.
	if l.out.Open = l.report.Missing(); !slices.Equal(l.out.Open, []string{scale.LossNotMeasured}) {
		return errors.Join(platform.Plain("the report is not complete"), refuse(l.out.Open))
	}
	l.out.Integrity = "good"
	if !l.out.Writes {
		l.out.Open = append(l.out.Open, "writes during the backup: no order was confirmed while it ran")
	}
	slices.Sort(l.out.Open)
	return nil
}
