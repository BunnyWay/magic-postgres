package host

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/scale"
)

// The large run is the same drill with up to 10 GB of data. full.go has the rules for
// 80 GB. The data and its check come from the package scale. The apps have no address,
// so psql does the work in detached jobs, and only sums and numbers leave the
// container.
//
// It restores only the mode "latest". The source stops cleanly, so the run measures no
// loss of writes: a restore after a clean stop proves only that the restore is correct.

//go:embed watch.sh
var watchFile []byte

//go:embed copy.sh
var copyFile []byte

const (
	watchJob       = "watch"
	loadJob        = "load"
	archivedJob    = "archived"
	tailJob        = "tail"
	checkSourceJob = "check-source"
	checkCopyJob   = "check-copy"

	// maxScale and the next limits keep the run and its cost small.
	maxScale      scale.Bytes = 10e9
	maxScaleGB                = 40
	maxScaleHours             = 12
	maxScaleUSD               = 25
	// roomFactor is the size of a volume, as a multiple of the data. recover.sh wants
	// two times the backup as free space.
	roomFactor = 3
	runtime    = "magic-containers"

	// orders is how many orders the driver sends directly before the stop.
	orders = 30
)

// scaleLimits are assumptions: about 1 MB/s for the load, and 2 MB/s for each read.
var scaleLimits = map[string]time.Duration{
	watchJob: 14 * time.Hour, loadJob: 3 * time.Hour, archivedJob: time.Hour, tailJob: time.Hour,
	checkSourceJob: 100 * time.Minute, "latest": 200 * time.Minute, checkCopyJob: 100 * time.Minute,
}

var (
	seed          = regexp.MustCompile(`^[a-z0-9-]{1,32}\z`)
	appRegionCode = regexp.MustCompile(`^[A-Z]{2,3}\z`)
)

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
// wait. The rest of the chunks, 5%, comes after the backup. So the replay has work.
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
	check, err := scale.CheckScript(l)
	files := map[string][]byte{"watch.sh": watchFile, "check.sql": []byte(check)}
	if !source {
		files["copy.sh"] = copyFile
		return files, err
	}
	load, err1 := scale.LoadScript(l, 0, head, waiting)
	tail, err2 := scale.LoadScript(l, head, l.Chunks, waiting)
	files["load.sql"], files["tail.sql"] = []byte(load), []byte(tail)
	files["archived.sql"], files["order.sql"] = []byte(scale.ArchivedScript()), []byte(scale.OrderScript())
	return files, errors.Join(err, err1, err2)
}

func (c Config) scalePlan() string {
	l, head, waiting := c.split()
	cleanup := Normal.Cleanup
	if c.full() {
		cleanup = fullCleanup
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Large run:\n- data: %v in %d chunks, and %d of them come after the backup\n- volumes: 2 with %d GB\n"+
		"- change files that can wait: %d\n- time: %v hours, and then %v for the cleanup\n- loss of writes: not measured\n",
		l.Size(), l.Chunks, l.Chunks-head, c.GB, waiting, c.Scale.MaxHours, cleanup)
	b.WriteString("- limits of the jobs:")
	for _, job := range []string{loadJob, archivedJob, tailJob, checkSourceJob, "latest", checkCopyJob} {
		fmt.Fprintf(&b, " %s %v,", job, c.limit(job))
	}
	fmt.Fprintf(&b, " and the backup %v\n", c.backupLimit())
	unknown := "the speed of the volume and of S3, an output with 30 kB, a run of several hours, and if the container sees the size of its volume"
	if c.full() {
		unknown = "the free space of a volume with 100 GB, a run of 18 hours, an output in parts, and the deletion of a zone with 200 GB"
	}
	b.WriteString("- unknown: " + unknown + "\n")
	if e := c.Scale.Estimate(); e.Cost != nil {
		fmt.Fprintf(&b, "- estimated cost: at most %.2f USD (%s), never measured\n", *e.Cost, e.Basis)
	}
	return b.String()
}

// Space is what watch.sh saw on one volume. A peak between two looks is not in it.
type Space struct {
	Volume    scale.Bytes `json:"volume"`
	FirstUsed scale.Bytes `json:"first_used"`
	MostUsed  scale.Bytes `json:"most_used"`
	LeastFree scale.Bytes `json:"least_free"`
	MostWAL   scale.Bytes `json:"most_wal"`
	MostFiles int         `json:"most_waiting_files"`
	Looks     int         `json:"looks"`
	Pause     int         `json:"longest_pause_seconds"`
	Began     string      `json:"began"`
	Ended     string      `json:"ended"`
}

