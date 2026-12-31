// Package supervisor starts and stops the parts of the image in order.
package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/replica"
	"github.com/BunnyWay/magic-postgres/internal/restore"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/start"
	"github.com/BunnyWay/magic-postgres/internal/tuning"
)

const (
	// root is where the customer attaches the volume.
	root = "/var/lib/postgresql"
	// scripts is where the official image looks for the first SQL files.
	scripts = "/docker-entrypoint-initdb.d"
)

type supervisor struct {
	log io.Writer
	// saying keeps the lines of one message together.
	saying sync.Mutex
	values settings.Values
	server *server.Server
	// backup is empty if backups are off.
	backup *backup.Service
	// admin is the administrator that the sort order check finds if POSTGRES_USER is not one.
	admin string
	// app is the ID of the app from the platform, or empty.
	app string
	// data is the database folder. A replica has it inside its own folder.
	data string
	// replica tells that REPLICA_OF names a primary.
	replica bool
	// follower is only for a replica.
	follower *replicaWatch
	// volume is where the customer attached the volume, or empty.
	volume string
	// unused names the volumes that the database does not use.
	unused []string
	// version is the version of Postgres, for example "19.0".
	version string
	outside outside
	// operations are the commands in the console, and the webhook.
	operations desk
}

// problem is an error that has a message for the customer.
type problem struct {
	message message.Message
	details []string
}

func (p *problem) Error() string { return p.message.What }

// errStoppedAlone means that Postgres ended, but not cleanly.
var errStoppedAlone = &problem{message: message.StoppedAlone}

var errStandbyLost = &problem{message: message.ReplicaStopped}

func because(m message.Message, err error) error {
	return &problem{m, strings.Split(strings.TrimSpace(err.Error()), "\n")}
}

func (s *supervisor) say(m message.Message, details ...string) {
	s.write(m.Text(details...))
	s.notice(m)
}

// alert gives an event to the log and to the webhook.
func (s *supervisor) alert(e message.Event) {
	s.write(e.Line())
	s.operations.send(e)
}

func (s *supervisor) write(lines string) {
	s.saying.Lock()
	defer s.saying.Unlock()
	io.WriteString(s.log, lines)
}

// Run is the life of the container. It returns the exit code.
func Run(ctx context.Context, environ, args []string, log io.Writer) int {
	s := &supervisor{log: log}
	defer s.operate(ctx, environ)()
	err := s.run(ctx, environ, args)
	var p *problem
	switch {
	case err == nil:
		return 0
	case ctx.Err() != nil && errors.Is(err, errRestoreStopped):
		s.say(message.RestoreStopped)
		return 0
	case ctx.Err() != nil && errors.Is(err, errCopyStopped):
		s.say(message.ReplicaCopyStopped)
		return 0
	case ctx.Err() != nil && !errors.Is(err, errStoppedAlone) && !errors.Is(err, errStandbyLost):
		// Somebody stopped the container during the start.
		s.say(message.Stopped)
		return 0
	case errors.As(err, &p):
		s.say(p.message, p.details...)
	default:
		s.say(message.StartFailed, err.Error())
	}
	return 1
}

func (s *supervisor) run(ctx context.Context, environ, args []string) error {
	if err := s.settings(environ, args); err != nil {
		return err
	}
	if os.Getuid() != 0 {
		return &problem{message: message.NotRoot}
	}
	var err error
	if s.server, err = server.New(settings.Strip(environ), args); err != nil {
		return err
	}
	s.server.Extra = s.values.Get(settings.PostgresConfig)
	s.server.Database = s.values.Get(settings.Database)
	s.server.Backups = s.backup != nil
	s.listen(controlFolder)
	if err := s.prepare(ctx); err != nil {
		return err
	}
	s.secure(environ)
	return s.serve(ctx)
}

