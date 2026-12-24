// Package supervisor starts and stops the parts of the image in order.
package supervisor

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/access"
	"github.com/BunnyWay/magic-postgres/internal/backup"
	"github.com/BunnyWay/magic-postgres/internal/message"
	"github.com/BunnyWay/magic-postgres/internal/server"
	"github.com/BunnyWay/magic-postgres/internal/settings"
	"github.com/BunnyWay/magic-postgres/internal/start"
)

const (
	// root is where the customer attaches the volume.
	root = "/var/lib/postgresql"
	// scripts is where the official image looks for the first SQL files.
	scripts = "/docker-entrypoint-initdb.d"
)

type supervisor struct {
	log    io.Writer
	values settings.Values
	server *server.Server
	// data is the database folder.
	data string
	// version is the version of Postgres, for example "19.0".
	version string
}

// problem is an error that has a message for the customer.
type problem struct {
	message message.Message
	details []string
}

func (p *problem) Error() string { return p.message.What }

// errStoppedAlone means that Postgres ended, but not cleanly.
var errStoppedAlone = &problem{message: message.StoppedAlone}

func because(m message.Message, err error) error {
	return &problem{m, strings.Split(strings.TrimSpace(err.Error()), "\n")}
}

func (s *supervisor) say(m message.Message, details ...string) {
	io.WriteString(s.log, m.Text(details...))
}

// Run is the life of the container. It returns the exit code.
func Run(ctx context.Context, environ, args []string, log io.Writer) int {
	s := &supervisor{log: log}
	err := s.run(ctx, environ, args)
	var p *problem
	switch {
	case err == nil:
		return 0
	case ctx.Err() != nil && !errors.Is(err, errStoppedAlone):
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
	if err := s.prepare(ctx); err != nil {
		return err
	}
	return s.serve(ctx)
}

// settings reads all settings, and reports every error at one time.
func (s *supervisor) settings(environ, args []string) error {
	values, problems, warnings := settings.Load(environ)
	s.values = values
	for _, line := range environ {
		if folder, ok := strings.CutPrefix(line, "PGDATA="); ok {
			s.data = folder
		}
	}
	if s.data != filepath.Clean(s.data) || !strings.HasPrefix(s.data, root+"/") {
		problems = append(problems, "PGDATA must be a folder inside "+root+".")
	} else if start.Reserved(s.data) {
		problems = append(problems, "PGDATA must not have a folder that ends with `.creating`, because the image deletes such folders.")
	}
	if len(problems) > 0 {
		return &problem{message.SettingsWrong, problems}
	}
	if len(warnings) > 0 {
		s.say(message.SettingUnknown, warnings...)
	}
	if names := values.NotReady(); len(names) > 0 {
		s.say(message.SettingsNotReady, names...)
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
	folder, wrong := start.Mounts(string(mounts), root, s.data)
	if folder != "" {
		if err := start.Lock(folder); errors.Is(err, start.ErrInUse) {
			return &problem{message: message.VolumeInUse}
		} else if err != nil {
			return because(message.VolumeUnreadable, err)
		}
	}
	volume, detail, err := start.Inspect(root, s.data, major)
	if err != nil {
		return because(message.VolumeUnreadable, err)
	}
	var details []string
	switch {
	case volume == start.OtherVersion:
		details = []string{"The database is from Postgres " + detail + ". This image has Postgres " + major + "."}
	case detail != "":
		details = []string{detail}
	case volume == start.Empty && wrong != "":
		volume, details = start.WrongMount, []string{"The volume is at " + wrong + "."}
	}

	action, reason := start.Decide(start.Facts{
		Volume:      volume,
		Backup:      backup.Look(s.values),
		BackupsOn:   s.values.BackupsOn(),
		AutoRestore: s.values.Get(settings.AutoRestore) == "on",
		SortOrder:   s.values.Get(settings.SortOrder),
	})
	switch action {
	case start.Refuse:
		return &problem{reason, details}
	case start.Start:
		if err := s.server.Check(ctx, s.data); err != nil {
			return because(message.ConfigurationWrong, err)
		}
		if err := s.server.Adopt(s.data); err != nil {
			return because(message.StartFailed, err)
		}
	case start.Create:
		if err := s.server.Check(ctx, ""); err != nil {
			return because(message.ConfigurationWrong, err)
		}
		if err := s.create(ctx); err != nil {
			return because(message.CreateFailed, err)
		}
	default:
		return &problem{message: message.RestoreNotReady}
	}
	if folder == "" {
		s.say(message.NoVolume)
	}
	return nil
}

func (s *supervisor) create(ctx context.Context) error {
	s.say(message.Creating)
	n := start.New{
		User:     s.values.Get(settings.User),
		Password: s.values.Get(settings.Password),
		Database: s.values.Get(settings.Database),
	}
	generated := n.Password == ""
	if generated {
		n.Password = access.GeneratePassword()
	}
	return start.CreateDatabase(ctx, s.server, s.data, n, func() {
		if generated {
			s.say(message.PasswordGenerated, access.ConnectionText(n.User, n.Password, s.server.Port, n.Database))
		}
	})
}

// serve runs the database until the container must stop.
func (s *supervisor) serve(ctx context.Context) error {
	r, err := s.launch(ctx)
	if err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-r.Done():
		return errStoppedAlone
	}
	if !r.Stop() {
		return errStoppedAlone
	}
	s.say(message.Stopped)
	return nil
}

// errAgain means that Postgres must start again, without pg_cron.
var errAgain = errors.New("pg_cron has no database")

// launch starts Postgres, and opens it for connections.
//
// pg_cron reports an error each second if its database does not exist. Only a
// running Postgres knows its databases, so this case needs a second start.
func (s *supervisor) launch(ctx context.Context) (*server.Running, error) {
	for {
		r, err := s.server.Start(s.data, os.Stderr)
		if err != nil {
			return nil, because(message.StartFailed, err)
		}
		if err = s.open(ctx, r); err == nil {
			return r, nil
		}
		clean := r.Stop()
		switch {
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
	summary := []string{"Postgres " + s.version, "Backups: off", "TLS: none. Connections from outside are not possible."}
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
		summary = append(summary, "Extensions: "+extensions+", and the standard Postgres set.")
	}
	if password != "" {
		if err := access.SetPassword(ctx, c, user, password); err != nil {
			return because(message.StartFailed, err)
		}
	}
	if err := s.server.Open(ctx, r, c); err != nil {
		return because(message.StartFailed, err)
	}
	s.say(message.BackupsOff)
	connection := s.connection(c != nil, found)
	s.say(message.Ready, append(summary, connection)...)
	return nil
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
	return access.ConnectionText(name, "PASSWORD", s.server.Port, database)
}
