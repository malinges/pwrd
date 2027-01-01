// SPDX-License-Identifier: GPL-3.0-or-later

package engine_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/malinges/pwrd/internal/core"
	"github.com/malinges/pwrd/internal/engine"
	"github.com/malinges/pwrd/internal/engine/enginetest"
)

// capConfig caps every profile at 65 °C but performance, which is uncapped.
var capConfig = strings.Replace(enginetest.ConfigText, `max_temp = "default"`, "max_temp = 65", 1) +
	"[profiles.performance]\nmax_temp = \"default\"\n"

// setConfig replaces the config through the API.
func setConfig(t *testing.T, r *enginetest.Rig, text string) error {
	t.Helper()
	_, err := r.Engine.ReplaceConfig(ctx, []byte(text), status(t, r).Revision)
	return err
}

// startCapped starts an engine in balanced on the slim tip, capped at 65 °C.
func startCapped(t *testing.T) *enginetest.Rig {
	t.Helper()
	r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
	r.Start()
	if err := setConfig(t, r, capConfig); err != nil {
		t.Fatal(err)
	}
	wantTemp(t, r, "cap set", 65)
	return r
}

func wantTemp(t *testing.T, r *enginetest.Rig, when string, want uint32) {
	t.Helper()
	synctest.Wait()
	if got := r.Temp.Get(); got != want {
		t.Errorf("%s: limit %d, want %d", when, got, want)
	}
}

// setProfile changes the profile through the API and waits for the firmware's
// rewrites, which end with a late one.
func setProfile(t *testing.T, r *enginetest.Rig, p core.Profile, firmware uint32) {
	t.Helper()
	if err := r.Engine.SetProfile(ctx, p, core.Caller{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	r.Temp.Set(firmware)
	time.Sleep(core.ProfileReset - time.Second)
}

func TestMaxTemp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startCapped(t)
		setProfile(t, r, core.Performance, enginetest.FirmwareTemp)
		wantTemp(t, r, "uncapped profile", enginetest.FirmwareTemp)
		setProfile(t, r, core.Balanced, enginetest.FirmwareTemp)
		wantTemp(t, r, "back to the capped one", 65)
		// Without a profile change the firmware doesn't reset the limit: pwrd
		// restores it.
		if err := setConfig(t, r, enginetest.ConfigText); err != nil {
			t.Fatal(err)
		}
		wantTemp(t, r, "cap removed", enginetest.FirmwareTemp)
	})
}

// Without a cap, pwrd never touches the SMU.
func TestNoMaxTempLeavesTheLimitAlone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Temp.Set(80) // set by someone else
		r.Start()
		r.Profile.Set(core.LowPower)
		time.Sleep(3 * engine.Resync)
		synctest.Wait()
		if r.Temp.Reads() != 0 || r.Temp.Get() != 80 {
			t.Errorf("%d reads, limit %d", r.Temp.Reads(), r.Temp.Get())
		}
	})
}

// pwrd hears of an Fn+Q press before the firmware resets the limit, so what
// it could read at once is about to change.
func TestMaxTempAfterFnQ(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startCapped(t)
		reads := r.Temp.Reads()
		r.Profile.Set(core.LowPower)
		time.Sleep(30 * time.Millisecond)
		r.Temp.Set(enginetest.FirmwareTemp)
		r.Power.Fire()
		time.Sleep(core.ProfileReset - 31*time.Millisecond)
		synctest.Wait()
		if got := r.Temp.Reads(); got != reads {
			t.Errorf("%d SMU reads while the firmware rewrites its limits", got-reads)
		}
		time.Sleep(time.Millisecond)
		wantTemp(t, r, "after the reset", 65)
	})
}

// The firmware's last rewrite after a plug-in comes once the source change has
// already counted.
func TestMaxTempAfterChargerChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startCapped(t)
		r.Power.Set(ec(core.Battery))
		time.Sleep(core.SourceDebounce + 500*time.Millisecond)
		r.Temp.Set(enginetest.FirmwareTemp)
		time.Sleep(core.ChargerReset - core.SourceDebounce - 500*time.Millisecond)
		wantTemp(t, r, "after the last rewrite", 65)
	})
}

// Custom mode's own limit may equal the cap pwrd last wrote: it stays, whoever
// changes the profile.
func TestMaxTempEqualToTheFirmwares(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startCapped(t)
		r.Profile.Set(core.Performance) // no cap
		r.Temp.Set(65)
		time.Sleep(core.ProfileReset)
		wantTemp(t, r, "after Fn+Q", 65)

		setProfile(t, r, core.Balanced, enginetest.FirmwareTemp)
		wantTemp(t, r, "capped again", 65)
		setProfile(t, r, core.Performance, 65)
		wantTemp(t, r, "after pwrd's own write", 65)
	})
}

// A limit another program raised is lowered again by the resync.
func TestMaxTempRaisedByAnother(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := startCapped(t)
		r.Temp.Set(90)
		time.Sleep(engine.Resync)
		wantTemp(t, r, "after the resync", 65)
		if log := r.Log.String(); !strings.Contains(log, `msg="CPU temperature limit written" celsius=65 from=90`) {
			t.Errorf("not logged:\n%s", log)
		}
	})
}

