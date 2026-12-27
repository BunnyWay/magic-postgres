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
			f.mu.Lock()
			now := f.asks && !refused && address == public+":5432"
			refused = refused || now
			f.mu.Unlock()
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
	for _, is := range []Case{"", Staging, Domain, Production, NoPort80, Renewal} {
		folder, file := "tls-"+string(is), ACMEResultFile
		if is == "" {
			folder, file = "tls", ResultFile
		}
		t.Run(folder, func(t *testing.T) {
			t.Parallel()
			var d *Driver
			if is == "" {
				f := newFake()
				d = driver(f)
				helper(t, f, d, second, nil)
			} else {
				var f *acmeFake
				f, d = newACME(t, is, "")
				sameLooks(f, d)
			}
			if _, err := d.Run(t.Context(), root(t), spec(t)); err != nil {
				t.Fatal(err)
			}
			got, want := fieldsOf(t, filepath.Join(d.dir, file)), map[string][]string{}
			var steps []string
			for entry, names := range got {
				if strings.HasPrefix(entry, "passed_steps.") {
					steps = append(steps, names...)
				}
			}
			for entry, names := range live[folder] {
				want[entry] = strings.Fields(names)
			}
			want[""] = append(want[""], "ledger.config.region") // The recorded runs did not select a region.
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
