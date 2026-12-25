package ownership

import (
	"math"
	"strings"
	"testing"
)

var (
	claim4 = Claim{Generation: 4, ID: "four", Holder: "a"}
	claim5 = Claim{Generation: 5, ID: "five", Holder: "a"}
	claim6 = Claim{Generation: 6, ID: "six", Holder: "b"}
	held5  = Record{Format: 1, Phase: Held, Claim: claim5}
	free5  = Record{Format: 1, Phase: Released, Claim: claim5}
)

func TestDecide(t *testing.T) {
	first := Claim{Generation: 1, ID: "one"}
	stopped := Marker{Base: claim5, Clean: true}
	ran := Marker{Base: claim4, Clean: true, Next: claim5}
	ended := Proof{Claim: claim5, Ended: true}
	same := Proof{Claim: claim5, Ended: true, SameVolume: true}
	last := Claim{Generation: math.MaxUint64, ID: "last"}

	for name, c := range map[string]struct {
		in     Facts
		action Action
		reason Reason
	}{
		// No record.
		"new place":                      {Facts{Reading: Absent, Volume: VolumeEmpty, Place: PlaceUnused}, CreateFirst, NoReason},
		"new place, first try stopped":   {Facts{Reading: Absent, Volume: VolumeEmpty, Place: PlaceUnused, Marker: Marker{Next: first}}, CreateFirst, NoReason},
		"new place, backups not known":   {Facts{Reading: Absent, Volume: VolumeEmpty}, Refuse, PlaceNotUnused},
		"no record, but backups":         {Facts{Reading: Absent, Volume: VolumeEmpty, Place: PlaceUsed}, Refuse, PlaceNotUnused},
		"no record, data without marker": {Facts{Reading: Absent, Volume: VolumeData, Place: PlaceUnused}, Refuse, NotAdopted},
		"record lost":                    {Facts{Reading: Absent, Volume: VolumeData, Place: PlaceUnused, Marker: stopped}, Refuse, RecordLost},
		"record lost after first run":    {Facts{Reading: Absent, Volume: VolumeData, Place: PlaceUnused, Marker: Marker{Next: first}}, Refuse, RecordLost},
		"record lost, empty volume":      {Facts{Reading: Absent, Volume: VolumeEmpty, Place: PlaceUnused, Marker: stopped}, Refuse, RecordLost},

		// Clean release.
		"clean restart":                    {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: stopped}, Succeed, NoReason},
		"clean restart, last try stopped":  {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: Marker{Base: claim5, Clean: true, Next: claim6}}, Succeed, NoReason},
		"new volume after release":         {Facts{Reading: Found, Record: free5, Volume: VolumeEmpty}, Succeed, NoReason},
		"empty volume with its marker":     {Facts{Reading: Found, Record: free5, Volume: VolumeEmpty, Marker: stopped}, Succeed, NoReason},
		"empty volume that lost a race":    {Facts{Reading: Found, Record: free5, Volume: VolumeEmpty, Marker: Marker{Base: claim4, Clean: true, Next: Claim{Generation: 5, ID: "loser"}}}, Succeed, NoReason},
		"copy made while the owner ran":    {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: ran}, Refuse, UncleanEnd},
		"base without a clean end":         {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: Marker{Base: claim5}}, Refuse, UncleanEnd},
		"old volume after a new owner":     {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: Marker{Base: claim4, Clean: true}}, Refuse, VolumeStale},
		"volume from the future":           {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: Marker{Base: claim6, Clean: true}}, Refuse, VolumeStale},
		"same generation, other claim":     {Facts{Reading: Found, Record: free5, Volume: VolumeData, Marker: Marker{Base: Claim{Generation: 5, ID: "x"}, Clean: true}}, Refuse, VolumeStale},
		"data without marker":              {Facts{Reading: Found, Record: free5, Volume: VolumeData}, Refuse, VolumeNotMarked},
		"no generation left after release": {Facts{Reading: Found, Record: Record{1, Released, last}, Volume: VolumeEmpty}, Refuse, GenerationsUsed},

		// Held, without a proof of the platform.
		"second instance":                {Facts{Reading: Found, Record: held5, Volume: VolumeEmpty}, Refuse, HeldByOther},
		"restart after a crash, or copy": {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: ran}, Refuse, UncleanEnd},
		"clean stop that S3 did not get": {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: stopped}, Refuse, StopNotPublished},
		"old volume while an owner runs": {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: Marker{Base: claim4, Clean: true}}, Refuse, HeldByOther},
		"proof without end":              {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: ran, Proof: Proof{Claim: claim5, SameVolume: true}}, Refuse, UncleanEnd},
		"proof for a different claim":    {Facts{Reading: Found, Record: held5, Volume: VolumeEmpty, Proof: Proof{Claim: claim4, Ended: true, SameVolume: true}}, Refuse, HeldByOther},

		// Held, with a proof of the platform.
		"ended, new volume":                      {Facts{Reading: Found, Record: held5, Volume: VolumeEmpty, Proof: ended}, Succeed, NoReason},
		"ended, same volume":                     {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: ran, Proof: same}, Succeed, NoReason},
		"ended, last try stopped":                {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: Marker{Base: claim5, Next: claim6}, Proof: same}, Succeed, NoReason},
		"ended, volume can be a copy":            {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: ran, Proof: ended}, Refuse, VolumeNotProven},
		"ended, old volume":                      {Facts{Reading: Found, Record: held5, Volume: VolumeData, Marker: Marker{Base: claim4, Clean: true}, Proof: same}, Refuse, VolumeStale},
		"ended, empty volume with an old marker": {Facts{Reading: Found, Record: held5, Volume: VolumeEmpty, Marker: Marker{Base: claim4, Clean: true}, Proof: ended}, Succeed, NoReason},
		"ended, data without marker":             {Facts{Reading: Found, Record: held5, Volume: VolumeData, Proof: same}, Refuse, VolumeNotMarked},
		"ended, but no generation left":          {Facts{Reading: Found, Record: Record{1, Held, last}, Volume: VolumeEmpty, Proof: Proof{Claim: last, Ended: true}}, Refuse, GenerationsUsed},

		// Not known.
		"nothing is known":        {Facts{}, Refuse, VolumeNotKnown},
		"volume not known":        {Facts{Reading: Found, Record: free5, Marker: stopped}, Refuse, VolumeNotKnown},
		"new kind of volume":      {Facts{Reading: Found, Record: free5, Volume: 99, Marker: stopped}, Refuse, VolumeNotKnown},
		"record not known":        {Facts{Volume: VolumeData, Marker: stopped}, Refuse, RecordUnknown},
		"new kind of reading":     {Facts{Reading: 99, Record: free5, Volume: VolumeData, Marker: stopped}, Refuse, RecordUnknown},
		"record not valid":        {Facts{Reading: Found, Volume: VolumeEmpty}, Refuse, RecordInvalid},
		"new kind of phase":       {Facts{Reading: Found, Record: Record{1, "paused", claim5}, Volume: VolumeEmpty}, Refuse, RecordInvalid},
		"new format":              {Facts{Reading: Found, Record: Record{2, Released, claim5}, Volume: VolumeEmpty}, Refuse, RecordInvalid},
		"marker with half claim":  {Facts{Reading: Found, Record: free5, Volume: VolumeEmpty, Marker: Marker{Base: Claim{Generation: 5}}}, Refuse, MarkerInvalid},
		"clean marker of nothing": {Facts{Reading: Found, Record: free5, Volume: VolumeEmpty, Marker: Marker{Clean: true}}, Refuse, MarkerInvalid},
	} {
		action, reason := Decide(c.in)
		if action != c.action || reason != c.reason {
			t.Errorf("%s: %v %q, want %v %q", name, action, reason, c.action, c.reason)
		}
	}
}

