// Package collation finds indexes that can have the wrong order, because the
// sort rules of the system are not the ones that built them. It changes
// nothing. Without complete evidence, it refuses.
//
// It compares versions, and does not read the indexes. So it trusts a recorded
// version. Never refresh a version before the repair: this hides the damage.
//
// The default order of each database must be correct, also if no index uses it.
// Postgres cannot record a version later if it has none, so the next start could
// not separate a new and correct index from an old one.
//
// It does not see these uses of the other collations:
//   - values that Postgres computed and stored: generated columns, materialized
//     views, and check constraints;
//   - an expression in an index that compares complete rows or jsonb values.
package collation

import (
	"fmt"
	"slices"
	"strings"
)

// Provider is the origin of the sort rules, as in pg_collation.collprovider.
type Provider string

const (
	Libc    Provider = "c"
	ICU     Provider = "i"
	Builtin Provider = "b"
)

// DefaultOID is the collation that means "the default of the database".
const DefaultOID = 100

// Source is one set of sort rules in one database.
type Source struct {
	Database string
	OID      uint32
	// Name is the name with its schema. The default of a database has none.
	Name     string `json:",omitempty"`
	Provider Provider
	// Collate and Ctype are the names for libc, and Locale is the name for the
	// others.
	Collate, Ctype, Locale string `json:",omitempty"`
	// Recorded is the version that built the data, and Actual is the version of
	// this system. Empty means that Postgres has none.
	Recorded, Actual string
}

// State compares the recorded version with the actual one.
type State string

const (
	// Fixed rules use only character codes, and cannot change.
	Fixed State = "fixed"
	// Same means that the versions are equal.
	Same State = "same"
	// Untracked rules sort by character code, but the system knows the capital
	// letters, and Postgres records no version for this. So an index on
	// lower(name) can be wrong.
	Untracked State = "untracked"
	// Missing means that no version proves the order.
	Missing State = "missing"
	// Changed means that the versions are different.
	Changed State = "changed"
)

// plain tells if Postgres does not ask libc about this locale.
func plain(locale string) bool { return locale == "C" || locale == "POSIX" }

// byCode tells if libc sorts this locale by character code. Postgres uses the
// same rule to decide that a locale has no version.
func byCode(locale string) bool {
	return strings.EqualFold(locale, "C") || strings.EqualFold(locale, "POSIX") || len(locale) > 1 && strings.EqualFold(locale[:2], "C.")
}

// State tells if the order of existing data is still correct.
func (s Source) State() State {
	none := s.Recorded == "" && s.Actual == ""
	switch s.Provider {
	case Libc:
		if none && byCode(s.Collate) {
			if plain(s.Collate) && plain(s.Ctype) {
				return Fixed
			}
			return Untracked
		}
	case Builtin:
		if s.Recorded == "" && slices.Contains([]string{"C", "C.UTF-8", "PG_UNICODE_FAST"}, s.Locale) {
			return Fixed
		}
	case ICU:
	default:
		return Missing
	}
	switch {
	case s.Recorded == "" || s.Actual == "":
		return Missing
	case s.Recorded != s.Actual:
		return Changed
	}
	return Same
}

// Kind is the kind of an object that keeps text in order.
type Kind string

const (
	Index Kind = "index"
	// Partition is a table that is split by text. Rows can be in the wrong part,
	// and REINDEX does not move them.
	Partition Kind = "partition"
)

// Object is an index or a table whose content depends on collations.
type Object struct {
	Name       string
	Kind       Kind
	Collations []uint32
}

// Database is the evidence from one database.
type Database struct {
	Name       string
	Default    Source
	Collations []Source
	Objects    []Object
	// Pristine is the template that nobody can connect to. It has no data of the
	// customer.
	Pristine bool
	// Closed means that the database accepts no connections.
	Closed bool
	// Problem tells why there is no evidence.
	Problem string
}

// firstCustomer is the first number that Postgres gives to an object of a
// customer.
const firstCustomer = 16384

// sameLibc tells if the libc of this system created the database. The creation
// records its version for each language of the system.
func (d Database) sameLibc() bool {
	same := false
	for _, s := range d.Collations {
		if s.Provider == Libc && s.OID < firstCustomer {
			switch s.State() {
			case Same:
				same = true
			case Missing, Changed:
				return false
			}
		}
	}
	return same
}

// Affected is a collation without a proof, and the objects that use it.
type Affected struct {
	Source
	State   State
	Objects []Object
}

// Unproven is a database without complete evidence.
type Unproven struct{ Database, Reason string }

// Verdict tells if others can connect.
type Verdict string

const (
	// Refuse is the empty value, so a decision that nobody made is a refusal.
	Refuse Verdict = ""
	Open   Verdict = "open"
)

// Decision is the answer for all databases of a server.
type Decision struct {
	Verdict Verdict
	// Affected and Unproven are the reasons of a refusal.
	Affected []Affected
	Unproven []Unproven
	// Pending are collations with a wrong version that no object uses. They do
	// not block. But a new index does not change the version, so the next start
	// refuses it.
	Pending []Source
}

// Decide permits connections only if the evidence proves the order of all
// objects.
func Decide(databases []Database) Decision {
	var d Decision
	examined := false
	for _, database := range databases {
		switch {
		case database.Problem != "":
			d.Unproven = append(d.Unproven, Unproven{database.Name, database.Problem})
			continue
		case database.Pristine:
			// Postgres records no version for template 0, on any system.
			continue
		}
		examined = true
		users := map[uint32][]Object{}
		for _, o := range database.Objects {
			for _, collation := range o.Collations {
				users[collation] = append(users[collation], o)
			}
		}
		libc := database.sameLibc()
		for _, s := range append([]Source{database.Default}, database.Collations...) {
			objects := users[s.OID]
			delete(users, s.OID)
			state := s.State()
			switch {
			case state == Fixed || state == Same || state == Untracked && libc:
			case s.OID == DefaultOID || len(objects) > 0:
				d.Affected = append(d.Affected, Affected{s, state, objects})
			case state != Untracked:
				d.Pending = append(d.Pending, s)
			}
		}
		if len(users) > 0 {
			d.Unproven = append(d.Unproven, Unproven{database.Name, fmt.Sprintf("%d collations of its indexes do not exist", len(users))})
		}
	}
	if !examined {
		d.Unproven = append(d.Unproven, Unproven{Reason: "no database gave evidence"})
	}
	if len(d.Affected) == 0 && len(d.Unproven) == 0 {
		d.Verdict = Open
	}
	return d
}
