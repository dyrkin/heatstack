package config

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"time"

	"gopkg.in/yaml.v3"
)

type Config struct {
	MQTT      MQTT              `yaml:"mqtt"`
	StatePath string            `yaml:"state_path"`
	Sensors   map[string]Sensor `yaml:"sensors"`
	Devices   map[string]Device `yaml:"devices"`
	Zones     map[string]Zone   `yaml:"zones"`
	Timing    Timing            `yaml:"timing"`
	Safety    Safety            `yaml:"safety"`
	Bounds    TemperatureBounds `yaml:"bounds"`
	Outdoor   Outdoor           `yaml:"outdoor"`
	Water     WaterControl      `yaml:"heating_water"`
	Dashboard Dashboard         `yaml:"dashboard"`
}

type Dashboard struct {
	WaterTargetEntity string `yaml:"water_target_entity"`
}

type MQTT struct {
	Broker          string `yaml:"broker"`
	Username        string `yaml:"username"`
	Password        string `yaml:"password"`
	ClientID        string `yaml:"client_id"`
	DiscoveryPrefix string `yaml:"discovery_prefix"`
	BaseTopic       string `yaml:"base_topic"`
}

// Sensor is a temperature source published as JSON by Zigbee2MQTT.
type Sensor struct {
	Topic string `yaml:"topic"`
	Field string `yaml:"field"`
}

// Device is a Tasmota relay module addressed by its MQTT topic.
type Device struct {
	Topic    string `yaml:"topic"`
	Channels int    `yaml:"channels"`
}

type Zone struct {
	Name              string  `yaml:"name"`
	DashboardName     string  `yaml:"dashboard_name"`
	Floor             string  `yaml:"floor"`
	FloorOrder        int     `yaml:"floor_order"`
	Sensor            string  `yaml:"sensor"`
	Device            string  `yaml:"device"`
	Relay             int     `yaml:"relay"`
	TargetTemperature float64 `yaml:"target_temperature"`
	Hysteresis        float64 `yaml:"hysteresis"`
}

type Timing struct {
	SensorTimeout        time.Duration `yaml:"sensor_timeout"`
	ActuatorOpeningDelay time.Duration `yaml:"actuator_opening_delay"`
	ActuatorClosingDelay time.Duration `yaml:"actuator_closing_delay"`
	MinRelayOnTime       time.Duration `yaml:"minimum_relay_on_time"`
	MinRelayOffTime      time.Duration `yaml:"minimum_relay_off_time"`
	TurnOnStagger        time.Duration `yaml:"turn_on_stagger"`
	RelayRetry           time.Duration `yaml:"relay_retry"`
	RelayStateTimeout    time.Duration `yaml:"relay_state_timeout"`
}

type Safety struct {
	FrostProtection float64 `yaml:"frost_protection_temperature"`
	// FailsafePulse makes Tasmota switch a relay off by itself when the
	// controller stops refreshing it. Zero disables the feature.
	FailsafePulse  time.Duration `yaml:"failsafe_pulse"`
	RelayKeepalive time.Duration `yaml:"relay_keepalive"`
}

type TemperatureBounds struct {
	MinValid  float64 `yaml:"min_valid"`
	MaxValid  float64 `yaml:"max_valid"`
	MinTarget float64 `yaml:"min_target"`
	MaxTarget float64 `yaml:"max_target"`
}

// Outdoor configures the optional outdoor temperature input. The referenced
// sensor is reserved for it and cannot feed a zone. Both features are off
// unless enabled explicitly.
type Outdoor struct {
	Sensor string `yaml:"sensor"`
	// Smoothing is the time constant of the average used for compensation.
	Smoothing time.Duration `yaml:"smoothing"`
	// MinValid and MaxValid bound plausible outdoor readings.
	MinValid float64 `yaml:"min_valid"`
	MaxValid float64 `yaml:"max_valid"`
	// HistoryPath enables a CSV log of room/outdoor temperatures and demand.
	HistoryPath     string        `yaml:"history_path"`
	HistoryInterval time.Duration `yaml:"history_interval"`

	SummerLockout SummerLockout `yaml:"summer_lockout"`
	Compensation  Compensation  `yaml:"compensation"`
}

// SummerLockout stops automatic heating while the average outdoor
// temperature stays high. Frost protection still applies.
type SummerLockout struct {
	Enabled bool `yaml:"enabled"`
	// Window is the time constant of the long-term outdoor average (default
	// 24h). The season only changes after the average has been fed for a full window.
	Window   time.Duration `yaml:"window"`
	OnAbove  float64       `yaml:"on_above"`
	OffBelow float64       `yaml:"off_below"`
}

// Compensation turns heating on earlier when it is cold outside: the turn-on
// threshold rises by Gain per degree the outdoor temperature is below
// Reference (and falls by the same amount above it), limited to MaxShift.
type Compensation struct {
	Enabled   bool    `yaml:"enabled"`
	Reference float64 `yaml:"reference"`
	Gain      float64 `yaml:"gain"`
	MaxShift  float64 `yaml:"max_shift"`
}

