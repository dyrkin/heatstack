package heating

import (
	"math"

	"heatstack/internal/config"
)

type waterRecommendation struct {
	temperature float64
	active      bool
	maxError    float64
	reason      string
}

func recommendWaterTemperature(cfg config.WaterControl, zones []*zone, outdoor outdoorView) waterRecommendation {
	if !cfg.Enabled {
		return waterRecommendation{}
	}
	var maxError float64
	active := false
	for _, z := range zones {
		if z.mode != ModeHeat || z.sensor == nil {
			continue
		}
		temp, valid := z.sensor.value, z.sensor.hasData
		if !valid || !z.sensor.available || math.IsNaN(temp) || math.IsInf(temp, 0) {
			continue
		}
		if error := z.target - temp; error > maxError {
			maxError = error
		}
		active = active || z.desired
	}
	if !active {
		return waterRecommendation{
			temperature: cfg.MinTemperature,
			reason:      "no_heat_demand",
		}
	}
	t := cfg.BaseTemperature + cfg.DemandBoost + cfg.RoomErrorGain*math.Max(0, maxError)
	if outdoor.valid {
		t += cfg.OutdoorSlope * math.Max(0, cfg.OutdoorReference-outdoor.smooth)
	}
	t = math.Max(cfg.MinTemperature, math.Min(cfg.MaxTemperature, t))
	t = math.Round(t*2) / 2
	return waterRecommendation{
		temperature: t,
		active:      true,
		maxError:    maxError,
		reason:      "heat_demand",
	}
}
