package collation

import (
	"strings"
	"testing"
)

func TestState(t *testing.T) {
	for _, c := range []struct {
		name string
		s    Source
		want State
	}{
		{"Alpine: no recorded version", Source{Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Actual: "2.41"}, Missing},
		{"Alpine on Alpine: no version at all", Source{Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8"}, Missing},
		{"the system has no version", Source{Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Recorded: "2.41"}, Missing},
		{"Debian 13 on Debian 13", Source{Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Recorded: "2.41", Actual: "2.41"}, Same},
		{"Debian 12 on Debian 13", Source{Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Recorded: "2.36", Actual: "2.41"}, Changed},
		{"libc C", Source{Provider: Libc, Collate: "C", Ctype: "C"}, Fixed},
		{"libc POSIX", Source{Provider: Libc, Collate: "POSIX", Ctype: "POSIX"}, Fixed},
		{"libc C.UTF-8", Source{Provider: Libc, Collate: "C.UTF-8", Ctype: "C.UTF-8"}, Untracked},
		{"libc C with the letters of C.UTF-8", Source{Provider: Libc, Collate: "C", Ctype: "C.UTF-8"}, Untracked},
		{"a name that only starts with C", Source{Provider: Libc, Collate: "Cs_CZ", Ctype: "Cs_CZ"}, Missing},
		{"libc C with a strange version", Source{Provider: Libc, Collate: "C", Ctype: "C", Recorded: "1"}, Missing},
		{"libc C with the letters of a language", Source{Provider: Libc, Collate: "C", Ctype: "en_US.utf8"}, Untracked},
		{"builtin", Source{Provider: Builtin, Locale: "C.UTF-8", Recorded: "1", Actual: "1"}, Same},
		{"builtin without a record", Source{Provider: Builtin, Locale: "C.UTF-8", Actual: "1"}, Fixed},
		{"builtin that changed", Source{Provider: Builtin, Locale: "C.UTF-8", Recorded: "1", Actual: "2"}, Changed},
		{"builtin with an unknown name", Source{Provider: Builtin, Locale: "NEW", Actual: "1"}, Missing},
		{"ICU", Source{Provider: ICU, Locale: "sv", Recorded: "153.128", Actual: "153.128"}, Same},
		{"ICU that changed", Source{Provider: ICU, Locale: "sv", Recorded: "153.136", Actual: "153.128"}, Changed},
		{"ICU without a record", Source{Provider: ICU, Locale: "sv", Actual: "153.128"}, Missing},
		{"ICU with the name C", Source{Provider: ICU, Collate: "C", Ctype: "C", Locale: "C"}, Missing},
		{"unknown provider", Source{Provider: "x", Recorded: "1", Actual: "1"}, Missing},
		{"nothing", Source{}, Missing},
	} {
		if got := c.s.State(); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// database has a default collation from Alpine, and one ICU collation that is
// different here.
func database(objects ...Object) Database {
	return Database{
		Name:    "shop",
		Default: Source{Database: "shop", OID: DefaultOID, Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Actual: "2.41"},
		Collations: []Source{
			{Database: "shop", OID: 950, Name: "C", Provider: Libc, Collate: "C", Ctype: "C"},
			{Database: "shop", OID: 13179, Name: "sv-x-icu", Provider: ICU, Locale: "sv", Recorded: "153.136", Actual: "153.128"},
		},
		Objects: objects,
	}
}

func TestDecide(t *testing.T) {
	index := func(collations ...uint32) Object { return Object{Name: "a", Kind: Index, Collations: collations} }
	// with gives the default of the database a proof.
	with := func(objects ...Object) Database {
		d := database(objects...)
		d.Default.Recorded = "2.41"
		return d
	}
	// letters sorts by code, but the capital letters come from libc.
	letters := func(libc string, objects ...Object) Database {
		d := database(objects...)
		d.Default.Collate, d.Default.Ctype, d.Default.Actual = "C.UTF-8", "C.UTF-8", ""
		if libc != "" {
			d.Collations = append(d.Collations, Source{Database: "shop", OID: 12397, Name: "en_US.utf8", Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Recorded: libc, Actual: "2.41"})
		}
		return d
	}
	own := letters("")
	own.Collations = append(own.Collations, Source{Database: "shop", OID: 20000, Name: "own", Provider: Libc, Collate: "en_US.utf8", Ctype: "en_US.utf8", Recorded: "2.41", Actual: "2.41"})
	unread := Database{Name: "closed", Default: with().Default, Closed: true, Problem: "it accepts no connections"}
	template := Database{Name: "template0", Default: database().Default, Pristine: true}

	for _, c := range []struct {
		name                        string
		in                          []Database
		want                        Verdict
		affected, pending, unproven int
	}{
		{name: "no evidence", want: Refuse, unproven: 1},
		{name: "only templates", in: []Database{template}, want: Refuse, unproven: 1},
		{name: "no index", in: []Database{with(), template}, want: Open, pending: 1},
		{name: "default without a version, and no index", in: []Database{database()}, want: Refuse, affected: 1, pending: 1},
		{name: "the same in a second database", in: []Database{with(), database()}, want: Refuse, affected: 1, pending: 2},
		{name: "index with C", in: []Database{with(index(950))}, want: Open, pending: 1},
		{name: "index with the default", in: []Database{with(index(DefaultOID))}, want: Open, pending: 1},
		{name: "index with ICU", in: []Database{with(index(13179))}, want: Refuse, affected: 1},
		{name: "index with both", in: []Database{database(index(DefaultOID, 13179))}, want: Refuse, affected: 2},
		{name: "unknown collation", in: []Database{with(index(7))}, want: Refuse, pending: 1, unproven: 1},
		{name: "no connection", in: []Database{with(), unread}, want: Refuse, pending: 1, unproven: 1},
		{name: "letters of the same libc", in: []Database{letters("2.41", index(DefaultOID))}, want: Open, pending: 1},
		{name: "letters of a different libc", in: []Database{letters("2.36")}, want: Refuse, affected: 1, pending: 2},
		{name: "letters of an unknown libc", in: []Database{letters("")}, want: Refuse, affected: 1, pending: 1},
		{name: "letters, and a version from the customer", in: []Database{own}, want: Refuse, affected: 1, pending: 1},
	} {
		d := Decide(c.in)
		if d.Verdict != c.want || len(d.Affected) != c.affected || len(d.Pending) != c.pending || len(d.Unproven) != c.unproven {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

func TestZeroDecisionRefuses(t *testing.T) {
	if (Decision{}).Verdict != Refuse {
		t.Error("an empty decision opens the database")
	}
}

func TestRead(t *testing.T) {
	d := Database{Name: "shop", Closed: true, Problem: "it accepts no connections"}
	d.Read(`{"Readable": true, "Objects": null, "Collations": [{"OID": 950, "Name": "C", "Provider": "c", "Collate": "C", "Ctype": "C"}]}`)
	if d.Problem != "" || len(d.Collations) != 1 || d.Collations[0].Database != "shop" || d.Collations[0].State() != Fixed {
		t.Errorf("%+v", d)
	}
	for _, answer := range []string{"", "{", "{}", `{"Readable": true, "Collations": null}`, `{"Readable": false, "Collations": [{"OID": 950}]}`} {
		if d.Read(answer); d.Problem == "" {
			t.Errorf("%q is evidence", answer)
		}
	}
}

// The single-user mode reads one line for each statement.
func TestAlone(t *testing.T) {
	for _, statement := range Alone() {
		if strings.ContainsAny(statement, "\n\t") || strings.Contains(statement, "--") {
			t.Errorf("not one line: %s", statement)
		}
	}
}
