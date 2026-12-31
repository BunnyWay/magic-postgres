package guidecmd

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
)

const ReplicaFile = "docs/read-only-replica.md"

// Replica returns the guide and the sum of the same bytes for the live result.
func Replica(repo string) (text, sum string, err error) {
	b, err := os.ReadFile(filepath.Join(repo, ReplicaFile))
	if err != nil {
		return "", "", err
	}
	return string(b), fmt.Sprintf("%x", sha256.Sum256(b)), nil
}
