package retention

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	drill "github.com/BunnyWay/magic-postgres/test/manualrestore/host"
	"github.com/BunnyWay/magic-postgres/test/platform"
)

// Sandbox is the storage zone that one run creates and removes. All fields are
// necessary. No error and no log line has text of the CLI, because it can have passwords.
type Sandbox struct {
	CLI  drill.CLI
	Time drill.Timing
	// Shape has the names in the .env file of the credentials.
	Shape   drill.Shape
	Profile string
	// Dir is the folder of the run. The CLI starts in its folder "empty".
	Dir string
	// Log gets each command.
	Log func(string)

	Book Book
}

// Book is on the disk before the creation, so a new process can remove the zone.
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

func (s *Sandbox) save() error {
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

// Load reads the zone of a run that died.
func (s *Sandbox) Load() error {
	text, err := readFile(filepath.Join(s.Dir, bookFile))
	if err != nil {
		return err
	}
	if json.Unmarshal(text, &s.Book, json.RejectUnknownMembers(true)) != nil || !zonePattern.MatchString(s.Book.Name) ||
		s.Book.ID != "" && !zoneID.MatchString(s.Book.ID) {
		return platform.Plain(bookFile + " is damaged")
	}
	return nil
}

func (s *Sandbox) call(ctx context.Context, dir string, limit time.Duration, args []string) (drill.Reply, error) {
	s.Log("bunny " + strings.Join(args, " "))
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	reply, err := s.CLI.Run(ctx, filepath.Join(s.Dir, dir), args)
	if err == nil && reply.Code != 0 {
		err = platform.Plain(fmt.Sprintf("%s: the CLI ended with the code %d", strings.Join(args[:min(3, len(args))], " "), reply.Code))
	}
	return reply, err
}

// change starts a command that changes something. The end of ctx does not cut it.
func (s *Sandbox) change(ctx context.Context, op platform.Op) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c, err := platform.Spec{Profile: s.Profile, StorageRegion: "DE", StorageTier: "ssd"}.Command(op, platform.Resource{ID: s.Book.ID, Name: s.Book.Name})
	if err == nil {
		_, err = s.call(context.WithoutCancel(ctx), "empty", s.Time.Change, c.Args())
	}
	return err
}

// find looks for the zone in the list of the account. After the creation started, it
// saves the ID. If an ID and a name do not belong together, it changes nothing.
func (s *Sandbox) find(ctx context.Context) (there bool, look Look, err error) {
	c, err := platform.Spec{Profile: s.Profile}.Command(platform.ListZones, platform.Resource{})
	if err != nil {
		return false, look, err
	}
	reply, err := s.call(ctx, "empty", s.Time.Call, c.Args())
	if err != nil {
		return false, look, err
	}
	zones, err := platform.ParseList(platform.ListZones, reply.Out)
	if err != nil {
		return false, look, err
	}
	for _, z := range zones {
		switch b := &s.Book; {
		case b.ID == "" && z.Name == b.Name && zoneID.MatchString(z.ID) && !there:
			there = true
			if !b.Began.IsZero() {
				b.ID = z.ID
				if err := s.save(); err != nil {
					return true, look, err
				}
			}
		case z.ID == b.ID && z.Name == b.Name && !there:
			there = true
		case z.ID == b.ID || z.Name == b.Name || z.Name == b.ID:
			return false, look, platform.Plain("the ID and the name of the zone do not belong together. A person must look at " + b.Name)
		}
	}
	return there, Look{time.Now().UTC(), len(zones)}, nil
}

// until looks again until the step is done. The error is the one of the last look.
func (s *Sandbox) until(ctx context.Context, limit time.Duration, what string, step func() (bool, error)) error {
	for end := time.Now().Add(limit); ; {
		done, err := step()
		if done && err == nil {
			return nil
		}
		if ctx.Err() != nil || time.Now().After(end) {
			return errors.Join(platform.Plain("no "+what), err, ctx.Err())
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.Time.Poll):
		}
	}
}

