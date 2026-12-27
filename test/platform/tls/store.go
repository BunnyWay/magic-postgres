package tls

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

// The folder of a run has the form of the package reliability, so all tools can share
// one root folder. Only state.json is our own.
const (
	ledgerFile = "ledger.json"
	stateFile  = "state.json"
	emptyDir   = "empty"
	privateDir = "private"
	appDir     = privateDir + "/app"
	witnessDir = "witness"
	// ResultFile is the result, in the folder of the run.
	ResultFile = "evidence/tls.json"
	// maxOpen is the limit of the package reliability for one root folder.
	maxOpen = 3
)

// state is what the cleanup needs after a sudden end. It has no secret.
type state struct {
	Run string `json:"run"`
	// Name and CA are how a client checks the server.
	Name     string   `json:"server_name"`
	CA       string   `json:"ca,omitempty"`
	Print    string   `json:"fingerprint,omitempty"`
	Endpoint endpoint `json:"endpoint"`
	// ACME marks a flow of the automatic certificate. Shown has the fingerprints of all
	// certificates that its server showed.
	ACME bool `json:"acme,omitempty"`
	// Ports are the public ports of the app of the authority. Empty is an app with Postgres.
	Ports []int    `json:"ports,omitempty"`
	Shown []string `json:"shown,omitempty"`
	// Long is only for the case production-renewal.
	Long *long `json:"long,omitempty"`
}

type endpoint struct {
	State reliability.State `json:"state"`
	Began time.Time         `json:"began,omitzero"`
	// Seen is true after the first look that found something in the list.
	Seen    bool   `json:"seen,omitempty"`
	ID      string `json:"id,omitempty"`
	Address string `json:"address,omitempty"`
	// End tells how it ended. Empty means that no cleanup proved it.
	End string `json:"end,omitempty"`
}

var identity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,62}\z`)

// loadState also compares each value that can become a part of a command.
func loadState(dir string) (state, error) {
	var s state
	text, err := readFile(filepath.Join(dir, stateFile))
	if err != nil || json.Unmarshal(text, &s, json.RejectUnknownMembers(true)) != nil || s.Run != filepath.Base(dir) ||
		s.Name != witness.ServerName(s.Run) ||
		!slices.Contains([]reliability.State{reliability.Planned, reliability.Creating, reliability.Owned, reliability.Gone}, s.Endpoint.State) ||
		s.Endpoint.ID != "" && !identity.MatchString(s.Endpoint.ID) {
		return state{}, platform.Plain("the file state.json is missing or damaged")
	}
	if a, err := netip.ParseAddr(s.Endpoint.Address); s.Endpoint.Address != "" && (err != nil || !witness.PublicIPv4(a)) {
		return state{}, platform.Plain("the file state.json is missing or damaged")
	}
	return s, nil
}

func loadLedger(dir string) (*reliability.Ledger, error) {
	var l reliability.Ledger
	text, err := readFile(filepath.Join(dir, ledgerFile))
	if err != nil || json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || l.App == nil || !(l.Config.Allowance > 0) ||
		l.App.ID != "" && !identity.MatchString(l.App.ID) {
		return nil, platform.Plain("the ledger is missing or damaged: " + filepath.Base(dir))
	}
	return &l, nil
}

// reserve makes the folder of a new run. Open runs of the other
// tools count too. The region must be in the setting.
func reserve(root string, s Spec, class string) (dir string, l *reliability.Ledger, st state, err error) {
	if _, err := s.Region.New(); err != nil {
		return "", nil, st, err
	}
	if err := safeRoot(root, class); err != nil {
		return "", nil, st, err
	}
	unlock, err := lock(filepath.Join(root, "lock"))
	if err != nil {
		return "", nil, st, err
	}
	defer unlock()
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, st, platform.Plain("the root folder is not readable")
	}
	open := 0
	for _, e := range entries {
		if e.Name() == "lock" || !e.IsDir() && !witness.RunName.MatchString(e.Name()) {
			continue
		}
		old, err := loadLedger(filepath.Join(root, e.Name()))
		if err != nil {
			return "", nil, st, err // An unknown run can be open.
		}
		if !old.Closed {
			open++
		}
	}
	if open >= maxOpen {
		return "", nil, st, platform.Plain(fmt.Sprintf("%d runs are open in this folder", open))
	}
	run := randomHex(4)
	l = &reliability.Ledger{Run: run, Class: class, Config: s.config(), Began: time.Now().UTC(),
		App: &reliability.Resource{Kind: platform.App, Name: appName(run), State: reliability.Planned}}
	st = state{Run: run, Name: witness.ServerName(run), Endpoint: endpoint{State: reliability.Planned}}
	dir = filepath.Join(root, run)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, st, err
	}
	for _, name := range []string{emptyDir, "evidence", witnessDir, privateDir, appDir} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return "", nil, st, err
		}
	}
	return dir, l, st, errors.Join(save(filepath.Join(dir, ledgerFile), l), save(filepath.Join(dir, stateFile), st))
}

// safeRoot refuses a folder in a repository, and one below settings of the CLI: the
// CLI looks there too, and could change a foreign app.
func safeRoot(root, class string) error {
	info, err := os.Lstat(root)
	if !filepath.IsAbs(root) || err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		return platform.Plain("the root folder needs an absolute path, must exist, and needs the mode 700")
	}
	for up := filepath.Clean(root); class == reliability.ClassPlatform; up = filepath.Dir(up) {
		for _, name := range []string{".git", ".env", ".bunny", "bunny.jsonc"} {
			if _, err := os.Lstat(filepath.Join(up, name)); !os.IsNotExist(err) {
				return platform.Plain("the root folder, or one above it, has " + name)
			}
		}
		if up == filepath.Dir(up) {
			break
		}
	}
	return nil
}

func lock(path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, platform.Plain("a folder is not usable")
	}
	if syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		f.Close()
		return nil, platform.Plain("a different process uses this folder. Try again")
	}
	return func() {
		syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, nil
}

// save replaces a file, so that a crash leaves the old or the new one.
func save(path string, v any) error {
	text, err := json.Marshal(v, jsontext.WithIndent("  "), json.Deterministic(true))
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".new-") // It has the mode 600.
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(append(text, '\n'))
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	folder, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}
