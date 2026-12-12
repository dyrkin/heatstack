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
	if p := c.Safety.FailsafePulse; p != 0 && p <= c.Safety.RelayKeepalive {
		return fmt.Errorf("safety.failsafe_pulse must exceed relay_keepalive")
	}
	if p := c.Safety.FailsafePulse; p != 0 && p < 112*time.Second {
		return fmt.Errorf("safety.failsafe_pulse must be at least 112s (Tasmota PulseTime encoding)")
	}
	used := map[string]string{}
	for id, z := range c.Zones {
		if !idPattern.MatchString(id) {
			return fmt.Errorf("zone %q: id must match %s", id, idPattern)
		}
		if _, ok := c.Sensors[z.Sensor]; !ok {
			return fmt.Errorf("zone %q: unknown sensor %q", id, z.Sensor)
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

// ZoneIDs returns zone identifiers in a stable order.
func (c *Config) ZoneIDs() []string {
	ids := make([]string, 0, len(c.Zones))
	for id := range c.Zones {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}
