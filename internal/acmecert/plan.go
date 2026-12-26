package acmecert

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"time"
)

// longestPause is more than any pause of this package.
const longestPause = longestLater * 5 / 4

// Plan keeps the time of the next request, and the last failed checks, next to the
// account key, because a container that starts again and again would use up the
// limits of an authority.
//
// There is one file for each name and authority, because the authority counts
// the failed checks in this way. So no change of a setting makes the pause of a
// name shorter.
type Plan struct {
	account *Account
	files   []string
}

// NewPlan writes nothing. The directory is the one of the ACMEConfig.
func NewPlan(a *Account, directory string, e Endpoint) *Plan {
	all := []string{e.names.Domain()}
	if all[0] == "" {
		all = nil
		for _, ip := range e.names.Addresses() {
			all = append(all, ip.String())
		}
	}
	p := &Plan{account: a}
	for _, name := range all {
		hash := sha256.Sum256(fmt.Appendf(nil, "%q %q", directory, name))
		p.files = append(p.files, "plan-"+hex.EncodeToString(hash[:8])+".json")
	}
	return p
}

// planned has no failures and no next time after a success. The failed checks stay,
// because the authority still counts them.
type planned struct {
	Failures int         `json:"failures"`
	Next     time.Time   `json:"next"`
	Checks   []time.Time `json:"checks,omitempty"`
}

func (p planned) damaged() bool {
	return p.Failures < 0 || (p.Failures == 0) != p.Next.IsZero() || p.Failures == 0 && len(p.Checks) == 0
}

var errDamaged = errors.New("the file is damaged")

// load returns the longest pause of all names, and their failed checks. Without a
// plan, the answer is empty.
func (p *Plan) load() (all planned, err error) {
	p.account.mu.Lock()
	defer p.account.mu.Unlock()
	for _, file := range p.files {
		content, err := p.account.read(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		var found planned
		if err == nil {
			err = json.Unmarshal(content, &found)
		}
		if err == nil && (found.damaged()) {
			err = errDamaged
		}
		if err != nil {
			return planned{}, problem(ReasonPlan, "", err)
		}
		all.Failures = max(all.Failures, found.Failures)
		all.Next = latest(all.Next, found.Next)
		// A check of more than one name is in more than one file.
		others := all.Checks
		for _, at := range found.Checks {
			if !slices.ContainsFunc(others, at.Equal) {
				all.Checks = append(all.Checks, at)
			}
		}
	}
	slices.SortFunc(all.Checks, time.Time.Compare)
	return all, nil
}

func (p *Plan) save(now planned) error {
	content, err := json.Marshal(now)
	if err != nil {
		return problem(ReasonPlan, "", err)
	}
	p.account.mu.Lock()
	defer p.account.mu.Unlock()
	for _, file := range p.files {
		if err := p.account.write(file, content); err != nil {
			return problem(ReasonPlan, "", err)
		}
	}
	return nil
}

func (p *Plan) clear() {
	p.account.mu.Lock()
	defer p.account.mu.Unlock()
	for _, file := range p.files {
		// A plan that stays only makes the next pause longer.
		_ = p.account.root.Remove(file)
	}
}
