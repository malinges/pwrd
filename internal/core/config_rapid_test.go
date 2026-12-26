// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"testing"

	"pgregory.net/rapid"
)

// sourceDistance restates the design's precedence rule independently of
// chain: a table for the source itself is closest, then the charger table
// for both chargers, then the table with no source. Source 0 has no source:
// only that last table applies.
func sourceDistance(scope SourceScope, s Source) (int, bool) {
	switch {
	case scope == DefaultSource:
		return 2, true
	case s == 0:
		return 0, false
	case scope == OnBattery && s == Battery, scope == OnUSBC && s == USBC, scope == OnSlimTip && s == SlimTip:
		return 0, true
	case scope == OnCharger && (s == USBC || s == SlimTip):
		return 1, true
	}
	return 0, false
}

// refPick picks the applicable table of lowest rank that sets the field:
// closer source first, then the profile's own table before the default one.
func refPick[T any](tables map[TableKey]CPUPatch, p Profile, s Source, field func(CPUPatch) *T) (T, TableKey) {
	var best TableKey
	var bestV *T
	bestRank := 1000
	for k, patch := range tables {
		dist, ok := sourceDistance(k.Source, s)
		if !ok || (k.Profile != DefaultProfile && k.Profile != ForProfile(p)) || field(patch) == nil {
			continue
		}
		rank := dist * 10
		if k.Profile == DefaultProfile {
			rank++
		}
		if rank < bestRank {
			bestRank, best, bestV = rank, k, field(patch)
		}
	}
	return *bestV, best
}

func refResolve(user map[TableKey]CPUPatch, p Profile, s Source) Resolved {
	var r Resolved
	r.CPU.Governor, r.Origins.Governor = refPick(user, p, s, func(p CPUPatch) *Governor { return p.Governor })
	r.CPU.EPP, r.Origins.EPP = refPick(user, p, s, func(p CPUPatch) *EPP { return p.EPP })
	r.CPU.Boost, r.Origins.Boost = refPick(user, p, s, func(p CPUPatch) *bool { return p.Boost })
	r.CPU.MinFreq, r.Origins.MinFreq = refPick(user, p, s, func(p CPUPatch) *MinFreq { return p.MinFreq })
	r.CPU.MaxFreq, r.Origins.MaxFreq = refPick(user, p, s, func(p CPUPatch) *MaxFreq { return p.MaxFreq })
	r.CPU.MaxTemp, r.Origins.MaxTemp = refPick(user, p, s, func(p CPUPatch) *MaxTemp { return p.MaxTemp })
	return r
}

// refReachable: some source the table matches runs its profile.
func refReachable(k TableKey) bool {
	p, ok := k.Profile.Profile()
	if !ok {
		return true
	}
	for _, s := range Sources {
		if _, ok := sourceDistance(k.Source, s); ok && s.Allows(p) {
			return true
		}
	}
	return false
}

// NewConfig accepts exactly the tables with a complete default and whose
// cells all resolve to valid settings, and resolves them as the reference does.
func TestResolutionMatchesReference(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tables := genTables(t)
		batteryAware := rapid.Bool().Draw(t, "batteryAware")
		c, err := NewConfig(batteryAware, false, tables)

		def := tables[TableKey{}]
		wantErr := def.Governor == nil || def.EPP == nil || def.Boost == nil || def.MinFreq == nil || def.MaxFreq == nil || def.MaxTemp == nil
		for k := range tables {
			wantErr = wantErr || !refReachable(k)
		}
		if wantErr {
			if err == nil {
				t.Fatal("NewConfig accepted an incomplete default or unreachable table")
			}
			return
		}
		for _, p := range Profiles {
			wantErr = wantErr || refResolve(tables, p, 0).CPU.Validate() != nil
			for _, s := range Sources {
				wantErr = wantErr || (s.Allows(p) && refResolve(tables, p, s).CPU.Validate() != nil)
			}
		}
		if (err != nil) != wantErr {
			t.Fatalf("NewConfig error %v, want error %v", err, wantErr)
		}
		if err != nil {
			return
		}
		for _, s := range Sources {
			for _, p := range s.Available() {
				cell := s
				if !batteryAware {
					cell = 0
				}
				if got, want := c.Resolved(p, s), refResolve(tables, p, cell); got != want {
					t.Fatalf("Resolved(%s, %s):\n got %+v\nwant %+v", p, s, got, want)
				}
			}
		}
	})
}

// With battery_aware off, source tables make no difference: every source
// gives the source-less cell.
func TestBatteryAwareOffIgnoresSourceTables(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		c := *genConfig.Draw(t, "config")
		c.BatteryAware = false
		sourceless := map[TableKey]CPUPatch{}
		for k, patch := range c.Tables() {
			if k.Source == DefaultSource {
				sourceless[k] = patch
			}
		}
		bare, err := NewConfig(false, false, sourceless)
		if err != nil {
			t.Fatalf("source-less tables of a valid config rejected: %v", err)
		}
		for _, s := range Sources {
			for _, p := range s.Available() {
				if got, want := c.CPU(p, s), bare.CPU(p, SlimTip); got != want {
					t.Fatalf("%s on %s = %+v, want %+v", p, s, got, want)
				}
			}
		}
	})
}