// settings reads all settings, and reports every error at one time.
func (s *supervisor) settings(environ, args []string) error {
	values, problems, warnings := settings.Load(environ)
	s.values, s.app, s.replica = values, settings.App(environ), values.IsSet(settings.ReplicaOf)
	for _, line := range environ {
		if folder, ok := strings.CutPrefix(line, "PGDATA="); ok {
			s.data = folder
		}
	}
	if s.data != filepath.Clean(s.data) || !strings.HasPrefix(s.data, root+"/") {
		problems = append(problems, "PGDATA must be a folder inside "+root+".")
	} else if start.Reserved(s.data) {
		problems = append(problems, "PGDATA must not have a folder that ends with `.creating`, because the image deletes such folders.")
	} else if restore.Reserved(s.data) {
		problems = append(problems, "PGDATA must not have a folder that ends with `.restoring`, because only a restore uses such folders.")
	} else if s.replica && replica.Reserved(s.data) {
		problems = append(problems, "PGDATA must not end with `.replica`, because the image adds this to the folder of a replica.")
	}
	// Give some problems their own message. Keep all other problems.
	var refusal message.Message
	for _, p := range []struct {
		text string
		m    message.Message
	}{
		{settings.PasswordIsName, message.PasswordIsName},
		{settings.ReplicaPasswordIsName, message.ReplicaPasswordIsName},
		{settings.ReplicaPasswordShort, message.ReplicaPasswordShort},
	} {
		if i := slices.Index(problems, p.text); i >= 0 {
			problems = slices.Delete(problems, i, i+1)
			refusal = p.m
			break
		}
	}
	for _, p := range replicaSettings {
		if i := slices.Index(problems, p.text); i >= 0 && refusal.Code == "" {
			refusal = p.m
			if !p.explain {
				problems = slices.Delete(problems, i, i+1)
			}
		}
	}
	if len(problems) == 0 {
		s.backup, problems = backup.New(values, environ, s.data)
	}
	if refusal.Code != "" {
		return &problem{refusal, problems}
	}
	if len(problems) > 0 {
		return &problem{message.SettingsWrong, problems}
	}
	if len(warnings) > 0 {
		s.say(message.SettingUnknown, warnings...)
	}
	if s.replica {
		var unused []string
		for _, name := range settings.FromPrimary {
			if values.IsSet(name) {
				unused = append(unused, name)
			}
		}
		if len(unused) > 0 {
			s.say(message.ReplicaIgnored, unused...)
		}
	}
	ignored := append(settings.Ignored(environ), server.Ignored(args)...)
	if files, _ := os.ReadDir(scripts); len(files) > 0 {
		ignored = append(ignored, "The files in "+scripts)
	}
	if len(ignored) > 0 {
		s.say(message.OfficialIgnored, ignored...)
	}
	return nil
}

// home is PGDATA. The database of a replica is in a different folder.
func (s *supervisor) home() string {
	if s.replica {
		return replica.Home(s.data)
	}
	return s.data
}

// prepare follows the start decision. After it, the volume has a database.
func (s *supervisor) prepare(ctx context.Context) error {
	var err error
	if s.version, err = s.server.Version(ctx); err != nil {
		return err
	}
	major, _, _ := strings.Cut(s.version, ".")
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return because(message.VolumeUnreadable, err)
	}
	return s.decide(ctx, major, string(mounts), root, start.Size)
}

