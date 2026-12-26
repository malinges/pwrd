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
}

func TestFirmwareRule(t *testing.T) {
	restricted := []Profile{LowPower, Balanced}
	tests := []struct {
		src  Source
		want []Profile
	}{
		{Battery, restricted},
		{USBC, restricted},
		{SlimTip, Profiles[:]},
	}
	for _, tt := range tests {
		if got := tt.src.Available(); !slices.Equal(got, tt.want) {
			t.Errorf("%s.Available() = %v, want %v", tt.src, got, tt.want)
		}
		for _, p := range Profiles {
			want := Balanced
			if slices.Contains(tt.want, p) {
				want = p
			}
			if got := tt.src.Running(p); got != want {
				t.Errorf("%s.Running(%s) = %s, want %s", tt.src, p, got, want)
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

func TestSettingsText(t *testing.T) {
	s := CPUSettings{Governor: Powersave, EPP: EPPPower, Boost: false, MinFreq: MinLowest, MaxTemp: celsius(t, 65)}
	if got, want := s.String(), "governor=powersave epp=power boost=false min_freq=lowest max_freq=max max_temp=65"; got != want {
		t.Errorf("String = %q, want %q", got, want)
	}
	if got, err := s.Patch().Apply(CPUSettings{}); err != nil || got != s {
		t.Errorf("Patch().Apply = %v, %v", got, err)
	}
}

func TestMemory(t *testing.T) {
	var m Memory
	if _, ok := m.Get(Battery); ok {
		t.Error("zero Memory remembers")
	}
	if _, err := m.With(Battery, Performance); err == nil {
		t.Error("battery remembered performance")
	}
	m, err := m.With(SlimTip, Custom)
	if p, ok := m.Get(SlimTip); err != nil || !ok || p != Custom {
		t.Errorf("Get = %v, %v, %v", p, ok, err)
	}
}

func TestCPUEnumsText(t *testing.T) {
	for _, g := range []Governor{Powersave, GovernorPerformance} {
		if got, err := ParseGovernor(g.String()); err != nil || got != g {
			t.Errorf("ParseGovernor(%q) = %v, %v", g, got, err)
		}
	}
	for _, e := range []EPP{EPPPerformance, EPPBalancePerformance, EPPBalancePower, EPPPower} {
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
	if _, err := ParseEPP("default"); err == nil {
		t.Error("epp default accepted: it never reads back")
	}
	if got := EPP(0).String(); got != "EPP(0)" {
		t.Errorf("zero EPP = %q", got)
	}
}
