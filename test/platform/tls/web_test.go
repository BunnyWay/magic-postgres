package tls

import (
	"strings"
	"testing"

	"github.com/BunnyWay/magic-postgres/test/platform"
)

func TestWeb(t *testing.T) {
	regions := platform.Regions
	for _, region := range regions {
		t.Run(region.Apps.Code(), func(t *testing.T) {
			t.Cleanup(func() { platform.Regions = regions })
			platform.Regions = []platform.Region{region}
			f, d := newACME(t, Web, "")
			s, err := d.Run(t.Context(), root(t), spec(t))
			clean(t, f.fake, d)
			if err != nil || s.Result != Pass || s.Case != Web || s.Cleanup != "complete" || s.Endpoint != endRemoved {
				t.Fatalf("%s, cleanup %q, endpoint %q, error %v", s.Result, s.Cleanup, s.Endpoint, err)
			}
			if s.Ledger.Config.Region != region.Apps || f.open.Region != region.Apps.Code() {
				t.Errorf("app in %s, result in %s", f.open.Region, s.Ledger.Config.Region)
			}
			if sent(f.Calls, "apps deploy") != 1 || f.open.ports != "5432→5432, 80→80" {
				t.Error("the test needs one deployment with both public ports")
			}
			if f.logins != 4 || sent(f.Calls, "apps restart") != 2 || f.open.env()["TLS_CERTIFICATE"] == "" {
				t.Error("each certificate needs a login before and after a restart")
			}
			if len(s.Passed) != 5 || s.Passed[2].Facts["self_signed_restart"] != Pass || s.Passed[4].Facts["supplied_restart"] != Pass {
				t.Error("the result lacks proof of both restarts")
			}
		})
	}
	for fault, want := range map[string]string{
		"challenge listener": "different answer for /.well-known/acme-challenge/",
		"silent log":         "does not confirm MP615",
		"request":            "the log shows MP611",
		"renewal":            "the log shows MP608",
		"MP612":              "the log shows MP612",
		"plain works":        "the outcome is asks-password",
		"lost port":          "does not answer on port 80",
		"new request":        "contacts an authority",
	} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			f, d := newACME(t, Web, fault)
			s, err := d.Run(t.Context(), root(t), spec(t))
			clean(t, f.fake, d)
			if s.Cleanup != "complete" || s.Endpoint != endRemoved || sent(f.Calls, "apps deploy") != 1 {
				t.Fatalf("cleanup %q, endpoint %q, error %v", s.Cleanup, s.Endpoint, err)
			}
			if err == nil || !strings.Contains(err.Error(), want) || s.Result != Fail {
				t.Fatalf("want %q, got %s, %v", want, s.Result, err)
			}
		})
	}
}