// decide has the start decision for a list of mounts, and does what it says.
func (s *supervisor) decide(ctx context.Context, major, mounts, root string, size func(string) (int64, error)) error {
	wrong, err := s.attach(mounts, root, size)
	if err != nil {
		return err
	}
	if s.replica {
		if detail, err := start.Obstacle(root, s.data); err != nil {
			return because(message.VolumeUnreadable, err)
		} else if detail != "" {
			return &problem{message.ReplicaLink, []string{detail}}
		}
	}
	volume, detail, err := start.Inspect(root, s.data, major)
	if err != nil {
		return because(message.VolumeUnreadable, err)
	}
	if volume == start.CopyStopped {
		// The image deletes this folder, and never the files of a second volume in it.
		for _, mount := range start.Inside(mounts, replica.Folder(s.data)) {
			if !slices.Contains(wrong, mount) {
				wrong = append(wrong, mount)
			}
		}
	}
	var details []string
	switch {
	case volume == start.OtherVersion:
		details = []string{"The database is from Postgres " + detail + ". This image has Postgres " + major + "."}
	case detail != "":
		details = []string{detail}
	case (volume == start.Empty || volume == start.Restoring || volume == start.CopyStopped) && len(wrong) > 0:
		volume = start.WrongMount
		for _, mount := range wrong {
			details = append(details, "The volume is at "+mount+".")
		}
	case volume == start.HasReplica, !s.replica && volume == start.CopyStopped, s.replica && (volume == start.HasData || volume == start.Restoring):
		details = []string{s.mismatch(volume)}
	}

	facts := start.Facts{
		Volume:       volume,
		Backup:       backup.Unseen(s.values),
		BackupsOn:    s.backup != nil,
		AutoRestore:  s.values.Get(settings.AutoRestore) == "on",
		RestoreAsked: s.values.IsSet(settings.RestoreFrom) || s.values.IsSet(settings.RestoreTo),
		Approved:     s.values.IsSet(settings.RestoreApproval),
		SortOrder:    s.values.Get(settings.SortOrder),
		Replica:      s.replica,
	}
	if s.backup != nil && (volume == start.Empty || volume == start.HasData || volume == start.Restoring) {
		var reason string
		if facts.Backup, reason, err = s.look(ctx, volume, major); err != nil {
			return err
		}
		details = append(details, reason)
	}
	action, reason := start.Decide(facts)
	if action != start.Refuse && !s.replica && s.values.IsSet(settings.ReplicaPassword) {
		folder := s.volume
		if folder == "" {
			folder = root
		}
		if action == start.Start {
			folder = filepath.Join(s.data, "pg_wal")
		}
		total, err := size(folder)
		if err != nil {
			return because(message.VolumeUnreadable, err)
		}
		s.server.SlotLimitMB = backup.Space{Total: total}.SlotLimitMB()
		if s.server.SlotLimitMB <= 0 {
			return because(message.VolumeUnreadable, errors.New("the volume has no space for a replication slot"))
		}
	}
	switch action {
	case start.Refuse:
		switch reason {
		case message.AutoRestoreOff, message.ApprovalNeeded:
			e, r, _, err := s.asked(major)
			if err != nil {
				return because(message.BackupUnreadable, err)
			}
			return s.unapproved(ctx, e, r, reason, details)
		}
		return &problem{reason, details}
	case start.Start:
		if err := s.server.Check(ctx, s.data); err != nil {
			return because(message.ConfigurationWrong, err)
		}
		if err := s.settle(ctx, major); err != nil {
			return err
		}
		if err := s.server.Adopt(s.data); err != nil {
			return because(message.StartFailed, err)
		}
	case start.Create:
		if err := s.fresh(ctx, major); err != nil {
			return err
		}
		if err := s.server.Check(ctx, ""); err != nil {
			return because(message.ConfigurationWrong, err)
		}
		if err := s.create(ctx); err != nil {
			return because(message.CreateFailed, err)
		}
	case start.Seed, start.Follow:
		if err := s.follow(ctx, major, action == start.Seed, volume == start.CopyStopped); err != nil {
			return err
		}
	default:
		if err := s.restore(ctx, major); err != nil {
			return err
		}
	}
	// A new database is from this system, so it needs no proof.
	if action != start.Create {
		if err := s.order(ctx); err != nil {
			return s.explain(ctx, err)
		}
	}
	if s.backup != nil {
		if err := s.archive(ctx); err != nil {
			return because(message.BackupsImpossible, err)
		}
	}
	s.warnNoVolume()
	return nil
}

// look reads the backups in S3, before anything changes. The reason is a detail
// for a refusal.
func (s *supervisor) look(ctx context.Context, volume start.Volume, major string) (b start.Backup, reason string, err error) {
	s.backup.Use(s.server, major, s.say)
	var id server.Identity
	if volume == start.HasData {
		if id, err = s.server.Identity(ctx, s.data); err != nil {
			return b, "", because(message.VolumeUnreadable, err)
		}
	}
	found, err := s.backup.Look(ctx, id)
	if err != nil {
		return b, "", err
	}
	reason = "The place is " + s.backup.Place() + "."
	if found.State == backup.Unknown {
		reason = "The reason: " + found.Failure.String() + "."
		if found.Failure == backup.FailurePassphrase && s.backup.PassphraseIsName() {
			reason += " " + missingSecret(s.values.Get(settings.BackupPassphrase))
		}
	}
	return found.Answer(id.SystemID), reason, nil
}

