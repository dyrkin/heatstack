package heating

import (
	"encoding/csv"
	"fmt"
	"math"
	"os"
	"strconv"
	"time"

	"heatstack/internal/state"
)

// average is a time-weighted exponential moving average. A gap longer than
// maxGap restarts it, so stale history never outweighs fresh readings.
type average struct {
	value     float64
	at        time.Time
	since     time.Time // start of the current uninterrupted series
	hasSample bool
}

func (a *average) add(v float64, at time.Time, tau, maxGap time.Duration) {
	if !a.hasSample || maxGap > 0 && at.Sub(a.at) > maxGap {
		*a = average{value: v, at: at, since: at, hasSample: true}
		return
	}
	if !at.After(a.at) {
		return
	}
	alpha := 1.0
	if tau > 0 {
		alpha = 1 - math.Exp(-float64(at.Sub(a.at))/float64(tau))
	}
	a.value += alpha * (v - a.value)
	a.at = at
}

// outdoorView is the outdoor information used for one evaluation.
type outdoorView struct {
	valid  bool // a fresh, plausible outdoor reading exists
	temp   float64
	smooth float64
	daily  float64
	hasAvg bool
	summer bool
	lead   float64 // compensation applied to the turn-on threshold
}

func (c *Controller) outdoorConfigured() bool { return c.cfg.Outdoor.Sensor != "" }

func (c *Controller) outdoorPlausible(v float64) bool {
	return v >= c.cfg.Outdoor.MinValid && v <= c.cfg.Outdoor.MaxValid
}

// outdoorSampleLocked feeds a new outdoor reading into the averages.
func (c *Controller) outdoorSampleLocked(v float64, at time.Time) {
	if !c.outdoorPlausible(v) {
		return
	}
	o := c.cfg.Outdoor
	gap := c.cfg.Timing.SensorTimeout
	c.smooth.add(v, at, o.Smoothing, gap)
	c.daily.add(v, at, o.SummerLockout.Window, gap)
}

// restoreOutdoor loads the saved long-term average and season.
func (c *Controller) restoreOutdoor() {
	if !c.outdoorConfigured() {
		return
	}
	saved, ok, err := c.store.LoadOutdoor()
	if err != nil {
		c.log.Warn("load outdoor state", "err", err)
		return
	}
	if ok && !saved.MeanAt.IsZero() {
		c.daily = average{value: saved.Mean, at: saved.MeanAt, since: saved.Since, hasSample: true}
		c.summer = saved.Summer
	}
}

func (c *Controller) persistOutdoorLocked() {
	if !c.outdoorConfigured() || !c.daily.hasSample {
		return
	}
	err := c.store.SaveOutdoor(state.OutdoorState{
		Mean: c.daily.value, MeanAt: c.daily.at, Since: c.daily.since, Summer: c.summer,
	})
	if err != nil {
		c.log.Error("persist outdoor state", "err", err)
	}
}

// outdoorViewLocked updates the season and returns the current outdoor view.
func (c *Controller) outdoorViewLocked(now time.Time) outdoorView {
	if !c.outdoorConfigured() {
		return outdoorView{}
	}
	o := c.cfg.Outdoor
	s := c.sensors[o.Sensor]
	v := outdoorView{
		valid: s.hasData && s.available && now.Sub(s.at) <= c.cfg.Timing.SensorTimeout && c.outdoorPlausible(s.value),
		temp:  s.value,
	}
	if v.valid && c.smooth.hasSample {
		v.smooth = c.smooth.value
	} else if v.valid {
		v.smooth = s.value
	}
	v.daily, v.hasAvg = c.daily.value, c.daily.hasSample

	if sl := o.SummerLockout; sl.Enabled {
		summer := c.summer
		switch {
		case !v.valid:
			// Without a trustworthy outdoor reading heating stays available.
			summer = false
		case !summer && now.Sub(c.daily.since) >= sl.Window && c.daily.value >= sl.OnAbove:
			summer = true
		case summer && c.daily.value <= sl.OffBelow:
			summer = false
		}
		if summer != c.summer {
			c.log.Info("season changed", "summer", summer, "daily_average", c.daily.value)
			c.summer = summer
			c.persistOutdoorLocked()
		}
		v.summer = c.summer
	}
	if cp := o.Compensation; cp.Enabled && v.valid {
		v.lead = math.Max(-cp.MaxShift, math.Min(cp.MaxShift, cp.Gain*(cp.Reference-v.smooth)))
	}
	return v
}

func (v outdoorView) season() string {
	if v.summer {
		return "summer"
	}
	return "winter"
}

// ---- history log ----

var historyHeader = []string{
	"time", "zone", "room_temp", "target", "hysteresis", "outdoor_temp", "outdoor_smooth",
	"outdoor_avg", "recommended_water_temp", "demand", "relay", "reason", "lead",
}

func optFloat(v float64, ok bool) string {
	if !ok {
		return ""
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

// historyRowsLocked returns CSV rows for every zone when a sample is due.
func (c *Controller) historyRowsLocked(now time.Time, ov outdoorView) [][]string {
	o := c.cfg.Outdoor
	if o.HistoryPath == "" || !c.lastHistory.IsZero() && now.Sub(c.lastHistory) < o.HistoryInterval {
		return nil
	}
	c.lastHistory = now
	var rows [][]string
	for _, id := range c.order {
		z := c.zones[id]
		temp, valid := c.tempValid(z.sensor, now)
		demand := "0"
		if z.desired {
			demand = "1"
		}
		reason := z.reason
		if reason == "" {
			reason = "idle"
		}
		rows = append(rows, []string{
			now.UTC().Format(time.RFC3339), id, optFloat(temp, valid), formatFloat(z.target), formatFloat(z.hysteresis),
			optFloat(ov.temp, ov.valid), optFloat(ov.smooth, ov.valid), optFloat(ov.daily, ov.hasAvg),
			optFloat(c.waterTarget, c.cfg.Water.Enabled), demand, z.reported.String(), reason, optFloat(ov.lead, ov.valid),
		})
	}
	return rows
}

func appendHistory(path string, rows [][]string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	if info.Size() == 0 {
		if err := w.Write(historyHeader); err != nil {
			return err
		}
	}
	if err := w.WriteAll(rows); err != nil {
		return fmt.Errorf("write history: %w", err)
	}
	return w.Error()
}
