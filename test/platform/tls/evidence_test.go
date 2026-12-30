package tls

import (
	"context"
	"encoding/json/v2"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// fields adds the names of all fields of doc to all, without the values. Each entry of a list has
// its own key: its name, or its number.
func fields(all map[string][]string, entry, field string, doc any) {
	switch d := doc.(type) {
	case map[string]any:
		for name, value := range d {
			fields(all, entry, strings.TrimPrefix(field+"."+name, "."), value)
		}
		if len(d) > 0 {
			return
		}
	case []any:
		for i, value := range d {
			if object, ok := value.(map[string]any); ok {
				name, ok := object["name"].(string)
				if !ok {
					name = strconv.Itoa(i)
				}
				fields(all, strings.TrimPrefix(entry+"."+field+"."+name, "."), "", value)
			}
		}
	}
	all[entry] = append(all[entry], field)
}

func fieldsOf(t *testing.T, path string) map[string][]string {
	t.Helper()
	text, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(text, &doc); err != nil {
		t.Fatal(err)
	}
	all := map[string][]string{}
	fields(all, "", "", doc)
	return all
}

// savedFields returns the fields of the only file with this name in the folders of root.
func savedFields(t *testing.T, root, file string) map[string][]string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(root, "*", file))
	if err != nil || len(found) != 1 {
		t.Fatalf("%d files %s, %v", len(found), file, err)
	}
	return fieldsOf(t, found[0])
}

// absent reports each field of want that got does not have.
func absent(t *testing.T, problem string, want, got map[string][]string) {
	t.Helper()
	for entry, names := range want {
		for _, name := range names {
			if !slices.Contains(got[entry], name) {
				t.Errorf("%s: %q in %q", problem, name, entry)
			}
		}
	}
}

// sameLooks gives a case the looks of its live run. The names of these facts tell what the server
// did at the moment of a look.
func sameLooks(f *acmeFake, d *Driver) {
	switch d.Case {
	case Staging, Domain, Renewal: // The new container does not answer at the first look.
		dial, refused := d.Dial, false
		d.Dial = func(ctx context.Context, network, address string) (net.Conn, error) {
			f.Mu.Lock()
			now := f.asks && !refused && address == public+":5432"
			refused = refused || now
			f.Mu.Unlock()
			if now {
				return nil, &net.OpError{Op: "dial", Net: network, Err: syscall.ECONNREFUSED}
			}
			return dial(ctx, network, address)
		}
	case Production: // The certificate arrives between the two connections of one look.
		f.looks = 1
	}
}

// TestEvidence compares the fields of each good result with a live run. testdata/fields.json has all
// names. The live list reads its stand-in for this evidence, but that has only some fields.
func TestEvidence(t *testing.T) {
	text, err := os.ReadFile("testdata/fields.json")
	if err != nil {
		t.Fatal(err)
	}
	var live map[string]map[string]string
	if err := json.Unmarshal(text, &live); err != nil {
		t.Fatal(err)
	}
	// The empty case is the run of the own certificate.
	for _, is := range []Case{"", Port6432, Staging, Domain, Production, NoPort80, Web, Renewal} {
		folder, file := "tls-"+string(is), ACMEResultFile
		switch is {
		case "":
			folder, file = "tls", ResultFile
		case Port6432:
			file = ResultFile
		}
		t.Run(folder, func(t *testing.T) {
			t.Parallel()
			var d *Driver
			if file == ResultFile {
				_, d = flow(t, is)
			} else {
				var f *acmeFake
				f, d = newACME(t, is, "")
				sameLooks(f, d)
			}
			dir := root(t)
			if _, err := d.Run(t.Context(), dir, spec(t)); err != nil {
				t.Fatal(err)
			}
			got, want := savedFields(t, dir, file), map[string][]string{}
			var steps []string
			for entry, names := range got {
				if strings.HasPrefix(entry, "passed_steps.") {
					steps = append(steps, names...)
				}
			}
			for entry, names := range live[folder] {
				want[entry] = strings.Fields(names)
			}
			want[""] = append(want[""], "ledger.config.region") // Most recorded runs did not select a region.
			if is == Renewal {
				want[""] = append(want[""], "authority.config.region")
			}
			absent(t, "missing", want, got)
			absent(t, "extra", got, want)
			// The list searches in all steps, so its evidence has one step without a name.
			got["passed_steps.0"] = steps
			absent(t, "missing for the live list", fieldsOf(t, filepath.Join("../live/testdata", folder, filepath.Base(file))), got)
		})
	}
}