// archive turns the archive on for a database that is complete. A creation has
// no archive, because the first full backup contains everything.
func (s *supervisor) archive(ctx context.Context) error {
	id, err := s.server.Identity(ctx, s.data)
	if err != nil {
		return err
	}
	interval, err := time.ParseDuration(s.values.Get(settings.BackupInterval))
	if err != nil {
		return err
	}
	if err := s.backup.Prepare(id, interval); err != nil {
		return err
	}
	if err := s.backup.Create(ctx); err != nil {
		return err
	}
	return s.backup.CheckHistories(ctx)
}

func (s *supervisor) create(ctx context.Context) error {
	if s.backup != nil {
		s.others(ctx)
	}
	s.say(message.Creating)
	n := start.New{
		User:     s.values.Get(settings.User),
		Password: s.values.Get(settings.Password),
		Database: s.values.Get(settings.Database),
		Options:  limits(s.volume, s.server.Extra, s.server.Args),
	}
	generated := n.Password == ""
	if generated {
		n.Password = access.GeneratePassword()
		s.operations.hide(n.Password)
	}
	return start.CreateDatabase(ctx, s.server, s.data, n, func() {
		if generated {
			s.say(message.PasswordGenerated, access.ConnectionText(n.User, n.Password, s.server.Port, n.Database, s.values.Outside()))
		}
	})
}

// limits returns the options of initdb for the change files. Without a volume,
// or if the administrator can have other limits, initdb uses its own.
// They also stay for a disk that is larger than each volume of the platform.
func limits(volume, config string, args []string) []string {
	names, err := tuning.Assigned(config)
	if volume == "" || err != nil {
		return nil
	}
	size, err := start.Size(volume)
	if err != nil || size > start.Largest {
		return nil
	}
	return tuning.InitArgs(tuning.Fresh(size, server.ChangeFile, append(names, tuning.AssignedArgs(args)...)))
}

// serve runs the database until the container must stop.
func (s *supervisor) serve(ctx context.Context) error {
	r, err := s.launch(ctx)
	if err != nil {
		return s.explain(ctx, err)
	}
	stopBackups := s.startBackups(r)
	stopWatch := s.watch(r)
	if s.follower != nil {
		stopCertificates, stopFollower := stopWatch, s.follower.start(r)
		stopWatch = func() { stopFollower(); stopCertificates() }
	}
	stopping := false
	select {
	case <-ctx.Done():
		stopping = true
	case <-r.Done():
	}
	stopBackups()
	stopWatch()
	clean := stopping && r.Stop()
	if r.StandbyLost() {
		return errStandbyLost
	}
	if !clean {
		return errStoppedAlone
	}
	s.say(message.Stopped)
	return nil
}

// startBackups watches the volume and the replication slot, also without backups.
// The answer stops the watch and waits for each backup to end.
func (s *supervisor) startBackups(r *server.Running) (stop func()) {
	var slot func(context.Context, backup.Space)
	if s.server.SlotLimitMB > 0 {
		watch := &primaryWatch{supervisor: s, running: r}
		slot = watch.check
	}
	work, stopping := func(ctx context.Context) { backup.WatchSpace(ctx, s.data, s.say, s.alert, slot) }, func() {}
	if s.backup != nil {
		s.backup.WatchSlot = slot
		s.backup.Checkpoint = func(ctx context.Context) error { return r.Checkpoint(ctx, s.values.Get(settings.User)) }
		s.backup.Alert = s.alert
		work, stopping = func(ctx context.Context) { s.backup.RunWith(ctx, &s.operations.backups) }, s.backup.Stopping
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		work(ctx)
	}()
	return func() {
		stopping()
		cancel()
		<-done
	}
}

// errAgain means that Postgres must start again, without pg_cron.
var errAgain = errors.New("pg_cron has no database")

