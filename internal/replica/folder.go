package replica

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BunnyWay/magic-postgres/internal/server"
)

// The replica has its own folder next to PGDATA, and not PGDATA itself. An older
// image finds PG_VERSION there, and refuses the volume. It never opens the
// database for writes.
const (
	suffix     = ".replica"
	dataFolder = "data"
	guardFile  = "PG_VERSION"
	stateFile  = "state.json"
	formatNow  = 1
	copying    = "copying"
	complete   = "complete"
	// outdated is a complete copy that can never continue from the primary.
	outdated    = "outdated"
	includeLine = "\n# Magic Postgres: this is a read-only replica.\ninclude '" + server.StandbyFile + "'\n"
)

// Folder is the folder of a replica, for the folder in PGDATA.
func Folder(pgdata string) string { return pgdata + suffix }

// Data is the database folder of a replica.
func Data(pgdata string) string { return filepath.Join(Folder(pgdata), dataFolder) }

// Home returns PGDATA for the database folder of a replica.
func Home(data string) string { return strings.TrimSuffix(data, suffix+"/"+dataFolder) }

// Reserved tells if a path has the form of the folder of a replica.
func Reserved(path string) bool { return strings.HasSuffix(path, suffix) }

// Inside tells if a path is the database folder in the folder of a replica. The
// name alone is no proof, because a customer can have the same one.
func Inside(data string) (bool, error) {
	folder := filepath.Dir(data)
	if !Reserved(folder) || filepath.Base(data) != dataFolder {
		return false, nil
	}
	guard, err := exists(filepath.Join(folder, guardFile))
	if err != nil || !guard {
		return false, err
	}
	return exists(filepath.Join(folder, stateFile))
}

// state is the content of state.json. Postgres cannot change this file.
type state struct {
	Format int    `json:"format"`
	State  string `json:"state"`
	// SystemID is the identity of the primary, after a complete copy.
	SystemID uint64 `json:"system_id,string"`
}

func readState(folder string) (s state, err error) {
	content, err := os.ReadFile(filepath.Join(folder, stateFile))
	if err != nil {
		return s, err
	}
	d := json.NewDecoder(bytes.NewReader(content))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, err
	}
	if _, err := d.Token(); err != io.EOF || s.Format != formatNow {
		return s, errors.New(stateFile + " has an unknown format")
	}
	return s, nil
}

// Copied is what the volume of a replica proves.
type Copied struct {
	// SystemID is the identity of the primary.
	SystemID uint64
	// Outdated tells that this copy can never continue from the primary.
	Outdated bool
}

// Outdate records on the volume that the replica needs a new copy.
func Outdate(pgdata string) error {
	now, err := readState(Folder(pgdata))
	if err != nil {
		return err
	}
	now.State = outdated
	return now.store(Folder(pgdata))
}

// Prove changes nothing. It returns no error only if the volume has a complete
// copy of a primary that never ran without the standby state.
func Prove(ctx context.Context, s *server.Server, pgdata, major string) (Copied, error) {
	now, err := readState(Folder(pgdata))
	if err == nil {
		err = now.prove(ctx, s, pgdata, major)
	} else {
		err = fmt.Errorf("the state of the replica is not clear: %w", err)
	}
	return Copied{now.SystemID, now.State == outdated}, err
}

func (now state) prove(ctx context.Context, s *server.Server, pgdata, major string) error {
	folder, data := Folder(pgdata), Data(pgdata)
	if now.State != complete && now.State != outdated || now.SystemID == 0 {
		return errors.New("the copy of the primary is not complete")
	}
	for _, file := range []string{filepath.Join(folder, guardFile), filepath.Join(data, guardFile)} {
		if content, err := os.ReadFile(file); err != nil {
			return err
		} else if version := strings.TrimSpace(string(content)); version != major {
			return fmt.Errorf("the replica has Postgres %q, and this image has %s", version, major)
		}
	}
	if err := server.CheckStandbySignal(filepath.Join(data, server.StandbySignal)); err != nil {
		return err
	}
	id, err := s.Identity(ctx, data)
	if err != nil {
		return err
	}
	if id.SystemID != now.SystemID {
		return errors.New("the database is not the copy that the image made")
	}
	// A new copy has the state of the running primary, until its first start
	// reads the label of the copy.
	label, err := exists(filepath.Join(data, "backup_label"))
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"in archive recovery", "shut down in recovery"}, id.State) && !(label && id.State == "in production") {
		return fmt.Errorf("the database ran without its primary: its state is %q", id.State)
	}
	return nil
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// store writes a file and its name to the disk, in one step.
func store(path string, content []byte) error {
	draft := path + ".new"
	f, err := os.OpenFile(draft, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(draft, path); err != nil {
		return err
	}
	return syncFolder(filepath.Dir(path))
}

func (s state) store(folder string) error {
	s.Format = formatNow
	content, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return store(filepath.Join(folder, stateFile), append(content, '\n'))
}

func syncFolder(folder string) error {
	f, err := os.Open(folder)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