// ScaleSummary has the numbers of the large run. report.json has the times of all
// phases, manifest.json all sums, and journal.jsonl all orders.
type ScaleSummary struct {
	Report string   `json:"report"`
	Costs  []string `json:"costs"`
	// Data is measured by Postgres, without the orders. Backup is the size of the
	// database in the backup, so without the last chunks: they come from change files.
	Target scale.Bytes `json:"target"`
	Data   scale.Bytes `json:"data"`
	Backup scale.Bytes `json:"backup"`
	// Label ends with F for a full backup, and with I for an incremental one. An
	// incremental one has all the data too: the full one is from the empty database.
	Label string `json:"backup_label"`
	// The rooms are only for the run with 80 GB, from before the load and the copy.
	SourceRoom  *Room  `json:"source_room,omitzero"`
	CopyRoom    *Room  `json:"destination_room,omitzero"`
	Source      *Space `json:"source_volume"`
	Destination *Space `json:"destination_volume"`
	// Tail is the change files from after the backup.
	Tail    scale.Bytes  `json:"wal_after_backup"`
	Seconds ScaleSeconds `json:"seconds"`
	// Orders is about the orders directly before the clean stop.
	Confirmed int      `json:"orders_confirmed"`
	Uncertain int      `json:"orders_uncertain"`
	Missing   int      `json:"orders_missing"`
	Integrity string   `json:"integrity"`
	RPO       string   `json:"rpo"`
	RPOReason string   `json:"rpo_reason"`
	Open      []string `json:"not_proven"`
}

// ScaleSeconds are the times next to each other. Zero is not measured.
type ScaleSeconds struct {
	Load     float64 `json:"load"`
	Archive  float64 `json:"archive"`
	Backup   float64 `json:"backup"`
	Tail     float64 `json:"load_after_backup"`
	Stop     float64 `json:"source_stop"`
	Transfer float64 `json:"transfer"`
	Replay   float64 `json:"replay"`
	// Destination is from the proven stop until the empty app has the files of the
	// drill.
	Destination float64 `json:"destination_start"`
	// Ready is from the command to stop the source until the copy accepts writes.
	Ready float64 `json:"ready_after_stop"`
}

// large is the state of a large run.
type large struct {
	d        *Driver
	report   *scale.Report
	manifest scale.Manifest
	source   scale.Result
	out      ScaleSummary
	// recover is recover.sh, because it has its own rule for the free space.
	recover []byte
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
		RPOReason: "the source stopped cleanly, and no volume was lost. A measurement needs a writer outside of the source that runs until a sudden loss",
	}}, nil
}

func (l *large) hours() time.Duration {
	return time.Duration(l.report.Spec.MaxHours * float64(time.Hour))
}

func (l *large) path(name string) string { return filepath.Join(l.d.Dir, evidenceDir, name) }

// start copies the files, and starts to watch the volume.
func (l *large) start(ctx context.Context, r *Resource, source bool) error {
	if l.d.Config.full() {
		if err := l.prove(ctx, r, source); err != nil {
			return err
		}
	}
	files, err := l.d.Config.scaleFiles(source)
	if err != nil {
		return err
	}
	for name, text := range files {
		if err := l.d.put(ctx, r, name, text); err != nil {
			return err
		}
	}
	return l.d.begin(ctx, r, watchJob)
}

// scan runs a script of the package scale as a job. The lines of the log are only in
// the output of copy.sh.
func (l *large) scan(ctx context.Context, r *Resource, job string) (s scale.Scan, log string, _ error) {
	s, _, log, err := l.d.scan(ctx, r, job)
	return s, log, err
}

// scan also returns the output that ParseScan accepted.
func (d *Driver) scan(ctx context.Context, r *Resource, job string) (s scale.Scan, text, log string, _ error) {
	out, err := d.job(ctx, r, job)
	if err != nil {
		return s, "", "", err
	}
	if d.leaks(out) {
		return s, "", "", stop("a secret is in the output of the job " + job)
	}
	var rest, lines strings.Builder
	for text := range strings.Lines(out) {
		if line, ok := strings.CutPrefix(text, "log="); ok {
			lines.WriteString(line)
		} else {
			rest.WriteString(text)
		}
	}
	if s, err = scale.ParseScan(rest.String()); err != nil {
		err = fmt.Errorf("the job %s: %w", job, err)
	}
	return s, rest.String(), lines.String(), err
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
	if err == nil && seconds != nil {
		*seconds = p.Seconds()
	}
	return err
}

