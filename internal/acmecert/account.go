package acmecert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"io/fs"
	"os"
	"sync"
	"syscall"

	"github.com/BunnyWay/magic-postgres/internal/tlsconfig"
)

const (
	keyType = "PRIVATE KEY"
	// largestKey is more than any key of this package needs.
	largestKey = 8 << 10
	// unfinished starts the name of a file that is not complete.
	// tlsconfig.OpenFolder deletes such a file.
	unfinished = ".new-"
)

// Account keeps the keys of the accounts, one for each authority. A key proves
// who we are to the authority. It is never the key of a certificate.
//
// An unsafe or damaged file stays as it is, and is not in use. A new key would
// hide that somebody else can know the old one.
type Account struct {
	mu   sync.Mutex
	root *os.Root
}

// OpenAccount opens a folder that has only the account keys, and creates it if
// necessary. It must be on the volume, because authorities limit new accounts.
//
// "database" is the database folder. The keys must not be there, because a
// backup contains all of it.
func OpenAccount(path, database string) (*Account, error) {
	if database == "" {
		return nil, problem(tlsconfig.ReasonSetup, "", nil)
	}
	// This checks the place, the owner, and the permissions.
	f, err := tlsconfig.OpenFolder(path, database, tlsconfig.NoGroup)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, problem(ReasonAccount, "", err)
	}
	return &Account{root: root}, nil
}

// Close ends the use of the folder. The files stay.
func (a *Account) Close() error { return a.root.Close() }

// key returns the key for an authority. It creates one only if there is no
// file, and returns it only after it is on the volume.
func (a *Account) key(directory string) (*ecdsa.PrivateKey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	hash := sha256.Sum256([]byte(directory))
	name := "account-" + hex.EncodeToString(hash[:8]) + ".pem"
	content, err := a.read(name)
	if errors.Is(err, fs.ErrNotExist) {
		return a.create(name)
	}
	if err != nil {
		return nil, problem(ReasonAccount, "the file is not safe", err)
	}
	key := decodeKey(content)
	if key == nil {
		return nil, problem(ReasonAccount, "the file is damaged", nil)
	}
	return key, nil
}

func (a *Account) create(name string) (*ecdsa.PrivateKey, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, problem(ReasonAccount, "", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, problem(ReasonAccount, "", err)
	}
	if err := a.write(name, pem.EncodeToMemory(&pem.Block{Type: keyType, Bytes: der})); err != nil {
		return nil, problem(ReasonAccount, "the image cannot write the file", err)
	}
	return key, nil
}

// decodeKey returns nil if the content is not exactly one key of this package.
func decodeKey(content []byte) *ecdsa.PrivateKey {
	b, rest := pem.Decode(content)
	if b == nil || b.Type != keyType || len(b.Headers)+len(rest) != 0 {
		return nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	key, ok := parsed.(*ecdsa.PrivateKey)
	if err != nil || !ok || key.Curve != elliptic.P256() {
		return nil
	}
	return key
}

var errUnsafe = errors.New("the type, the owner, the permissions, or the size is wrong")

func (a *Account) read(name string) ([]byte, error) {
	seen, err := a.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	// Before the file is open, because a pipe would block.
	if !seen.Mode().IsRegular() {
		return nil, errUnsafe
	}
	file, err := a.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() || info.Mode().Perm()&^0o600 != 0 || info.Size() > largestKey || !os.SameFile(seen, info) {
		return nil, errUnsafe
	}
	return io.ReadAll(io.LimitReader(file, largestKey))
}

// write creates a file in one step, so that a crash leaves all of it or nothing.
func (a *Account) write(name string, content []byte) (err error) {
	temporary := unfinished + rand.Text()
	file, err := a.root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err == nil {
		err = file.Sync()
	}
	if err = errors.Join(err, file.Close()); err == nil {
		err = a.root.Rename(temporary, name)
	}
	if err != nil {
		return errors.Join(err, a.root.Remove(temporary))
	}
	folder, err := a.root.Open(".")
	if err != nil {
		return err
	}
	return errors.Join(folder.Sync(), folder.Close())
}
