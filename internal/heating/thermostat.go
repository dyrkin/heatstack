package heating

import "time"

type Mode string

const (
	ModeOff  Mode = "off"
	ModeHeat Mode = "heat"
)

// Input is everything the thermostat needs to decide a zone's demand.
type Input struct {
	Mode       Mode
	Target     float64
	Hysteresis float64
	Frost      float64 // 0 disables frost protection
	Temp       float64
	TempValid  bool
	Current    bool // current desired relay state
	// Lead raises (or, if negative, lowers) the turn-on threshold; it is the
	// outdoor compensation and never moves the turn-off threshold.
	Lead float64
	// Summer suppresses automatic heating. Frost protection still applies.
	Summer bool
}

// Decision is the wanted relay state. Forced decisions bypass the minimum
// on/off times because they are safety or user driven.
type Decision struct {
	On     bool
	Forced bool
}

// Decide is a pure hysteresis thermostat with frost protection.
func Decide(in Input) Decision {
	if !in.TempValid {
		return Decision{On: false, Forced: true}
	}
	if in.Frost > 0 {
		frostOn := in.Temp <= in.Frost || (in.Current && in.Temp < in.Frost+in.Hysteresis)
		if frostOn {
			return Decision{On: true, Forced: true}
		}
	}
	if in.Mode != ModeHeat {
		return Decision{On: false, Forced: true}
	}
	if in.Summer {
		return Decision{On: false}
	}
	switch {
	case in.Temp <= onThreshold(in):
		return Decision{On: true}
	case in.Temp >= in.Target+in.Hysteresis:
		return Decision{On: false}
	default:
		return Decision{On: in.Current}
	}
}

// onThreshold is the temperature at or below which heating starts. The lead
// is capped so the turn-on threshold always stays below the turn-off one.
func onThreshold(in Input) float64 {
	t := in.Target - in.Hysteresis + in.Lead
	if limit := in.Target + in.Hysteresis - minHysteresis; t > limit {
		return limit
	}
	return t
}

// ApplyMinTimes holds the current relay state while its minimum on/off
// time has not elapsed, unless the decision is forced.
func ApplyMinTimes(d Decision, current bool, sinceChange, minOn, minOff time.Duration) bool {
	if d.Forced || d.On == current {
		return d.On
	}
	if current && sinceChange < minOn {
		return true
	}
	if !current && sinceChange < minOff {
		return false
	}
	return d.On
}