// load writes the first chunks, and waits for their change files.
func (l *large) load(ctx context.Context, r *Resource) error {
	if err := l.start(ctx, r, true); err != nil {
		return err
	}
	l.d.say("Load the data")
	err := l.measure(scale.PhaseLoad, &l.out.Seconds.Load, func(p *scale.Phase) (func(*scale.Report), error) {
		s, _, err := l.scan(ctx, r, loadJob)
		p.Start, p.End, p.WAL = s.Began, s.Ended, s.WAL
		return nil, err
	})
	if err != nil {
		return err
	}
	l.d.say("Wait for the change files")
	return l.measure(scale.PhaseArchive, &l.out.Seconds.Archive, func(p *scale.Phase) (func(*scale.Report), error) {
		s, _, err := l.scan(ctx, r, archivedJob)
		p.Start, p.End = s.Began, s.Ended
		return nil, err
	})
}

var backupDone = regexp.MustCompile(`(?m)^Your request +done at ([0-9TZ:-]{20}): ((?:[0-9]{8}-[0-9]{6}F_)?([0-9]{8}-[0-9]{6})[FDI])\s*$`)

// backup reads the times of the backup from the status of the image. The label has the
// start.
func (l *large) backup(status string) error {
	return l.measure(scale.PhaseBackup, &l.out.Seconds.Backup, func(p *scale.Phase) (_ func(*scale.Report), err error) {
		m := backupDone.FindStringSubmatch(status)
		if m == nil {
			return nil, platform.Plain("the status does not have the times of the backup")
		}
		l.out.Label, p.Source = m[2], "label of the backup, and status of the image"
		if p.Start, err = time.Parse("20060102-150405", m[3]); err == nil {
			p.End, err = time.Parse(time.RFC3339, m[1])
		}
		return nil, err
	})
}

// tail writes the last chunks after the backup, and checks the complete source.
func (l *large) tail(ctx context.Context, r *Resource) error {
	l.d.say("Load the rest of the data")
	s, _, err := l.scan(ctx, r, tailJob)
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
	return l.measure(scale.PhaseVerifySource, nil, func(p *scale.Phase) (func(*scale.Report), error) {
		s, _, err := l.scan(ctx, r, checkSourceJob)
		if err != nil {
			return nil, err
		}
		if l.source, err = s.Result(l.manifest, nil); err != nil {
			return nil, err
		}
		p.Start, p.End, p.Bytes = s.Began, s.Ended, l.source.Size
		return func(r *scale.Report) { r.Manifest, r.Source = l.manifest.Sum(), &l.source }, refuse(l.source.Problems)
	})
}

// refuse makes an error from the first problems.
func refuse(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems[:min(len(problems), 5)], "; "))
}

// last sends some orders, and reads the numbers of the volume. The journal is on this
// computer, so it does not depend on the source.
func (l *large) last(ctx context.Context, r *Resource) error {
	l.d.say("Send orders, and record each answer here")
	err := scale.WriteEach(ctx, l.path("journal.jsonl"), orders, func(ctx context.Context, n int64) error {
		out, err := l.d.inside(ctx, r, l.d.Time.Call, "order", orderScript(strconv.FormatInt(n, 10)))
		if err == nil && out != fmt.Sprintf("confirmed=%d\n", n) {
			err = platform.Plain("the answer for an order does not have the known form")
		}
		return err
	})
	if err != nil {
		return err
	}
	l.out.Source, err = l.space(ctx, r)
	return err
}

// space reads the numbers of watch.sh, and then ends it. A watch that ended early
// did not see the peak.
func (l *large) space(ctx context.Context, r *Resource) (*Space, error) {
	var v map[string]string
	err := l.d.steady(ctx, l.d.Time.Ready, "numbers of the volume", func() (_ bool, err error) {
		s, err := l.d.look(ctx, r, watchJob)
		if err != nil {
			return false, err
		}
		if s.state != "running" {
			return false, stop("nobody watched the volume until the end")
		}
		out, err := l.d.inside(ctx, r, l.d.Time.Call, "peak", jobScript("peak", watchJob))
		if err == nil {
			v, err = fields(out)
		}
		return err == nil, err
	})
	if err != nil {
		return nil, err
	}
	s := &Space{Began: v["began"], Ended: v["ended"]}
	for name, into := range map[string]*scale.Bytes{"volume_bytes": &s.Volume, "first_used_bytes": &s.FirstUsed, "most_used_bytes": &s.MostUsed,
		"least_free_bytes": &s.LeastFree, "most_wal_bytes": &s.MostWAL} {
		n, bad := strconv.ParseInt(v[name], 10, 64)
		*into, err = scale.Bytes(n), errors.Join(err, bad)
	}
	for name, into := range map[string]*int{"most_waiting_files": &s.MostFiles, "looks": &s.Looks, "longest_pause_seconds": &s.Pause} {
		n, bad := strconv.Atoi(v[name])
		*into, err = n, errors.Join(err, bad)
	}
	if err != nil || s.Looks < 1 || s.MostUsed <= 0 {
		return nil, platform.Plain("the numbers of the volume do not have the known form")
	}
	return s, l.d.halt(ctx, r, watchJob)
}

