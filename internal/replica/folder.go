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
	draft      = ".new"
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

// read returns the content of a file that proves something about the volume. A
// link is no proof, because it can lead to the file of a different folder.
func read(path string) ([]byte, error) {
	if info, err := os.Lstat(path); err != nil {
		return nil, err
	} else if !info.Mode().IsRegular() {
		return nil, errors.New(path + " is not a regular file")
	}
	return os.ReadFile(path)
}

func readState(folder string) (s state, err error) {
	content, err := read(filepath.Join(folder, stateFile))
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

// entries lists the folder of a replica. It is an error if one of our names is a
// link, because the image writes and deletes only its own files.
func entries(folder string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(folder)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		path := filepath.Join(folder, entry.Name())
		switch entry.Name() {
		case dataFolder:
			if !entry.IsDir() {
				return nil, errors.New(path + " is not a folder")
			}
		case guardFile, stateFile, guardFile + draft, stateFile + draft:
			if !entry.Type().IsRegular() {
				return nil, errors.New(path + " is not a regular file")
			}
		}
	}
	return entries, nil
}

// Interrupted tells if the folder has only the rest of a copy that did not end.
// Copy writes the mark before the first file of the database. So a folder
// without the mark is such a rest only if it has no database folder, and no guard
// file of a different version. A file with an unknown name, a link, or a state that
// is not clear, is no proof. The caller must know that no volume is inside the folder.
func Interrupted(pgdata, major string) bool {
	folder := Folder(pgdata)
	if info, err := os.Lstat(folder); err != nil || !info.IsDir() {
		return false
	}
	entries, err := entries(folder)
	if err != nil {
		return false
	}
	var marked, data, other bool
	for _, entry := range entries {
		switch entry.Name() {
		case stateFile:
			if now, err := readState(folder); err != nil || now.State != copying {
				return false
			}
			marked = true
		case dataFolder:
			data = true
		case guardFile:
			content, err := read(filepath.Join(folder, guardFile))
			if err != nil {
				return false
			}
			other = strings.TrimSpace(string(content)) != major
		case guardFile + draft, stateFile + draft:
		default:
			return false
		}
	}
	return marked || !data && !other
}

// Discard removes the rest of a copy that did not end, and nothing else.
func Discard(pgdata, major string) error {
	if !Interrupted(pgdata, major) {
		return errors.New("the folder of the replica is not the rest of a copy")
	}
	return remove(Folder(pgdata))
}

// remove deletes what Copy made. The mark stays until the database is gone, and
// the guard file is the last one. So each moment is good for the next start, and
// an older image never finds an empty volume before the end.
func remove(folder string) error {
	if err := os.RemoveAll(filepath.Join(folder, dataFolder)); err != nil {
		return err
	}
	if err := syncFolder(folder); err != nil {
		return err
	}
	for _, name := range []string{stateFile + draft, stateFile, guardFile + draft, guardFile} {
		if err := os.Remove(filepath.Join(folder, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// This fails if the folder has a file of somebody else.
	return errors.Join(os.Remove(folder), syncFolder(filepath.Dir(folder)))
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
	if _, err := entries(folder); err != nil {
		return err
	}
	for _, file := range []string{filepath.Join(folder, guardFile), filepath.Join(data, guardFile)} {
		if content, err := read(file); err != nil {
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

// store writes a file and its name to the disk, in one step. The new file is
// always a new one. An old name can lead to a different file, also as a hard link,
// so store removes only the name and never writes to that file.
func store(path string, content []byte) error {
	temporary := path + draft
	if err := os.Remove(temporary); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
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
