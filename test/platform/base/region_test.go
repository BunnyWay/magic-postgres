package base

import (
	"strings"
	"testing"
)

func TestProves(t *testing.T) {
	const pl = `{"regionSettings":{"allowedRegionIds":["PL"],"requiredRegionIds":["PL"]},"overview":{"regions":[{"region":"PL","pods":[{"name":"pod-1"}]}]}}`
	for _, x := range []struct{ name, old, new, pod, want string }{
		{"in the region", "", "", "pod-1", ""},
		{"without a pod", `{"name":"pod-1"}`, "", "", ""},
		{"an empty different region", `"regions":[`, `"regions":[{"region":"DE","pods":[]},`, "pod-1", ""},
		{"no answer", pl, "", "", "does not name the region of the app"},
		{"no settings", "regionSettings", "other", "", "does not name the region of the app"},
		{"no required region", `"requiredRegionIds":["PL"]`, `"requiredRegionIds":[]`, "", "does not name the region of the app"},
		{"one more permitted region", `"allowedRegionIds":["PL"`, `"allowedRegionIds":["PL","DE"`, "pod-1", "can run in a different region than PL"},
		{"a different required region", `"requiredRegionIds":["PL"`, `"requiredRegionIds":["DE"`, "pod-1", "can run in a different region than PL"},
		{"a pod in a different region", `"regions":[`, `"regions":[{"region":"DE","pods":[{"name":"pod-2"}]},`, "pod-1", "runs in a different region than PL"},
		{"the pod is missing", "", "", "pod-2", "does not name the region of the pod"},
	} {
		show := pl
		if x.old != "" {
			show = strings.Replace(pl, x.old, x.new, 1)
		}
		err := Place("PL").Proves([]byte(show), x.pod)
		if (err == nil) != (x.want == "") || err != nil && !strings.Contains(err.Error(), x.want) {
			t.Errorf("%s: %v", x.name, err)
		}
	}
	if Place("").Holds([]Instance{{"DE"}}) != nil || Place("PL").Holds(nil) != nil || Place("PL").Holds([]Instance{{"PL"}, {"DE"}}) == nil {
		t.Error("Holds")
	}
}
