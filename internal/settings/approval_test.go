package settings

import (
	"slices"
	"strings"
	"testing"
)

const approval = "app-1/shop/ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// TestApprovalWithOthers has an approval with other settings. Each restore needs
// one, so it goes with a source and a moment too.
func TestApprovalWithOthers(t *testing.T) {
	for name, c := range map[string]struct {
		env     []string
		problem string
	}{
		"with S3":        {s3, ""},
		"without S3":     {nil, "RESTORE_APPROVAL needs the S3 settings"},
		"with a source":  {append(slices.Clone(s3), "RESTORE_FROM=other"), ""},
		"with a moment":  {append(slices.Clone(s3), "RESTORE_TO=2020-01-01T10:00:00Z"), ""},
		"automatic off":  {append(slices.Clone(s3), "AUTO_RESTORE=off"), ""},
		"a second value": {append(slices.Clone(s3), "RESTORE_APPROVAL_FILE=/x"), "must not both have a value"},
	} {
		v, problems, _ := Load(append(slices.Clone(c.env), "RESTORE_APPROVAL="+approval))
		text := strings.Join(problems, "\n")
		if (text == "") != (c.problem == "") || !strings.Contains(text, c.problem) {
			t.Errorf("%s: %q", name, text)
		}
		if c.problem == "" && (v.Get(RestoreApproval) != approval || !slices.Contains(v.NotReady(), RestoreApproval)) {
			t.Errorf("%s: %q, not ready %v", name, v.Get(RestoreApproval), v.NotReady())
		}
	}
	// A wrong value stops the start, and is not in the problem.
	_, problems, _ := Load(append(slices.Clone(s3), "RESTORE_APPROVAL=do-not-print"))
	if text := strings.Join(problems, "\n"); len(problems) != 1 || !strings.Contains(text, "MP416") || strings.Contains(text, "do-not-print") {
		t.Errorf("%q", text)
	}
}

// TestApp accepts only the one name that the platform gives. Nothing replaces it.
func TestApp(t *testing.T) {
	for name, c := range map[string]struct {
		env  []string
		want string
	}{
		"platform":   {[]string{"BUNNYNET_MC_APPID=app-1", "BUNNYNET_MC_PODID=pod-1"}, "app-1"},
		"none":       {[]string{"BUNNYNET_MC_PODID=pod-1", "HOSTNAME=app-1", "BACKUP_NAME=shop"}, ""},
		"empty":      {[]string{"BUNNYNET_MC_APPID="}, ""},
		"two":        {[]string{"BUNNYNET_MC_APPID=app-1", "BUNNYNET_MC_APPID=app-2"}, ""},
		"wrong":      {[]string{"BUNNYNET_MC_APPID=../app"}, ""},
		"other name": {[]string{"BUNNYNET_MC_APPID_OLD=app-1", "bunnynet_mc_appid=app-1"}, ""},
	} {
		if got := App(c.env); got != c.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}