// WaterControl computes a conservative heating-circuit supply temperature.
// Home Assistant may apply the published recommendation to the boiler.
type WaterControl struct {
	Enabled               bool          `yaml:"enabled"`
	MinTemperature        float64       `yaml:"min_temperature"`
	MaxTemperature        float64       `yaml:"max_temperature"`
	BaseTemperature       float64       `yaml:"base_temperature"`
	OutdoorReference      float64       `yaml:"outdoor_reference"`
	OutdoorSlope          float64       `yaml:"outdoor_slope"`
	RoomErrorGain         float64       `yaml:"room_error_gain"`
	DemandBoost           float64       `yaml:"demand_boost"`
	ChangeThreshold       float64       `yaml:"change_threshold"`
	MinimumChangeInterval time.Duration `yaml:"minimum_change_interval"`
}

var idPattern = regexp.MustCompile(`^[a-z0-9_]+$`)

func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cfg Config
	if err := yaml.Unmarshal([]byte(os.ExpandEnv(string(raw))), &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.MQTT.ClientID == "" {
		c.MQTT.ClientID = "heatstack"
	}
	if c.MQTT.DiscoveryPrefix == "" {
		c.MQTT.DiscoveryPrefix = "homeassistant"
	}
	if c.MQTT.BaseTopic == "" {
		c.MQTT.BaseTopic = "heatstack"
	}
	if c.StatePath == "" {
		c.StatePath = "state.json"
	}
	for id, s := range c.Sensors {
		if s.Field == "" {
			s.Field = "temperature"
		}
		c.Sensors[id] = s
	}
	for id, d := range c.Devices {
		if d.Channels == 0 {
			d.Channels = 4
		}
		c.Devices[id] = d
	}
	t := &c.Timing
	setDefault(&t.SensorTimeout, 90*time.Minute)
	setDefault(&t.ActuatorOpeningDelay, 3*time.Minute)
	setDefault(&t.ActuatorClosingDelay, 3*time.Minute)
	setDefault(&t.TurnOnStagger, 5*time.Second)
	setDefault(&t.RelayRetry, 30*time.Second)
	setDefault(&t.RelayStateTimeout, 2*time.Minute)
	b := &c.Bounds
	if b.MinValid == 0 && b.MaxValid == 0 {
		b.MinValid, b.MaxValid = -10, 50
	}
	if b.MinTarget == 0 && b.MaxTarget == 0 {
		b.MinTarget, b.MaxTarget = 5, 30
	}
	if c.Safety.FailsafePulse > 0 && c.Safety.RelayKeepalive == 0 {
		c.Safety.RelayKeepalive = c.Safety.FailsafePulse / 3
	}
	o := &c.Outdoor
	setDefault(&o.Smoothing, 30*time.Minute)
	setDefault(&o.HistoryInterval, 10*time.Minute)
	if o.MinValid == 0 && o.MaxValid == 0 {
		o.MinValid, o.MaxValid = -40, 50
	}
	setDefault(&o.SummerLockout.Window, 24*time.Hour)
	if o.SummerLockout.Enabled {
		if o.SummerLockout.OnAbove == 0 && o.SummerLockout.OffBelow == 0 {
			o.SummerLockout.OnAbove, o.SummerLockout.OffBelow = 17, 15
		}
	}
	if o.Compensation.Enabled {
		if o.Compensation.Reference == 0 {
			o.Compensation.Reference = 10
		}
		if o.Compensation.Gain == 0 {
			o.Compensation.Gain = 0.03
		}
		if o.Compensation.MaxShift == 0 {
			o.Compensation.MaxShift = 0.5
		}
	}
	w := &c.Water
	if w.Enabled {
		if w.MinTemperature == 0 {
			w.MinTemperature = 25
		}
		if w.MaxTemperature == 0 {
			w.MaxTemperature = 45
		}
		if w.BaseTemperature == 0 {
			w.BaseTemperature = w.MinTemperature
		}
		if w.OutdoorReference == 0 {
			w.OutdoorReference = 10
		}
		if w.OutdoorSlope == 0 {
			w.OutdoorSlope = 0.5
		}
		if w.RoomErrorGain == 0 {
			w.RoomErrorGain = 3
		}
		if w.DemandBoost == 0 {
			w.DemandBoost = 2
		}
		if w.ChangeThreshold == 0 {
			w.ChangeThreshold = 1
		}
		setDefault(&w.MinimumChangeInterval, 30*time.Minute)
	}
	for id, z := range c.Zones {
		if z.Name == "" {
			z.Name = id
		}
		if z.Hysteresis == 0 {
			z.Hysteresis = 0.3
		}
		c.Zones[id] = z
	}
}

func setDefault(d *time.Duration, v time.Duration) {
	if *d == 0 {
		*d = v
	}
}

