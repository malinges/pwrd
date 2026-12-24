// SPDX-License-Identifier: GPL-3.0-or-later

package core

import (
	"errors"
	"slices"
	"testing"
)

func TestProfileText(t *testing.T) {
	for _, p := range Profiles {
		got, err := ParseProfile(p.String())
		if err != nil || got != p {
			t.Errorf("ParseProfile(%q) = %v, %v", p, got, err)
		}
	}
	for _, bad := range []string{"", "quiet", "Balanced", "balanced\n"} {
		if _, err := ParseProfile(bad); err == nil {
			t.Errorf("ParseProfile(%q) succeeded", bad)
		}
	}
	if got := Profile(0).String(); got != "Profile(0)" {
		t.Errorf("zero Profile = %q", got)
	}
}

func TestSourceText(t *testing.T) {
	for _, s := range Sources {
		if got, err := ParseSource(s.String()); err != nil || got != s {
			t.Errorf("ParseSource(%q) = %v, %v", s, got, err)
		}
	}
	for _, tr := range Tiers {
		if got, err := ParseTier(tr.String()); err != nil || got != tr {
			t.Errorf("ParseTier(%q) = %v, %v", tr, got, err)
		}
	}
}

func TestFirmwareRule(t *testing.T) {
	restricted := []Profile{LowPower, Balanced}
	tests := []struct {
		src  Source
		want []Profile
		tier Tier
	}{
		{Battery, restricted, TierBattery},
		{USBCRefused, restricted, TierBattery},
		{USBC, restricted, TierUSBC},
		{SlimTip, Profiles[:], TierSlimTip},
	}
	for _, tt := range tests {
		if got := tt.src.Available(); !slices.Equal(got, tt.want) {
			t.Errorf("%s.Available() = %v, want %v", tt.src, got, tt.want)
		}
		if got := tt.src.Tier(); got != tt.tier {
			t.Errorf("%s.Tier() = %v, want %v", tt.src, got, tt.tier)
		}
		for _, p := range Profiles {
			want := Balanced
			if slices.Contains(tt.want, p) {
				want = p
			}
			if got := tt.src.Running(p); got != want {
				t.Errorf("%s.Running(%s) = %s, want %s", tt.src, p, got, want)
			}
			if tt.src.Tier().allows(p) != tt.src.Allows(p) {
				t.Errorf("tier and source disagree on %s for %s", p, tt.src)
			}
		}
	}
}

func TestCPUSettingsValidate(t *testing.T) {
	ok := CPUSettings{Governor: Powersave, EPP: EPPPower, MinFreq: MinLowest}
	if err := ok.Validate(); err != nil {
		t.Errorf("valid settings: %v", err)
	}
	bad := CPUSettings{Governor: GovernorPerformance, EPP: EPPBalancePower, MinFreq: MinLowest}
	if err := bad.Validate(); !errors.Is(err, ErrGovernorEPP) {
		t.Errorf("performance+balance_power: got %v, want ErrGovernorEPP", err)
	}
	if err := (CPUSettings{}).Validate(); err == nil {
		t.Error("zero settings validated")
	}
}

func TestMaxFreqText(t *testing.T) {
	for _, s := range []string{"max", "4500000"} {
		m, err := ParseMaxFreq(s)
		if err != nil || m.String() != s {
			t.Errorf("ParseMaxFreq(%q) = %v, %v", s, m, err)
		}
	}
	for _, s := range []string{"0", "-1", "4.5GHz", "", "99999999999"} {
		if _, err := ParseMaxFreq(s); err == nil {
			t.Errorf("ParseMaxFreq(%q) succeeded", s)
		}
	}
}

func TestPatchApply(t *testing.T) {
	base := CPUSettings{Governor: Powersave, EPP: EPPBalancePerformance, Boost: true, MinFreq: MinLowestNonlinear}
	epp := EPPPower
	got, err := CPUPatch{EPP: &epp}.Apply(base)
	if err != nil || got.EPP != EPPPower || got.Governor != Powersave || !got.Boost {
		t.Errorf("Apply = %+v, %v", got, err)
	}
	gov := GovernorPerformance
	if _, err := (CPUPatch{Governor: &gov}).Apply(base); !errors.Is(err, ErrGovernorEPP) {
		t.Errorf("patch to performance governor with balance EPP: %v", err)
	}
	if !(CPUPatch{}).IsEmpty() || (CPUPatch{EPP: &epp}).IsEmpty() {
		t.Error("IsEmpty wrong")
	}
}