// TestOnlyProofGivesOwnership goes through all facts. The conditions here are
// the policy, in different words than the code.
func TestOnlyProofGivesOwnership(t *testing.T) {
	claims := []Claim{{}, claim4, claim5, claim6, {Generation: 5, ID: "other"}, {Generation: 1, ID: "one"}}
	granted, all := 0, 0
	for _, reading := range []ReadState{ReadUnknown, Found, Absent, 99} {
		for _, record := range []Record{{}, held5, free5, {1, "paused", claim5}, {2, Released, claim5}} {
			for volume := VolumeUnknown; volume <= VolumeData+1; volume++ {
				for place := PlaceUnknown; place <= PlaceUsed+1; place++ {
					for _, base := range claims {
						for _, next := range claims {
							for _, about := range []Claim{{}, claim4, claim5} {
								for bits := range 8 {
									f := Facts{reading, record, volume, place, Marker{base, bits&1 != 0, next}, Proof{about, bits&2 != 0, bits&4 != 0}}
									action, reason := Decide(f)
									all++
									if (action == Refuse) != (reason != NoReason) {
										t.Fatalf("%+v: %v with the reason %q", f, action, reason)
									}
									if action == Refuse {
										continue
									}
									granted++
									if action == CreateFirst {
										if reading != Absent || volume != VolumeEmpty || place != PlaceUnused {
											t.Fatalf("%+v: created", f)
										}
										continue
									}
									released := record == free5
									ended := record == held5 && f.Proof.Ended && about == claim5
									if reading != Found || !released && !ended {
										t.Fatalf("%+v: a new owner without a release or a proof", f)
									}
									if volume == VolumeData && released && !(base == claim5 && f.Marker.Clean) {
										t.Fatalf("%+v: data that is not the released data", f)
									}
									if volume == VolumeData && ended && !(f.Proof.SameVolume && (base == claim5 || next == claim5)) {
										t.Fatalf("%+v: data that can be a copy", f)
									}
									if volume != VolumeData && volume != VolumeEmpty {
										t.Fatalf("%+v: unknown volume", f)
									}
								}
							}
						}
					}
				}
			}
		}
	}
	if granted == 0 {
		t.Errorf("none of %d facts gives ownership, so this test proves nothing", all)
	}
}