func (c *Config) Validate() error {
	if c.MQTT.Broker == "" {
		return fmt.Errorf("mqtt.broker is required")
	}
	if len(c.Zones) == 0 {
		return fmt.Errorf("at least one zone is required")
	}
	for _, timing := range []struct {
		name  string
		value time.Duration
	}{
		{"sensor_timeout", c.Timing.SensorTimeout},
		{"actuator_opening_delay", c.Timing.ActuatorOpeningDelay},
		{"actuator_closing_delay", c.Timing.ActuatorClosingDelay},
		{"minimum_relay_on_time", c.Timing.MinRelayOnTime},
		{"minimum_relay_off_time", c.Timing.MinRelayOffTime},
		{"turn_on_stagger", c.Timing.TurnOnStagger},
		{"relay_retry", c.Timing.RelayRetry},
		{"relay_state_timeout", c.Timing.RelayStateTimeout},
	} {
		if timing.value < 0 {
			return fmt.Errorf("timing.%s must not be negative", timing.name)
		}
	}
	for id, s := range c.Sensors {
		if !idPattern.MatchString(id) || s.Topic == "" {
			return fmt.Errorf("sensor %q: invalid id or empty topic", id)
		}
	}
	for id, d := range c.Devices {
		if !idPattern.MatchString(id) || d.Topic == "" || d.Channels < 1 {
			return fmt.Errorf("device %q: invalid id, topic or channels", id)
		}
	}
	if c.Safety.RelayKeepalive < 0 {
		return fmt.Errorf("safety.relay_keepalive must not be negative")
	}
	if p := c.Safety.FailsafePulse; p != 0 && p <= c.Safety.RelayKeepalive {
		return fmt.Errorf("safety.failsafe_pulse must exceed relay_keepalive")
	}
	if p := c.Safety.FailsafePulse; p != 0 && p < 112*time.Second {
		return fmt.Errorf("safety.failsafe_pulse must be at least 112s (Tasmota PulseTime encoding)")
	}
	if err := c.validateOutdoor(); err != nil {
		return err
	}
	if err := c.validateWater(); err != nil {
		return err
	}
	used := map[string]string{}
	for id, z := range c.Zones {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("zone %q: id must match %s", id, idPattern)
		}

		if _, ok := c.Sensors[z.Sensor]; !ok {
			return fmt.Errorf("zone %q: unknown sensor %q", id, z.Sensor)
		}
		if z.Sensor == c.Outdoor.Sensor {
			return fmt.Errorf("zone %q: sensor %q is reserved for outdoor.sensor", id, z.Sensor)
		}
		d, ok := c.Devices[z.Device]
		if !ok {
			return fmt.Errorf("zone %q: unknown device %q", id, z.Device)
		}
		if z.Relay < 1 || z.Relay > d.Channels {
			return fmt.Errorf("zone %q: relay %d outside 1..%d", id, z.Relay, d.Channels)
		}
		key := fmt.Sprintf("%s/%d", z.Device, z.Relay)
		if other, dup := used[key]; dup {
			return fmt.Errorf("zones %q and %q share relay %s", other, id, key)
		}
		used[key] = id
		if z.Hysteresis < 0 {
			return fmt.Errorf("zone %q: hysteresis must be positive", id)
		}
		if z.TargetTemperature < c.Bounds.MinTarget || z.TargetTemperature > c.Bounds.MaxTarget {
			return fmt.Errorf("zone %q: target_temperature outside bounds", id)
		}
	}
	return nil
}

func (c *Config) validateWater() error {
	w := c.Water
	if !w.Enabled {
		return nil
	}
	if w.MinTemperature <= 0 || w.MaxTemperature <= w.MinTemperature ||
		w.BaseTemperature < w.MinTemperature || w.BaseTemperature > w.MaxTemperature {
		return fmt.Errorf("heating_water: invalid temperature range")
	}
	if w.OutdoorSlope < 0 || w.RoomErrorGain < 0 || w.DemandBoost < 0 ||
		w.ChangeThreshold <= 0 || w.MinimumChangeInterval <= 0 {
		return fmt.Errorf("heating_water: gains and change interval must be positive")
	}
	return nil
}

func (c *Config) validateOutdoor() error {
	o := c.Outdoor
	if o.Sensor == "" {
		if o.SummerLockout.Enabled || o.Compensation.Enabled || o.HistoryPath != "" {
			return fmt.Errorf("outdoor.sensor is required by the enabled outdoor features")
		}
		return nil
	}
	if _, ok := c.Sensors[o.Sensor]; !ok {
		return fmt.Errorf("outdoor.sensor: unknown sensor %q", o.Sensor)
	}
	if o.Smoothing < 0 || o.HistoryInterval < 0 || o.MinValid >= o.MaxValid {
		return fmt.Errorf("outdoor: invalid smoothing, history_interval or valid range")
	}
	if s := o.SummerLockout; s.Enabled && (s.Window < 0 || s.OffBelow >= s.OnAbove) {
		return fmt.Errorf("outdoor.summer_lockout: off_below must be lower than on_above and window positive")
	}
	if p := o.Compensation; p.Enabled && (p.Gain < 0 || p.MaxShift < 0) {
		return fmt.Errorf("outdoor.compensation: gain and max_shift must not be negative")
	}
	return nil
}

// ZoneIDs returns zone identifiers in a stable order.
func (c *Config) ZoneIDs() []string {
	ids := make([]string, 0, len(c.Zones))
	for id := range c.Zones {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