func TestDefaultConfigMatchesPPD(t *testing.T) {
	c := DefaultConfig()
	tests := []struct {
		p     Profile
		tier  Tier
		gov   Governor
		epp   EPP
		boost bool
		min   MinFreq
	}{
		{LowPower, TierBattery, Powersave, EPPPower, false, MinLowest},
		{LowPower, TierSlimTip, Powersave, EPPPower, false, MinLowest},
		{Balanced, TierBattery, Powersave, EPPBalancePower, true, MinLowestNonlinear},
		{Balanced, TierUSBC, Powersave, EPPBalancePerformance, true, MinLowestNonlinear},
		{Balanced, TierSlimTip, Powersave, EPPBalancePerformance, true, MinLowestNonlinear},
		{Performance, TierSlimTip, GovernorPerformance, EPPPerformance, true, MinLowestNonlinear},
		{MaxPower, TierSlimTip, GovernorPerformance, EPPPerformance, true, MinLowestNonlinear},
		{Custom, TierSlimTip, GovernorPerformance, EPPPerformance, true, MinLowestNonlinear},
	}
	for _, tt := range tests {
		want := CPUSettings{Governor: tt.gov, EPP: tt.epp, Boost: tt.boost, MinFreq: tt.min, MaxFreq: MaxHardware}
		if got := c.CPU(tt.p, tt.tier); got != want {
			t.Errorf("CPU(%s, %s) = %+v, want %+v", tt.p, tt.tier, got, want)
		}
	}
}

func TestBatteryAwareOff(t *testing.T) {
	c := DefaultConfig()
	c.BatteryAware = false
	if got := c.CPU(Balanced, TierBattery).EPP; got != EPPBalancePerformance {
		t.Errorf("battery-unaware balanced on battery: EPP %s, want balance_performance", got)
	}
}

func TestNewConfigRejects(t *testing.T) {
	good := DefaultConfig()
	all := func() map[Profile]ProfileCPU {
		m := map[Profile]ProfileCPU{}
		for _, p := range Profiles {
			m[p] = good.Profile(p)
		}
		return m
	}
	epp := EPPBalancePower
	tests := map[string]func(m map[Profile]ProfileCPU){
		"missing profile": func(m map[Profile]ProfileCPU) { delete(m, Custom) },
		"unreachable tier": func(m map[Profile]ProfileCPU) {
			m[Performance] = ProfileCPU{Base: m[Performance].Base, ByTier: map[Tier]CPUPatch{TierBattery: {}}}
		},
		"bad patch": func(m map[Profile]ProfileCPU) {
			m[Performance] = ProfileCPU{Base: m[Performance].Base, ByTier: map[Tier]CPUPatch{TierSlimTip: {EPP: &epp}}}
		},
		"bad base":    func(m map[Profile]ProfileCPU) { m[LowPower] = ProfileCPU{} },
		"bad profile": func(m map[Profile]ProfileCPU) { m[Profile(9)] = m[LowPower] },
	}
	for name, mutate := range tests {
		m := all()
		mutate(m)
		if _, err := NewConfig(true, true, m); err == nil {
			t.Errorf("%s: NewConfig succeeded", name)
		}
	}
}

func TestMemory(t *testing.T) {
	var m Memory
	if _, ok := m.Get(TierBattery); ok {
		t.Error("zero Memory remembers")
	}
	if _, err := m.With(TierBattery, Performance); err == nil {
		t.Error("battery remembered performance")
	}
	m, err := m.With(TierSlimTip, Custom)
	if p, ok := m.Get(TierSlimTip); err != nil || !ok || p != Custom {
		t.Errorf("Get = %v, %v, %v", p, ok, err)
	}
}

func TestCPUEnumsText(t *testing.T) {
	for _, g := range []Governor{Powersave, GovernorPerformance} {
		if got, err := ParseGovernor(g.String()); err != nil || got != g {
			t.Errorf("ParseGovernor(%q) = %v, %v", g, got, err)
		}
	}
	for _, e := range []EPP{EPPDefault, EPPPerformance, EPPBalancePerformance, EPPBalancePower, EPPPower} {
		if got, err := ParseEPP(e.String()); err != nil || got != e {
			t.Errorf("ParseEPP(%q) = %v, %v", e, got, err)
		}
	}
	for _, m := range []MinFreq{MinLowest, MinLowestNonlinear} {
		if got, err := ParseMinFreq(m.String()); err != nil || got != m {
			t.Errorf("ParseMinFreq(%q) = %v, %v", m, got, err)
		}
	}
	for _, bad := range []string{"", "ondemand", "Performance"} {
		if _, err := ParseGovernor(bad); err == nil {
			t.Errorf("ParseGovernor(%q) succeeded", bad)
		}
	}
	if got := EPP(0).String(); got != "EPP(0)" {
		t.Errorf("zero EPP = %q", got)
	}
}
