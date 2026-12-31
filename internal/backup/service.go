package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
)

const (
	configFile   = "backup.conf"
	stoppingFile = "stopping"
	// setupFile is a part of the archive command. The tool makes a backup only if
	// this command contains the word "pgbackrest".
	setupFile = "pgbackrest-archive.json"

	// waitPause is the time between two looks when S3 does not answer.
	waitPause = 5 * time.Second
	// zoneLimit is how long the image waits for a storage zone that does not exist.
	// Bunny needed 18 seconds for a new one. A longer wait hides a wrong name. With
	// the last pause and the last look, the limit stays below 60 seconds.
	zoneLimit = 45 * time.Second
	// historyLimit is the time for the timeline history. The place answered before,
	// so the database does not wait for an outage that begins now.
	historyLimit = time.Minute
)

// Service makes the backups of the database on the volume.
type Service struct {
	// config has no passphrase until Look, if the setting has only the name of a
	// secret. This name is then in "name".
	config Config
	name   Secret
	// encryption is the result of the last look.
	encryption Encryption
	// empty tells that the last look found nothing at the own place.
	empty bool
	// histories writes the warning of the last CheckHistories. It is nil if the
	// place has the timeline history.
	histories func()
	// historyTime limits CheckHistories, because the database waits for it.
	historyTime time.Duration
	server      *server.Server
	// group can read the files with the passphrase and the key.
	group  int
	report func(message.Message, ...string)
	tool   Tool
	major  string
	// state is the folder for the journal and the spool. It is next to the
	// database, so it is on the same volume, but never in a backup.
	state string
	store Store

	// WatchSlot checks replication before the guard reports a gap.
	WatchSlot func(context.Context, Space)
	// Checkpoint asks the running database for a checkpoint. It is necessary to
	// get space back after the image gave up changes.
	Checkpoint func(context.Context) error
	// Alert receives each event of the backups. It must not block.
	Alert func(message.Event)
}

// New checks what the backups need. It returns the problems for the customer,
// and nothing if backups are off.
func New(v settings.Values, environ []string, data string) (*Service, []string) {
	if !v.BackupsOn() {
		return nil, nil
	}
	name := v.Get(settings.BackupName)
	if name == "" {
		for _, line := range environ {
			if id, ok := cutName(line, settings.AppID); ok {
				name = id
			}
		}
	}
	days, _ := strconv.Atoi(v.Get(settings.BackupDays))
	state := data + ".backup"
	c := Config{
		Endpoint: v.Get(settings.S3Endpoint), Region: Region(v.Get(settings.S3Endpoint)),
		Bucket: v.Get(settings.S3Bucket), SecretKey: Secret(v.Get(settings.S3SecretKey)),
		Passphrase: Secret(v.Get(settings.BackupPassphrase)),
		Name:       name, Days: days,
		Data: data, Spool: filepath.Join(state, "spool"),
		// Only a running database needs the real port. Prepare sets it.
		Socket: server.Sockets, Port: "5432", User: v.Get(settings.User),
	}
	var problems []string
	if c.Region == "" {
		problems = append(problems, settings.S3Endpoint+" must be an address of Bunny S3, for example `de-s3.storage.bunnycdn.com`.")
	}
	if !namePattern.MatchString(name) {
		problems = append(problems, settings.BackupName+" must have a value, because the image does not know the ID of the app.")
	}
	if len(problems) == 0 {
		if err := c.check(); err != nil {
			problems = append(problems, "The backups cannot use a setting: "+err.Error()+".")
		}
	}
	s := &Service{config: c, state: state}
	if settings.IsSecretName(string(c.Passphrase)) {
		s.name, s.config.Passphrase = c.Passphrase, ""
	}
	return s, problems
}

func cutName(line, name string) (value string, ok bool) {
	if len(line) > len(name) && line[:len(name)] == name && line[len(name)] == '=' {
		return line[len(name)+1:], true
	}
	return "", false
}

// Use connects the backups with the programs of Postgres and with the log.
func (s *Service) Use(srv *server.Server, major string, report func(message.Message, ...string)) {
	s.server, s.group, s.major, s.report = srv, srv.Group(), major, report
	s.historyTime = historyLimit
	s.tool = Tool{Config: filepath.Join(server.Folder, configFile), Command: srv.Command}
}

// Place is the folder of the backups in the storage zone.
func (s *Service) Place() string { return s.config.Root() }

// Names returns the storage zone and the backup ID. Both are no secret.
func (s *Service) Names() (zone, id string) { return s.config.Bucket, s.config.Name }

// Days is the active value of BACKUP_DAYS.
func (s *Service) Days() int { return s.config.Days }

