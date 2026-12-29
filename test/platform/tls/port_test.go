package tls

import (
	"strings"
	"testing"
)

func TestPort6432(t *testing.T) {
	for fault, want := range map[string]string{
		"":                   "",
		"open default":       "a server answers",
		"public listener":    "does not limit PostgreSQL",
		"refuse listed":      "refuses the listed client",
		"list has no effect": "THE DOOR IS OPEN",
	} {
		t.Run("case "+fault, func(t *testing.T) {
			f, d := flow(t, Port6432)
			f.Fault = fault
			s, err := d.Run(t.Context(), root(t), spec(t))
			clean(t, f, d)
			if s.Cleanup != "complete" || s.Endpoint != endRemoved || sent(f.Calls, "apps deploy") != 1 {
				t.Fatalf("cleanup %q, endpoint %q, error %v", s.Cleanup, s.Endpoint, err)
			}
			if want != "" {
				if err == nil || !strings.Contains(err.Error(), want) || s.Result != Fail {
					t.Fatalf("want %q, got %s, %v", want, s.Result, err)
				}
				return
			}
			if err != nil || s.Result != Pass || s.Case != Port6432 || s.DefaultClosed != "proven" || s.Listed != "proven" || s.Denial != "proven" || f.logins != 1 {
				t.Fatalf("%+v %v", s, err)
			}
		})
	}
}
