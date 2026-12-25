package restore

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// Answer is one complete run of the backup tool.
type Answer struct {
	// Exit is not zero if the tool failed, did not start, or did not end.
	Exit           int
	Stdout, Stderr []byte
}

func (a Answer) failed() bool { return a.Exit != 0 || strings.Contains(string(a.Stderr), "ERROR:") }

// Catalog is the Repository with pgBackRest 2.60.2. It never writes.
type Catalog struct {
	Where  Place
	Stanza string
	// Run runs the tool with the options and the key of this place.
	Run func(ctx context.Context, args ...string) Answer
	// Judge says what the place holds, and which backups have no problem. The
	// backup package does this for its own work, so the rules are only there.
	Judge func(info, files Answer) (State, map[string]bool)
}

// Place returns where the backups are.
func (c Catalog) Place() Place { return c.Where }

var (
	errNoAnswer   = errors.New("the backup tool gave no answer that the image understands")
	changePattern = regexp.MustCompile(`^([0-9A-F]{16})/([0-9A-F]{24})-[0-9a-f]{40}(\.(gz|lz4|zst|bz2))?$`)
)

// Look reads the list of the backups first, and then the list of the files.
func (c Catalog) Look(ctx context.Context) (Archive, error) {
	unreadable := func(err error) (Archive, error) {
		return Archive{}, because(ReasonUnreadable, "", errors.Join(ctx.Err(), err))
	}
	if ctx.Err() != nil || c.Judge == nil {
		return unreadable(errNoAnswer)
	}
	info := c.Run(ctx, "info", "--output=json")
	files := c.Run(ctx, "repo-ls", "--recurse", "--output=json")
	if info.failed() || files.failed() || ctx.Err() != nil {
		return unreadable(errNoAnswer)
	}
	state, good := c.Judge(info, files)
	switch state {
	case Empty, Unclear:
		return Archive{State: state}, nil
	case Usable:
	default:
		return unreadable(errNoAnswer)
	}

	var places []struct {
		DB []struct {
			ID       int
			SystemID uint64 `json:"system-id"`
			Version  string
		}
		Archive []struct {
			ID       string
			Database struct{ ID int }
		}
		Backup []struct {
			Label     string
			Database  struct{ ID int }
			Archive   struct{ Start, Stop string }
			LSN       struct{ Start, Stop string }
			Timestamp struct{ Stop int64 }
		}
	}
	var list map[string]struct {
		Type       string
		Size, Time *int64
	}
	if err := errors.Join(json.Unmarshal(info.Stdout, &places), json.Unmarshal(files.Stdout, &list)); err != nil || len(places) != 1 {
		return unreadable(errors.Join(errNoAnswer, err))
	}
	a, found := places[0], Archive{State: Usable}
	id := 0
	for _, d := range a.DB {
		if d.ID > id {
			id, found.SystemID, found.Major = d.ID, d.SystemID, d.Version
		}
	}
	folder := ""
	for _, x := range a.Archive {
		if x.Database.ID == id {
			folder = "archive/" + c.Stanza + "/" + x.ID + "/"
		}
	}
	if id == 0 || folder == "" {
		return unreadable(errNoAnswer)
	}
	for _, b := range a.Backup {
		if b.Database.ID != id {
			continue
		}
		start, err1 := ParseLSN(b.LSN.Start)
		stop, err2 := ParseLSN(b.LSN.Stop)
		found.Backups = append(found.Backups, Backup{Label: b.Label, First: b.Archive.Start, Last: b.Archive.Stop, StartLSN: start, StopLSN: stop,
			Stop: time.Unix(b.Timestamp.Stop, 0), Good: good[b.Label] && err1 == nil && err2 == nil && b.Timestamp.Stop > 0})
	}
	for name, f := range list {
		rest, ours := strings.CutPrefix(name, folder)
		change := changePattern.FindStringSubmatch(rest)
		isChange := change != nil && change[1] == change[2][:16]
		if !ours || f.Type != "file" || !isChange && !historyPattern.MatchString(rest) {
			continue
		}
		if f.Size == nil || f.Time == nil || *f.Time <= 0 {
			return unreadable(errNoAnswer)
		}
		at := time.Unix(*f.Time, 0)
		if isChange {
			// A file without content is not there.
			if *f.Size > 0 {
				found.Files = append(found.Files, File{Name: change[2], At: at})
			}
			continue
		}
		content := c.Run(ctx, "repo-get", name)
		if content.failed() || ctx.Err() != nil {
			return unreadable(errNoAnswer)
		}
		found.Histories = append(found.Histories, History{Name: rest, Content: content.Stdout, At: at})
	}
	return found, nil
}

// Describe gives the details of one backup.
func (c Catalog) Describe(ctx context.Context, label string) (Contents, error) {
	answer := c.Run(ctx, "info", "--set="+label, "--output=json")
	if answer.failed() || ctx.Err() != nil {
		return Contents{}, because(ReasonUnreadable, "", errors.Join(ctx.Err(), errNoAnswer))
	}
	return ParseContents(answer.Stdout, label)
}