// Look reads the backups in S3, and changes nothing there or on the volume. If
// S3 does not answer, it waits. For a zone that does not exist, it waits only
// for a short time. The identity is empty for an empty volume. With an identity,
// the result can be without the backups: see identify. It also finds the
// passphrase of the place: see open.
func (s *Service) Look(ctx context.Context, id server.Identity) (Repository, error) {
	var missing time.Time
	for waits := false; ; {
		r, err := s.lookOwn(ctx, s.want(id))
		if err = errors.Join(err, ctx.Err()); err != nil {
			return Repository{}, err
		}
		noZone := r.State == Unknown && r.Failure == FailureZone
		switch {
		case noZone && missing.IsZero():
			missing = time.Now()
			s.report(message.ZoneWaiting)
		case noZone && time.Since(missing) < zoneLimit:
		case r.State != Unknown || !r.Failure.Retry():
			return r, nil
		case !waits:
			waits = true
			s.report(message.BackupWaiting)
		}
		if err := pause(ctx); err != nil {
			return Repository{}, err
		}
	}
}

func (s *Service) want(id server.Identity) Want {
	return Want{SystemID: id.SystemID, Major: s.major, SegmentSize: id.SegmentSize}
}

func pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(waitPause):
		return nil
	}
}

// Prepare makes the volume ready for the archive, and turns the archive on for
// the next start of Postgres. Call it only for a database that is complete.
func (s *Service) Prepare(id server.Identity, interval time.Duration) error {
	s.config.Port = s.server.Port
	if err := s.config.Write(s.tool.Config, s.group); err != nil {
		return err
	}
	s.store = Store{Path: filepath.Join(s.state, "journal.json"), SystemID: id.SystemID, SegmentSize: id.SegmentSize}
	if err := prepareState(s.state, s.config.Spool, s.server.Own); err != nil {
		return err
	}
	a := archiving{Config: s.tool.Config, Stopping: filepath.Join(server.Folder, stoppingFile), WAL: s.wal(), Journal: s.store, Histories: historyNames(s.wal())}
	if err := os.Remove(a.Stopping); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	content, err := json.Marshal(a)
	if err != nil {
		return err
	}
	setup := filepath.Join(server.Folder, setupFile)
	if err := replace(setup, content, 0o640, -1, s.group); err != nil {
		return err
	}
	program, err := os.Executable()
	if err != nil {
		return err
	}
	s.server.Archive = &server.Archive{Command: program + " archive " + setup + " %p", Interval: interval}
	return nil
}

// prepareState gives the folder to Postgres, and empties the spool. The spool
// says which files are in S3. An old spool can have the same names for a
// different database, and then the tool does not upload the new files.
func prepareState(state, spool string, own func(string) error) error {
	info, err := os.Lstat(state)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.Mkdir(state, 0o700); err != nil {
			return err
		}
	case err != nil:
		return err
	case !info.IsDir():
		return errors.New("the folder for the state of the backups must be a real folder")
	}
	if err := os.RemoveAll(spool); err != nil {
		return err
	}
	if err := os.Mkdir(spool, 0o700); err != nil {
		return err
	}
	// The volume can come from an image with a different number for the user.
	return filepath.WalkDir(state, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return own(path)
	})
}

// Create makes the place in S3 ready. If the place already belongs to this
// database, nothing changes. The tool refuses a place that belongs to a
// different one.
//
// Call it after Prepare, and before Postgres runs. The tool then reads the
// identity from the volume. With a running Postgres, the archive can hold the
// lock that the tool needs.
func (s *Service) Create(ctx context.Context) error {
	for waits := false; ; {
		o := s.tool.Run(ctx, "stanza-create", "--no-online", answerTimeout)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !o.failed() {
			return nil
		}
		if !classify(string(o.Stderr)).Retry() {
			return errors.New("The backup tool could not prepare the place in S3: " + o.reason() + ".")
		}
		if !waits {
			waits = true
			s.report(message.BackupWaiting)
		}
		if err := pause(ctx); err != nil {
			return err
		}
	}
}

func (s *Service) wal() string { return filepath.Join(s.config.Data, "pg_wal") }

// Run makes backups until the context ends. Postgres must run.
func (s *Service) Run(ctx context.Context) { s.runner().Run(ctx) }

func (s *Service) runner() *Runner {
	return &Runner{
		Tool: s.tool, Store: s.store,
		Want:       s.want(server.Identity{SystemID: s.store.SystemID, SegmentSize: s.store.SegmentSize}),
		Days:       s.config.Days,
		DeleteOld:  true,
		WAL:        s.wal(),
		Space:      func() (Space, error) { return ReadSpace(s.wal(), s.store.SegmentSize) },
		WatchSlot:  s.WatchSlot,
		Checkpoint: s.Checkpoint, Report: s.report, Alert: s.Alert,
		Now: time.Now, Every: time.Second, Arrival: 2 * time.Minute,
	}
}

// Stopping limits the last uploads. Call it before Postgres stops.
func (s *Service) Stopping() {
	os.WriteFile(filepath.Join(server.Folder, stoppingFile), nil, 0o644)
}
