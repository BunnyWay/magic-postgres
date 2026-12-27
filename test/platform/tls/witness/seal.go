package witness

import (
	"crypto/ecdh"
	"crypto/hpke"
	"encoding/hex"
	"errors"
	"os"
	"strings"
)

// The request goes to the second computer in arguments of the CLI, and each program of the first
// computer can read these. So the password in it is sealed for a key that never leaves the second
// computer.
var (
	kem  = hpke.DHKEM(ecdh.X25519())
	kdf  = hpke.HKDFSHA256()
	aead = hpke.AES256GCM()
)

// Key makes the private key of the second computer, if the file does not exist yet. It returns
// the public key.
func Key(path string) (string, error) {
	k, err := readKey(path)
	if os.IsNotExist(err) {
		if k, err = kem.GenerateKey(); err != nil {
			return "", err
		}
		secret, err := k.Bytes()
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(path, []byte(hex.EncodeToString(secret)), 0o600); err != nil {
			return "", errors.New("nobody can write the key")
		}
	} else if err != nil {
		return "", err
	}
	return hex.EncodeToString(k.PublicKey().Bytes()), nil
}

func readKey(path string) (hpke.PrivateKey, error) {
	text, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	secret, err := hex.DecodeString(string(text))
	if err != nil {
		return nil, errors.New("the key is damaged")
	}
	return kem.NewPrivateKey(secret)
}

// about binds the password to this server and this request.
func (r Request) about() []byte {
	return []byte(strings.Join([]string{r.Run, r.Nonce, r.Address, r.Name, r.Print}, "\n"))
}

// CheckKey refuses a text that is no public key.
func CheckKey(public string) error {
	_, err := publicKey(public)
	return err
}

func publicKey(public string) (hpke.PublicKey, error) {
	b, err := hex.DecodeString(public)
	if err != nil {
		return nil, err
	}
	return kem.NewPublicKey(b)
}

// Seal puts the password into the request. Only the owner of the key can read it.
func (r *Request) Seal(public, password string) error {
	k, err := publicKey(public)
	if err != nil {
		return err
	}
	sealed, err := hpke.Seal(k, kdf, aead, r.about(), []byte(password))
	r.Sealed = hex.EncodeToString(sealed)
	return err
}

// Open returns the password of the request, or nothing if it has none.
func (r Request) Open(path string) (string, error) {
	if r.Sealed == "" {
		return "", nil
	}
	k, err := readKey(path)
	if err != nil {
		return "", errors.New("the key of this computer is not readable")
	}
	sealed, err := hex.DecodeString(r.Sealed)
	if err != nil {
		return "", errors.New("the password in the request is damaged")
	}
	password, err := hpke.Open(k, kdf, aead, r.about(), sealed)
	if err != nil {
		return "", errors.New("the password in the request is not for this computer or this server")
	}
	return string(password), nil
}
