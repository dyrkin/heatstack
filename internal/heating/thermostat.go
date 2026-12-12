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
	switch {
	case in.Temp <= in.Target-in.Hysteresis:
		return Decision{On: true}
	case in.Temp >= in.Target+in.Hysteresis:
		return Decision{On: false}
	default:
		return Decision{On: in.Current}
	}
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
