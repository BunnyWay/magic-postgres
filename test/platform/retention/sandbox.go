package retention

import (
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/checks/history"
)

// Sandbox is the storage zone that one run creates and removes. The base does both. The fields
// are necessary, except Local. No error and no log line has text of the CLI, because it can have
// passwords.
type Sandbox struct {
	CLI  base.CLI
	Time base.Timing
	// Shape has the names in the .env file of the credentials.
	Shape   base.Shape
	Profile string
	// Region is only for a new run. The setting gives the one of the zone.
	Region base.Place
	// Dir is the folder of the run. The CLI starts in its folder "empty".
	Dir string
	// Log gets each command.
	Log func(string)
	// Local removes what a dead run left on this computer.
	Local func(run string) error

	Book Book

	zone   base.Resource
	shared *base.Session[setup]
}

// Book is on the disk before the creation, so a new process can remove the zone. Old runs have
// this form, so it never changes.
type Book struct {
	Name  string    `json:"name"`
	ID    string    `json:"id"`
	Began time.Time `json:"began"`
	// Absent has the lists, one after the other, that have neither the ID nor the name.
	Absent []Look `json:"absent"`
}

// Look is one list of all zones of the account.
type Look struct {
	At    time.Time `json:"at"`
	Zones int       `json:"zones"`
}

const bookFile = "zone.json"

var zoneID = regexp.MustCompile(`^[0-9]{1,18}\z`)

// setup is the profile of the CLI. The base needs nothing more for one zone.
type setup string

func (setup) Check() error      { return nil }
func (s setup) Account() string { return string(s) }
func (setup) Parts() base.Parts { return base.Parts{Zone: true} }

// session has the shared parts for this run.
func (s *Sandbox) session() *base.Session[setup] {
	if s.shared == nil {
		s.shared = &base.Session[setup]{Runner: base.Runner{CLI: s.CLI, Dir: s.Dir, Permit: s.permit, Log: s.Log},
			Book: &base.Ledger[setup]{Config: setup(s.Profile), Zone: &s.zone}, Class: base.ClassPlatform, Time: s.Time, Shape: s.Shape, Own: s}
	}
	return s.shared
}

// permit has all commands of the tool. Only the cleanup deletes, and only the zone of the run.
func (s *Sandbox) permit(dir string, args []string) error {
	is := func(state base.State, words string) bool {
		return s.zone.State == state && slices.Equal(args, append(strings.Fields(words), "--profile", s.Profile, "--output", "json"))
	}
	z, ok := s.zone, false
	switch dir {
	case base.EmptyDir:
		ok = slices.Equal(args, []string{"--version"}) || is(z.State, "storage zones list") ||
			is(base.Creating, "storage zones create "+z.Name+" --region "+string(z.Region)+" --tier "+base.Tier+" --s3 --no-link --force") ||
			s.shared.Closing && is(base.Owned, "storage zones delete "+z.ID+" --force")
	case base.KeyDir:
		ok = is(base.Owned, "storage zones credentials "+z.ID+" --connection s3 --save-env")
	}
	if !ok {
		return base.Stop("the command is not permitted at this moment of the run")
	}
	return nil
}

// Save writes the book. Before the creation, there is nothing to write.
func (s *Sandbox) Save() error {
	if s.zone.Began.IsZero() {
		return nil
	}
	s.Book.ID, s.Book.Began = s.zone.ID, s.zone.Began
	if len(s.zone.Absent) > 0 { // It is empty after Load, also if the book has the proof.
		s.Book.Absent = nil
		for _, x := range s.zone.Absent {
			s.Book.Absent = append(s.Book.Absent, Look{x.At, x.Listed})
		}
	}
	text, err := json.Marshal(s.Book, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	path := filepath.Join(s.Dir, bookFile)
	if err := os.WriteFile(path+".new", text, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

// All returns the zone, as soon as it has a name.
func (s *Sandbox) All() []*base.Resource {
	if s.zone.Name == "" {
		return nil
	}
	return []*base.Resource{&s.zone}
}

// Before and Closed are only for an app.
func (s *Sandbox) Before(context.Context, *base.Resource)       {}
func (s *Sandbox) Closed(context.Context, *base.Resource) error { return nil }

// Load reads the zone of a run that died.
func (s *Sandbox) Load() error {
	text, err := history.ReadFile(filepath.Join(s.Dir, bookFile))
	if err != nil {
		return err
	}
	b := Book{}
	if json.Unmarshal(text, &b, json.RejectUnknownMembers(true)) != nil || !zonePattern.MatchString(b.Name) ||
		b.ID != "" && !zoneID.MatchString(b.ID) {
		return platform.Plain(bookFile + " is damaged")
	}
	s.Book, s.zone = b, base.Resource{Kind: platform.Zone, Name: b.Name, State: base.Creating, ID: b.ID, Began: b.Began}
	switch {
	case b.Began.IsZero():
		s.zone.State = base.Planned
	case len(b.Absent) > 0:
		s.zone.State = base.Gone
	case b.ID != "":
		s.zone.State = base.Owned
	}
	return nil
}

// Frame does the test of a new run, and always removes the zone after it. Then it saves the
// evidence that summary returns.
func (s *Sandbox) Frame(ctx context.Context, test func(context.Context) error, summary func(base.End) any) error {
	return s.session().Frame(ctx, s.Time.Work, "summary.json", test, summary)
}

// Create makes the zone, and returns its password. Its ID is on the disk before anybody
// can write a file. After an error, the zone can exist: Frame and Remove look for it.
func (s *Sandbox) Create(ctx context.Context) (key string, err error) {
	region, err := s.Region.New()
	if err != nil {
		return "", err
	}
	s.Book = Book{Name: "mpg-ret-" + strings.ToLower(rand.Text()[:12])}
	if err := s.session().Version(ctx); err != nil {
		return "", err
	}
	s.zone = base.Resource{Kind: platform.Zone, Name: s.Book.Name, Region: region, State: base.Planned}
	private := filepath.Join(s.Dir, base.PrivateDir)
	defer os.RemoveAll(private)
	if err := os.Mkdir(private, 0o700); err != nil {
		return "", err
	}
	_, key, err = s.session().NewZone(ctx)
	return key, err
}

// Remove is for a run that did not end. It deletes the zone with its exact ID, and proves with
// several lists that the ID and the name are gone. The end of ctx does not stop it.
func (s *Sandbox) Remove(ctx context.Context) error {
	if s.Book.Began.IsZero() {
		return nil // No creation started.
	}
	var local error
	err := s.session().CleanupWith(ctx, func() error {
		if err := s.Load(); err != nil {
			return err
		}
		if s.Local != nil { // Only below the lock: a run that still works needs its containers.
			local = s.Local(s.Book.Name)
		}
		return nil
	})
	return errors.Join(local, err)
}
