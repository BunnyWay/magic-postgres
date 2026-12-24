package acmecert

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"time"
)

// longestPause is more than any pause of this package.
const longestPause = longestLater * 5 / 4

// Plan keeps the time of the next request next to the account key, because a
// container that starts again and again would use up the limits of an authority.
//
// Each setup has its own plan. So the pause ends when the customer corrects a
// setting.
type Plan struct {
	account *Account
	name    string
}

// NewPlan writes nothing. The values are those of the ACMEConfig and of the
// Config.
func NewPlan(a *Account, directory string, e Endpoint, profile string) *Plan {
	hash := sha256.Sum256(fmt.Appendf(nil, "%q %q %q %q %q", directory, e.names.Domain(), e.names.Addresses(), e.listen, profile))
	return &Plan{account: a, name: "plan-" + hex.EncodeToString(hash[:8]) + ".json"}
}

type planned struct {
	Failures int       `json:"failures"`
	Next     time.Time `json:"next"`
}

var errDamaged = errors.New("the file is damaged")

// load returns a zero time if there is no plan.
func (p *Plan) load() (failures int, next time.Time, err error) {
	p.account.mu.Lock()
	defer p.account.mu.Unlock()
	content, err := p.account.read(p.name)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, time.Time{}, nil
	}
	var found planned
	if err == nil {
		err = json.Unmarshal(content, &found)
	}
	if err == nil && (found.Failures < 1 || found.Next.IsZero()) {
		err = errDamaged
	}
	if err != nil {
		return 0, time.Time{}, problem(ReasonPlan, "", err)
	}
	return found.Failures, found.Next, nil
}

func (p *Plan) save(failures int, next time.Time) error {
	content, err := json.Marshal(planned{failures, next.UTC()})
	if err != nil {
		return problem(ReasonPlan, "", err)
	}
	p.account.mu.Lock()
	defer p.account.mu.Unlock()
	if err := p.account.write(p.name, content); err != nil {
		return problem(ReasonPlan, "", err)
	}
	return nil
}

func (p *Plan) clear() {
	p.account.mu.Lock()
	defer p.account.mu.Unlock()
	// A plan that stays only makes the next pause longer.
	_ = p.account.root.Remove(p.name)
}