// launch starts Postgres, and opens it for connections.
//
// pg_cron reports an error each second if its database does not exist. Only a
// running Postgres knows its databases, so this case needs a second start.
func (s *supervisor) launch(ctx context.Context) (*server.Running, error) {
	for {
		var log io.Writer = os.Stderr
		if s.replica {
			log = io.MultiWriter(log, &receiverLog{supervisor: s})
		}
		r, err := s.server.Start(s.data, log)
		if err != nil {
			return nil, because(message.StartFailed, err)
		}
		open := s.open
		if s.replica {
			open = s.openReplica
		}
		if err = open(ctx, r); err == nil {
			return r, nil
		}
		clean := r.Stop()
		switch {
		case r.StandbyLost():
			return nil, errStandbyLost
		case ctx.Err() != nil:
			// A stop can arrive before Postgres is able to stop cleanly. This is
			// not an error, because nobody could connect and write yet.
			return nil, ctx.Err()
		case !clean:
			return nil, errors.Join(errStoppedAlone, err)
		case !errors.Is(err, errAgain):
			return nil, err
		}
	}
}

// open does all work that must be complete before the first connection.
func (s *supervisor) open(ctx context.Context, r *server.Running) error {
	user, password := s.values.Get(settings.User), s.values.Get(settings.Password)
	var found server.Databases
	c, err := r.Connect(ctx, user)
	if server.CannotLogIn(err) {
		if password != "" {
			return &problem{message.PasswordNotSet, []string{"The user is " + user + "."}}
		}
	} else if err != nil {
		return because(message.StartFailed, err)
	} else {
		defer c.Close(ctx)
		if found, err = s.server.Look(ctx, c); err != nil {
			return because(message.StartFailed, err)
		}
	}
	if !found.Jobs && s.server.DropJobs() {
		return errAgain
	}
	backups := "Backups: off"
	if s.backup != nil {
		backups = fmt.Sprintf("Backups: on. The place in S3 is %s. BACKUP_DAYS is %d.", s.backup.Place(), s.backup.Days())
	}
	if err := s.prove(ctx, r); err != nil {
		return because(message.StartFailed, err)
	}
	summary := []string{"Postgres " + s.version, backups, s.tls()}
	if c != nil {
		size, err := server.ChangeFileSize(ctx, c)
		if err != nil {
			return because(message.StartFailed, err)
		}
		if size != "1MB" {
			s.say(message.LargeChangeFiles, "Each file has "+size+".")
		}
		extensions, err := server.Extensions(ctx, c)
		if err != nil {
			return because(message.StartFailed, err)
		}
		s.operations.extensions(extensions)
		summary = append(summary, "Extensions: "+extensions+", and the standard Postgres set.")
	}
	if password != "" {
		if err := access.SetPassword(ctx, c, user, password); err != nil {
			return because(message.StartFailed, err)
		}
	}
	if s.backup != nil && c == nil {
		return &problem{message.BackupsImpossible, []string{"The user " + user + " cannot log in. The backups need this user."}}
	}
	if err := s.primary(ctx, r, c); err != nil {
		return because(message.StartFailed, err)
	}
	if err := s.server.Open(ctx, r, c, s.rules()); err != nil {
		return because(message.StartFailed, err)
	}
	s.warnBackups()
	connection := s.connection(c != nil, found)
	s.say(message.Ready, append(summary, connection)...)
	s.sayOutside()
	return nil
}

// sayOutside tells how clients outside the app can connect.
func (s *supervisor) sayOutside() {
	if s.outside.open {
		s.say(message.OutsideOpen, append(s.permitted(), s.outside.instructions()...)...)
	}
}

// connection returns the line with the connection text. If a connection with it
// cannot work, it gives a warning, and the line has no text.
func (s *supervisor) connection(user bool, found server.Databases) string {
	name, database := s.values.Get(settings.User), s.values.Get(settings.Database)
	switch {
	case !user:
		s.say(message.UserMissing, "The user is "+name+".")
	case !found.Selected:
		s.say(message.DatabaseMissing, "The database is "+database+".")
	}
	if !found.Jobs {
		detail := "The user is " + name + ", and the database is " + database + "."
		if user && found.Selected {
			detail = "Your configuration names a different database in cron.database_name."
		}
		s.say(message.JobsOff, detail)
	}
	if !user || !found.Selected {
		return "Connection text: none, because the user or the database in the settings does not work."
	}
	return access.ConnectionText(name, "PASSWORD", s.server.Port, database, s.server.TLS.File != "")
}
