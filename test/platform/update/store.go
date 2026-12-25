package update

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/reliability"
)

// The folder of a run has the form of the package reliability, so both tools can
// share one root folder, and `reliability cleanup` works here too.
const (
	ledgerFile = "ledger.json"
	emptyDir   = "empty"
	appDir     = "private/app"
	// ResultFile is the result, in the folder of the run.
	ResultFile = "evidence/update.json"
	// maxOpen is the limit of the package reliability for one root folder.
	maxOpen = 3
)

var runName = regexp.MustCompile(`^[0-9a-f]{8}\z`)

func loadLedger(dir string) (*reliability.Ledger, error) {
	var l reliability.Ledger
	text, err := readFile(filepath.Join(dir, ledgerFile))
	if err != nil || json.Unmarshal(text, &l, json.RejectUnknownMembers(true)) != nil || l.App == nil || !(l.Config.Allowance > 0) {
		return nil, platform.Plain("the ledger is missing or damaged: " + filepath.Base(dir))
	}
	return &l, nil
}

// reserve makes the folder of a new run. The allowances of all runs in root count,
// also of closed ones and those of the package reliability.
func reserve(root string, s Spec, class string) (dir string, l *reliability.Ledger, err error) {
	if err := safeRoot(root, class); err != nil {
		return "", nil, err
	}
	unlock, err := lock(filepath.Join(root, "lock"))
	if err != nil {
		return "", nil, err
	}
	defer unlock()
	entries, err := os.ReadDir(root)
	if err != nil {
		return "", nil, platform.Plain("the root folder is not readable")
	}
	sum, open := *s.Outside+s.Allowance, 0
	for _, e := range entries {
		if e.Name() == "lock" || !e.IsDir() && !runName.MatchString(e.Name()) {
			continue
		}
		old, err := loadLedger(filepath.Join(root, e.Name()))
		if err != nil {
			return "", nil, err // An unknown run has an unknown cost.
		}
		if sum += old.Config.Allowance; !old.Closed {
			open++
		}
	}
	if sum > platform.TotalLimit {
		return "", nil, platform.Plain(fmt.Sprintf("all runs together would cost %.2f USD, and the limit is %d USD", sum, platform.TotalLimit))
	}
	if open >= maxOpen {
		return "", nil, platform.Plain(fmt.Sprintf("%d runs are open in this folder", open))
	}
	run := randomHex(4)
	l = &reliability.Ledger{Run: run, Class: class, Config: s.config(s.Initial), Began: time.Now().UTC(),
		App: &reliability.Resource{Kind: platform.App, Name: appName(run), State: reliability.Planned}}
	dir = filepath.Join(root, run)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", nil, err
	}
	for _, name := range []string{emptyDir, "evidence", "private", appDir} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return "", nil, err
		}
	}
	return dir, l, save(filepath.Join(dir, ledgerFile), l)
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