// Create makes the zone, and returns its password. Its ID is on the disk before anybody
// can write a file. After an error, the zone can exist: always call Remove.
func (s *Sandbox) Create(ctx context.Context) (key string, err error) {
	s.Book = Book{Name: "mpg-ret-" + strings.ToLower(rand.Text()[:12])}
	reply, err := s.call(ctx, "empty", s.Time.Call, []string{"--version"})
	if err != nil {
		return "", err
	}
	if words := strings.Fields(string(reply.Out)); len(words) < 2 || words[0] != platform.HelpVersion {
		return "", platform.Plain("the CLI does not have the version " + platform.HelpVersion)
	}
	if there, _, err := s.find(ctx); err != nil || there {
		return "", cmp.Or[error](err, platform.Plain("the zone exists already"))
	}
	s.Book.Began = time.Now().UTC()
	if err := s.save(); err != nil {
		return "", err
	}
	if err := s.change(ctx, platform.CreateZone); err != nil {
		return "", err
	}
	if err := s.until(ctx, s.Time.Ready, "sign of the new zone", func() (bool, error) {
		there, _, err := s.find(ctx)
		return there, err
	}); err != nil {
		return "", err
	}
	return s.password(ctx)
}

// password lets the CLI save the password in a private folder, reads it, and deletes it.
func (s *Sandbox) password(ctx context.Context) (string, error) {
	dir := filepath.Join(s.Dir, "private")
	file := filepath.Join(dir, ".env")
	defer os.RemoveAll(dir)
	// The CLI keeps the mode of a file that exists.
	if err := errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(file, nil, 0o600)); err != nil {
		return "", err
	}
	if _, err := s.call(ctx, "private", s.Time.Change, []string{"storage", "zones", "credentials", s.Book.ID, "--connection", "s3", "--save-env",
		"--profile", s.Profile, "--output", "json"}); err != nil {
		return "", err
	}
	text, err := readFile(file)
	if err != nil {
		return "", platform.Plain("the CLI did not save the password")
	}
	values := map[string]string{}
	for line := range strings.Lines(string(text)) {
		if name, value, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[name] = strings.Trim(value, `"'`)
		}
	}
	if values[s.Shape.Endpoint] != "https://"+Host || values[s.Shape.Bucket] != s.Book.Name || values[s.Shape.Region] != bunnyRegion || values[s.Shape.Secret] == "" {
		return "", platform.Plain("the answer about the password does not have the known form for this zone")
	}
	return values[s.Shape.Secret], nil
}

// Remove deletes the zone with its exact ID, and proves with several lists that the ID and
// the name are gone. The end of ctx does not stop it.
func (s *Sandbox) Remove(ctx context.Context) error {
	if s.Book.Began.IsZero() || len(s.Book.Absent) > 0 {
		return nil // No creation started, or the proof exists.
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.Time.Cleanup)
	defer cancel()
	if err := os.RemoveAll(filepath.Join(s.Dir, "private")); err != nil {
		return err
	}
	limit := s.Time.Gone
	if s.Book.ID == "" {
		// A creation without an answer can have an effect later.
		limit += max(0, time.Until(s.Book.Began.Add(s.Time.Late)))
	}
	var looks []Look
	err := s.until(ctx, limit, "proof that the zone is gone", func() (bool, error) {
		there, look, err := s.find(ctx)
		if err != nil || there {
			looks = nil
			if err == nil {
				err = s.change(ctx, platform.DeleteZone)
			}
			return false, err
		}
		looks = append(looks, look)
		return len(looks) >= s.Time.Looks && (s.Book.ID != "" || time.Since(s.Book.Began) > s.Time.Late), nil
	})
	if err != nil {
		return fmt.Errorf("NOT REMOVED: zone %s, ID %q: %w", s.Book.Name, s.Book.ID, err)
	}
	s.Book.Absent = looks
	return s.save()
}