// longFields has the names of the evidence of the case production-renewal. No live run gave them:
// they come from Summary, long, and the steps of this tool. A good run of 4 days must save exactly
// these names.
var longFields = map[string]string{
	"": "case class cleanup denial_from_second_computer ended_at endpoint_end image missing_inputs not_proven passed_steps result source_ip_preserved " +
		"ledger.run ledger.class ledger.began ledger.started ledger.closed ledger.app.kind ledger.app.name ledger.app.state ledger.app.id ledger.app.volume ledger.app.pod ledger.app.began " +
		"ledger.config.track ledger.config.profile ledger.config.image ledger.config.registry ledger.config.region ledger.config.minutes ledger.config.allowance_usd " +
		"log_counts.state log_counts.access_open_mp605 log_counts.access_closed_mp606 log_counts.refused_by_list_or_without_tls log_counts.wrong_password " +
		"renewal.first_certificate_at renewal.renewed_at renewal.limit renewal.failed_requests renewal.looks renewal.failed_looks renewal.address_of_client_changed_at",
	"renewal.failed_requests.0":                     "at reason",
	"passed_steps.Deploy the app with its endpoint": "",
	"passed_steps.The certificate arrives without a TLS setting": "facts.issuer facts.fingerprint facts.valid_hours facts.renewal_not_before facts.first_certificate_seconds facts.failed_requests " +
		"facts.port_80_answered facts.login_with_self_signed facts.postgres_start_at_first_login facts.looks_asks-password_with_self_signed facts.looks_asks-password_with_authority",
	"passed_steps.Postgres did not stop for the certificate, and port 80 is closed again":    "facts.system_id facts.port_80_outside facts.port_80_inside",
	"passed_steps.Log in with verify-full and the password":                                  "facts.system_id facts.tls facts.address_seen_by_server facts.postgres_start",
	"passed_steps.The client refuses a different authority and a different name":             "",
	"passed_steps.Wait until the image renews the certificate by itself":                     "facts.looks facts.failed_looks",
	"passed_steps.A client with verify-full gets a different certificate with a later start": "facts.issuer facts.fingerprint facts.valid_hours facts.renewal_not_before",
	"passed_steps.Postgres did not stop for the renewal, and port 80 is closed again":        "facts.port_80_inside facts.port_80_outside facts.postgres_start",
	"passed_steps.Log in with verify-full and the password after the renewal":                "facts.system_id facts.tls facts.address_seen_by_server facts.postgres_start",
}

// TestLongEvidence compares the saved fields of the case production-renewal with longFields. The
// authority of the test signs both certificates. The address of the client changes for one look,
// because its field is only then in the result.
func TestLongEvidence(t *testing.T) {
	t.Parallel()
	f, d := newLong(t)
	f.atWait = func(look int) {
		f.source = first
		if look == 2 {
			f.source = moved
		}
	}
	dir := root(t)
	if _, err := d.Run(t.Context(), dir, spec(t)); err != nil {
		t.Fatal(err)
	}
	got, want := savedFields(t, dir, ACMEResultFile), map[string][]string{}
	for entry, names := range longFields {
		if want[entry] = strings.Fields(names); strings.HasPrefix(entry, "passed_steps.") {
			want[entry] = append(want[entry], "name", "ended_at", "seconds")
		}
	}
	absent(t, "missing", want, got)
	absent(t, "extra", got, want)
}
