package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const baseConfig = `
mqtt: {broker: "tcp://x:1883"}
sensors:
  room: {topic: "z2m/room"}
  yard: {topic: "z2m/yard"}
devices:
  d1: {topic: "heating_device"}
zones:
  room: {sensor: room, device: d1, relay: 1, target_temperature: 21}
`

func load(t *testing.T, extra string) (*Config, error) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(baseConfig+extra), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(p)
}

func TestOutdoorDefaults(t *testing.T) {
	cfg, err := load(t, `
outdoor:
  sensor: yard
  summer_lockout: {enabled: true}
  compensation: {enabled: true}
`)
	if err != nil {
		t.Fatal(err)
	}
	o := cfg.Outdoor
	if o.SummerLockout.OnAbove != 17 || o.SummerLockout.OffBelow != 15 || o.SummerLockout.Window.Hours() != 24 {
		t.Errorf("summer defaults: %+v", o.SummerLockout)
	}
	if o.Compensation.Reference != 10 || o.Compensation.MaxShift != 0.5 || o.MinValid != -40 {
		t.Errorf("defaults: %+v", o)
	}
}

func TestOutdoorValidation(t *testing.T) {
	cases := map[string]string{
		"outdoor.sensor":    "outdoor:\n  compensation: {enabled: true}\n",
		"unknown sensor":    "outdoor:\n  sensor: nope\n",
		"off_below":         "outdoor:\n  sensor: yard\n  summer_lockout: {enabled: true, on_above: 15, off_below: 17}\n",
		"reserved":          "outdoor:\n  sensor: room\n",
		"must not be negat": "outdoor:\n  sensor: yard\n  compensation: {enabled: true, gain: -1}\n",
	}

	for want, extra := range cases {
		if _, err := load(t, extra); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v", want, err)
		}
	}

}

func TestNegativeTimingValuesRejected(t *testing.T) {
	fields := []string{
		"sensor_timeout",
		"actuator_opening_delay",
		"actuator_closing_delay",
		"minimum_relay_on_time",
		"minimum_relay_off_time",
		"turn_on_stagger",
		"relay_retry",
		"relay_state_timeout",
	}
	for _, field := range fields {
		t.Run(field, func(t *testing.T) {
			extra := "timing:\n  " + field + ": -1s\n"
			if _, err := load(t, extra); err == nil || !strings.Contains(err.Error(), "timing."+field) {
				t.Fatalf("got %v, want negative timing error for %s", err, field)
			}
		})
	}
}

func TestNegativeRelayKeepaliveRejected(t *testing.T) {
	if _, err := load(t, "safety:\n  relay_keepalive: -1s\n"); err == nil ||
		!strings.Contains(err.Error(), "safety.relay_keepalive") {
		t.Fatalf("got %v, want negative relay_keepalive error", err)
	}
}

func TestWaterDefaults(t *testing.T) {
	cfg, err := load(t, `
heating_water:
  enabled: true
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Water.MinTemperature != 25 || cfg.Water.MaxTemperature != 45 ||
		cfg.Water.MinimumChangeInterval.Minutes() != 30 {
		t.Errorf("water defaults: %+v", cfg.Water)
	}
}

func TestOneZoneExampleLoads(t *testing.T) {
	cfg, err := Load(filepath.Join("..", "..", "configs", "config.one-zone.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Zones) != 1 {
		t.Fatalf("got %d zones, want 1", len(cfg.Zones))
	}
	zone := cfg.Zones["living_room"]
	if zone.Sensor != "room" || zone.Device != "heating" || zone.Relay != 1 {
		t.Fatalf("unexpected one-zone mapping: %+v", zone)
	}
}
