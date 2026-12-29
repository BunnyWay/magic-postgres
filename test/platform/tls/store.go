package tls

import (
	"encoding/json/v2"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/BunnyWay/magic-postgres/test/platform"
	"github.com/BunnyWay/magic-postgres/test/platform/base"
	"github.com/BunnyWay/magic-postgres/test/platform/tls/witness"
)

const (
	// stateFile and witnessDir are our own. The base makes the rest of the folder of a run.
	stateFile  = "state.json"
	witnessDir = "witness"
	// ResultFile is the result, in the folder of the run.
	ResultFile = base.EvidenceDir + "/tls.json"
	// busy is the error for a second process.
	busy = "a different process uses this folder. Try again"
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
	// Mapped keeps the port for cleanup after an interruption.
	Mapped bool `json:"mapped,omitempty"`
	// Ports are the public ports of the app of the authority. Empty is an app with Postgres.
	Ports []int    `json:"ports,omitempty"`
	Shown []string `json:"shown,omitempty"`
	// Long is only for the case production-renewal.
	Long *long `json:"long,omitempty"`
}

type endpoint struct {
	State base.State `json:"state"`
	Began time.Time  `json:"began,omitzero"`
	// Seen is true after the first look that found something in the list.
	Seen    bool   `json:"seen,omitempty"`
	ID      string `json:"id,omitempty"`
	Address string `json:"address,omitempty"`
	// End tells how it ended. Empty means that no cleanup proved it.
	End string `json:"end,omitempty"`
}

// loadState also compares each value that can become a part of a command.
func loadState(dir string) (state, error) {
	var s state
	text, err := readFile(filepath.Join(dir, stateFile))
	if err != nil || json.Unmarshal(text, &s, json.RejectUnknownMembers(true)) != nil || s.Run != filepath.Base(dir) ||
		s.Name != witness.ServerName(s.Run) ||
		!slices.Contains([]base.State{base.Planned, base.Creating, base.Owned, base.Gone}, s.Endpoint.State) ||
		s.Endpoint.ID != "" && !platform.IsWord(s.Endpoint.ID) {
		return state{}, platform.Plain("the file state.json is missing or damaged")
	}
	if a, err := netip.ParseAddr(s.Endpoint.Address); s.Endpoint.Address != "" && (err != nil || !witness.PublicIPv4(a)) {
		return state{}, platform.Plain("the file state.json is missing or damaged")
	}
	return s, nil
}

// reserve makes the folder of a new run, with the state of its endpoint.
func reserve(root string, s Spec, class string) (dir string, book *base.Ledger[Config], st state, err error) {
	if dir, book, err = base.Reserve(root, s.config(), class); err != nil {
		return "", nil, st, err
	}
	st = state{Run: book.Run, Name: witness.ServerName(book.Run), Endpoint: endpoint{State: base.Planned}}
	for _, name := range []string{witnessDir, base.AppDir} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			return "", nil, st, err
		}
	}
	return dir, book, st, base.WriteJSON(filepath.Join(dir, stateFile), st)
}