// A refused write is a failure, retried, and doesn't lose the firmware's limit.
func TestMaxTempWriteRefused(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Start()
		r.Temp.SetErrs(nil, errors.New("refused"))
		if err := setConfig(t, r, capConfig); !errors.Is(err, engine.ErrNotApplied) {
			t.Errorf("ReplaceConfig = %v, want ErrNotApplied", err)
		}
		if st := status(t, r); !strings.Contains(st.LastError, "apply max_temp: refused") || st.MaxTempNotManaged != "" {
			t.Errorf("LastError = %q, MaxTempNotManaged = %q", st.LastError, st.MaxTempNotManaged)
		}
		r.Temp.SetErrs(nil, nil)
		time.Sleep(engine.RetryMin)
		wantTemp(t, r, "retried", 65)
		if st := status(t, r); st.LastError != "" {
			t.Errorf("LastError = %q", st.LastError)
		}
		// The restore is retried too.
		r.Temp.SetErrs(nil, errors.New("refused"))
		if err := setConfig(t, r, enginetest.ConfigText); !errors.Is(err, engine.ErrNotApplied) {
			t.Errorf("ReplaceConfig = %v, want ErrNotApplied", err)
		}
		r.Temp.SetErrs(nil, nil)
		time.Sleep(engine.RetryMin)
		wantTemp(t, r, "restored", enginetest.FirmwareTemp)
	})
}

// A cap that took effect is restored once removed, even if its write failed.
func TestMaxTempWriteUnconfirmed(t *testing.T) {
	for name, retried := range map[string]bool{"removed after the retry": true, "removed before": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
				r.Start()
				r.Temp.SetUnconfirmed(errors.New("not read back"))
				if err := setConfig(t, r, capConfig); !errors.Is(err, engine.ErrNotApplied) {
					t.Errorf("ReplaceConfig = %v, want ErrNotApplied", err)
				}
				wantTemp(t, r, "in place all the same", 65)
				r.Temp.SetErrs(nil, nil)
				if retried {
					time.Sleep(engine.RetryMin)
					if st := status(t, r); st.LastError != "" {
						t.Errorf("LastError = %q once retried", st.LastError)
					}
				}
				if err := setConfig(t, r, enginetest.ConfigText); err != nil {
					t.Fatal(err)
				}
				wantTemp(t, r, "cap removed", enginetest.FirmwareTemp)
			})
		})
	}
}

// Whether the firmware rewrites the limit for a charger it refuses isn't
// known: either way, the cap holds and is restored once removed.
func TestMaxTempRefusedCharger(t *testing.T) {
	for name, rewrites := range map[string]bool{"rewritten": true, "not rewritten": false} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, core.Balanced, core.Battery, core.Memory{})
				r.Start()
				if err := setConfig(t, r, capConfig); err != nil {
					t.Fatal(err)
				}
				refused := ec(core.Battery)
				refused.ChargerRefused = true
				r.Power.Set(refused)
				if rewrites {
					time.Sleep(time.Second)
					r.Temp.Set(enginetest.FirmwareTemp)
				}
				time.Sleep(core.ChargerReset)
				wantTemp(t, r, "charger refused", 65)
				if err := setConfig(t, r, enginetest.ConfigText); err != nil {
					t.Fatal(err)
				}
				wantTemp(t, r, "cap removed", enginetest.FirmwareTemp)
			})
		})
	}
}

func TestMaxTempNotManagedIsNotAFailure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, core.Balanced, core.SlimTip, core.Memory{})
		r.Temp.SetErrs(fmt.Errorf("%w: no module", engine.ErrTempNotManaged), nil)
		r.Start()
		if err := setConfig(t, r, capConfig); err != nil {
			t.Fatal(err)
		}
		if st := status(t, r); st.LastError != "" || !strings.Contains(st.MaxTempNotManaged, "no module") {
			t.Errorf("LastError = %q, MaxTempNotManaged = %q", st.LastError, st.MaxTempNotManaged)
		}
		if got := r.CPU.Get(); got != status(t, r).Desired.CPU {
			t.Errorf("the other settings aren't applied: %+v", got)
		}
		// Nothing is missing in a profile without a cap.
		setProfile(t, r, core.Performance, enginetest.FirmwareTemp)
		if st := status(t, r); st.MaxTempNotManaged != "" {
			t.Errorf("MaxTempNotManaged = %q without a cap", st.MaxTempNotManaged)
		}
		// The module loads later.
		setProfile(t, r, core.Balanced, enginetest.FirmwareTemp)
		r.Temp.SetErrs(nil, nil)
		time.Sleep(engine.Resync)
		wantTemp(t, r, "module loaded", 65)
		if st := status(t, r); st.MaxTempNotManaged != "" {
			t.Errorf("MaxTempNotManaged = %q once managed", st.MaxTempNotManaged)
		}
	})
}