func TestReasonsHaveText(t *testing.T) {
	seen := map[string]Reason{}
	for r := RecordUnknown; r <= Uncertain; r++ {
		if other, double := seen[r.String()]; r.String() == "" || double {
			t.Errorf("reason %d has the text %q, like reason %d", r, r, other)
		}
		seen[r.String()] = r
	}
	if Reason(99).String() == "" || Reason(-1).String() == "" {
		t.Error("a new reason has no text")
	}
}

func TestRecordFormat(t *testing.T) {
	for _, r := range []Record{held5, free5, {1, Held, Claim{Generation: math.MaxUint64, ID: "x"}}} {
		if got, err := decode(encode(r)); err != nil || got != r {
			t.Errorf("%+v: %+v, %v", r, got, err)
		}
	}
	const good = `{"format":1,"phase":"held","claim":{"generation":5,"id":"five","holder":"a"}}`
	if got, err := decode([]byte(good)); err != nil || got != held5 {
		t.Errorf("the format changed: %+v, %v", got, err)
	}
	for name, body := range map[string]string{
		"empty":            "",
		"cut":              good[:len(good)-1],
		"two records":      good + good,
		"rest":             good + "x",
		"new field":        strings.Replace(good, `"format"`, `"until":9,"format"`, 1),
		"new format":       strings.Replace(good, `"format":1`, `"format":2`, 1),
		"new phase":        strings.Replace(good, "held", "paused", 1),
		"generation zero":  strings.Replace(good, `:5`, `:0`, 1),
		"generation minus": strings.Replace(good, `:5`, `:-5`, 1),
		"no id":            strings.Replace(good, "five", "", 1),
		"long id":          strings.Replace(good, "five", strings.Repeat("a", maxText+1), 1),
		"too large":        good + strings.Repeat(" ", maxRecord),
		"null":             "null",
		"list":             "[" + good + "]",
	} {
		if got, err := decode([]byte(body)); err == nil {
			t.Errorf("%s: accepted as %+v", name, got)
		}
	}
}
