package heating

import (
	"testing"
	"time"

	"heatstack/internal/config"
)

func TestRecommendWaterTemperature(t *testing.T) {
	cfg := config.WaterControl{
		Enabled: true, MinTemperature: 25, MaxTemperature: 45,
		BaseTemperature: 25, OutdoorReference: 10, OutdoorSlope: 0.5,
		RoomErrorGain: 3, DemandBoost: 2,
	}
	s := &sensor{value: 19, hasData: true, available: true}
	z := &zone{mode: ModeHeat, target: 21, sensor: s, desired: true}
	o := outdoorView{valid: true, smooth: 0}

	got := recommendWaterTemperature(cfg, []*zone{z}, o)
	if got.temperature != 38 {
		t.Fatalf("recommendation = %v, want 38", got.temperature)
	}

	z.desired = false
	got = recommendWaterTemperature(cfg, []*zone{z}, o)
	if got.temperature != 25 || got.reason != "no_heat_demand" {
		t.Fatalf("idle recommendation = %+v", got)
	}
}

func TestRecommendWaterTemperatureClamps(t *testing.T) {
	cfg := config.WaterControl{
		Enabled: true, MinTemperature: 25, MaxTemperature: 45,
		BaseTemperature: 25, OutdoorReference: 10, OutdoorSlope: 1,
		RoomErrorGain: 10, DemandBoost: 5,
	}

	s := &sensor{value: 5, hasData: true, available: true}
	z := &zone{mode: ModeHeat, target: 21, sensor: s, desired: true}
	got := recommendWaterTemperature(cfg, []*zone{z}, outdoorView{valid: true, smooth: -20})
	if got.temperature != 45 {
		t.Fatalf("recommendation = %v, want max 45", got.temperature)
	}
}

func TestWaterChangesRiseImmediatelyAndFallSlowly(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c := &Controller{
		cfg: &config.Config{Water: config.WaterControl{
			Enabled: true, ChangeThreshold: 1, MinimumChangeInterval: 30 * time.Minute,
		}},
		waterTarget: 30,
		waterAt:     now,
	}
	if !c.shouldPublishWater(32, now.Add(time.Minute)) {
		t.Error("water temperature increase should be immediate")
	}
	if c.shouldPublishWater(28, now.Add(time.Minute)) {
		t.Error("water temperature decrease should respect cooldown")
	}
	if !c.shouldPublishWater(28, now.Add(31*time.Minute)) {
		t.Error("water temperature decrease should publish after cooldown")
	}
}