// check compares the restored copy with the manifest and the journal. since is the
// moment of the command to stop the source.
func (l *large) check(ctx context.Context, r *Resource, recovered string, since time.Time) error {
	v, err := evidence(recovered)
	if err != nil {
		return err
	}
	size, err := strconv.ParseInt(v["backup_bytes"], 10, 64)
	copied, err2 := strconv.Atoi(v["copy_seconds"])
	timeline, err3 := strconv.ParseInt(v["timeline"], 16, 64)
	if errors.Join(err, err2, err3) != nil {
		return platform.Plain("the evidence has no size, time, or timeline")
	}
	l.out.Backup = scale.Bytes(size)

	var s scale.Scan
	var log string
	var copy scale.Result
	err = l.measure(scale.PhaseVerifyRestored, nil, func(p *scale.Phase) (func(*scale.Report), error) {
		if s, log, err = l.scan(ctx, r, checkCopyJob); err != nil {
			return nil, err
		}
		if copy, err = s.Result(l.manifest, &l.source); err != nil {
			return nil, err
		}
		p.Start, p.End, p.Bytes = s.Began, s.Ended, copy.Size
		return func(r *scale.Report) { r.Restored = &copy }, refuse(copy.Problems)
	})
	if err != nil {
		return err
	}
	if int64(copy.Server.Timeline) != timeline {
		return platform.Plain("the check and the recovery have different timelines")
	}

	list, err := scale.PhasesFromCopy(log, time.Duration(copied)*time.Second, since)
	if err != nil {
		return err
	}
	for _, measured := range list {
		seconds := map[scale.PhaseName]*float64{scale.PhaseTransfer: &l.out.Seconds.Transfer, scale.PhaseReplay: &l.out.Seconds.Replay, scale.PhaseReady: &l.out.Seconds.Ready}[measured.Name]
		err := l.measure(measured.Name, seconds, func(p *scale.Phase) (func(*scale.Report), error) {
			*p = measured
			switch p.Name {
			case scale.PhaseTransfer:
				p.Bytes = l.out.Backup
			case scale.PhaseReady:
				p.Source = "command to stop the source, and log of Postgres. No volume was lost"
				return func(r *scale.Report) { r.Ready = &copy.Server }, nil
			}
			return nil, nil
		})
		if err != nil {
			return err
		}
	}
	if l.out.Destination, err = l.space(ctx, r); err != nil {
		return err
	}

	// Without a loss, each confirmed order must exist.
	j, err := scale.ReadJournal(l.path("journal.jsonl"))
	if err != nil {
		return err
	}
	loss := s.Orders(j, time.Time{})
	l.out.Confirmed, l.out.Uncertain, l.out.Missing = loss.Confirmed, loss.Uncertain, loss.Missing
	if err := refuse(loss.Problems); err != nil {
		return err
	}
	// The report must miss exactly the part that this run cannot measure.
	if l.out.Open = l.report.Missing(); !slices.Equal(l.out.Open, []string{scale.LossNotMeasured}) {
		return errors.Join(platform.Plain("the report is not complete"), refuse(l.out.Open))
	}
	if err := l.watched(); err != nil {
		return err
	}
	l.out.Integrity = "good"
	// watch.sh asks the file system. If it shows a different one, for example the one of
	// the host, then the free space says nothing about the volume.
	for name, s := range map[string]*Space{"source": l.out.Source, "destination": l.out.Destination} {
		if want := float64(l.d.Config.GB) * 1e9; float64(s.Volume) < 0.85*want || float64(s.Volume) > 1.15*want {
			l.out.Open = append(l.out.Open, fmt.Sprintf("the free space of the %s: the container sees %v, and the volume has %d GB", name, s.Volume, l.d.Config.GB))
		}
	}
	slices.Sort(l.out.Open)
	return nil
}
