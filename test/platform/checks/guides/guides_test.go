package guides

import (
	"os"
	"path/filepath"
	"testing"
)

// TestOlderCheckout has the sums of a checkout with the removed page, and without it. The first
// one is from the code before the removal, so the results of older checkouts stay valid.
func TestOlderCheckout(t *testing.T) {
	repo := t.TempDir()
	for _, name := range []string{"README.md", "docs/magic-containers.md", removed, "templates/check.sh", "templates/sidecar/app.template.jsonc", "templates/sidecar/env.template",
		"templates/standalone/app.template.jsonc", "templates/standalone/env.template", "templates/standalone/external.template.jsonc"} {
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("text of "+name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := func(sum string) {
		t.Helper()
		if got, err := Sum(repo); err != nil || got != sum {
			t.Errorf("got the sum %s (%v), want %s", got, err, sum)
		}
	}
	want("dfac5dd0e3216cd74414c8d85745a427764f1c958c2c167638b485c4f8f823c6")
	if err := os.Remove(filepath.Join(repo, removed)); err != nil {
		t.Fatal(err)
	}
	want("8aac60afb9776cc97235b61fc0c2d348b0dc71897ecc18581ea970236466efa8")
}

func TestInputs(t *testing.T) {
	const prefix = "### A public endpoint for your app\n```sh\nbunny apps endpoints add\n```\n"
	before := prefix + "External connections require TLS. The Magic Containers test for this setting is pending.\n"
	after := prefix + "External connections require TLS. In a [Magic Containers test](test-results.md#access-from-outside), NGINX kept port 80 through a database restart.\n"
	if inputs(before) != inputs(after) {
		t.Fatal("report invalidated the walkthrough")
	}
	if inputs(before) != inputs(prefix+"External connections require TLS.\n") {
		t.Fatal("removing a report invalidated the walkthrough")
	}
	const command = "### Check that it works\n"
	if inputs(command+"Expect a refusal.\n") == inputs(command+"Expect a connection.\n") {
		t.Fatal("ignored a changed check")
	}
	for _, change := range []string{"    bunny apps deploy", "`TLS_AUTO_CERTIFICATE=off`", "```sh\nbunny apps deploy\n```", "## Unknown\nNew requirement", "### Check that it works\nExpect a refusal", "| setting | value |"} {
		if inputs(before) == inputs(before+change+"\n") {
			t.Errorf("ignored %q", change)
		}
	}
}
