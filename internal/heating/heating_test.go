package heating

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"heatstack/internal/config"
	"heatstack/internal/mqtt"
	"heatstack/internal/state"
)

func TestDecideHysteresis(t *testing.T) {
	base := Input{Mode: ModeHeat, Target: 21, Hysteresis: 0.5, TempValid: true}
	cases := []struct {
		name    string
		temp    float64
		current bool
		want    bool
	}{
		{"below band turns on", 20.5, false, true},
		{"above band turns off", 21.5, true, false},
		{"inside band keeps off", 21.0, false, false},
		{"inside band keeps on", 21.0, true, true},
	}
	for _, tc := range cases {
		in := base
		in.Temp, in.Current = tc.temp, tc.current
		if got := Decide(in).On; got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestDecideSafety(t *testing.T) {
	d := Decide(Input{Mode: ModeHeat, Target: 21, Hysteresis: 0.5, Current: true})
	if d.On || !d.Forced {
		t.Errorf("invalid sensor must force off, got %+v", d)
	}
	d = Decide(Input{Mode: ModeOff, Target: 21, Hysteresis: 0.5, Frost: 8, Temp: 7, TempValid: true})
	if !d.On {
		t.Errorf("frost protection must heat in off mode")
	}
	d = Decide(Input{Mode: ModeOff, Target: 21, Hysteresis: 0.5, Frost: 8, Temp: 15, TempValid: true, Current: true})
	if d.On {
		t.Errorf("off mode must not heat above frost band")
	}
}

func TestApplyMinTimes(t *testing.T) {
	min := 10 * time.Minute
	if !ApplyMinTimes(Decision{On: false}, true, time.Minute, min, min) {
		t.Error("should hold on during minimum on time")
	}
	if ApplyMinTimes(Decision{On: true}, false, time.Minute, min, min) {
		t.Error("should hold off during minimum off time")
	}
	if ApplyMinTimes(Decision{On: false, Forced: true}, true, time.Second, min, min) {
		t.Error("forced decisions bypass minimum times")
	}
}

type pub struct {
	topic, payload string
	retain         bool
}

type fakeMQ struct{ pubs []pub }

func (f *fakeMQ) Publish(topic string, retain bool, payload string) error {
	f.pubs = append(f.pubs, pub{topic, payload, retain})
	return nil
}
func (f *fakeMQ) Subscribe(string, mqtt.Handler) {}
func (f *fakeMQ) OnConnect(func())               {}

func (f *fakeMQ) last(topic string) (string, bool) {
	for i := len(f.pubs) - 1; i >= 0; i-- {
		if f.pubs[i].topic == topic {
			return f.pubs[i].payload, true
		}
	}
	return "", false
}

func newTestController(t *testing.T) (*Controller, *fakeMQ, *time.Time) {
	t.Helper()
	cfg := &config.Config{
		MQTT:    config.MQTT{BaseTopic: "heatstack", DiscoveryPrefix: "homeassistant"},
		Sensors: map[string]config.Sensor{"s1": {Topic: "z2m/s1", Field: "temperature"}},
		Devices: map[string]config.Device{"d1": {Topic: "heating_device", Channels: 4}},
		Zones: map[string]config.Zone{
			"room": {Name: "Room", Sensor: "s1", Device: "d1", Relay: 2, TargetTemperature: 21, Hysteresis: 0.5},
		},
		Timing: config.Timing{
			SensorTimeout: time.Hour, ActuatorOpeningDelay: 3 * time.Minute, ActuatorClosingDelay: 3 * time.Minute,
			RelayRetry: 30 * time.Second, RelayStateTimeout: 2 * time.Minute,
		},
		Bounds: config.TemperatureBounds{MinValid: -10, MaxValid: 50, MinTarget: 5, MaxTarget: 30},
	}
	mq := &fakeMQ{}
	c, err := NewController(cfg, mq, state.New(filepath.Join(t.TempDir(), "state.json")),
		slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, mq, &now
}

func timingForTest() config.Timing {
	return config.Timing{
		SensorTimeout: time.Hour, ActuatorOpeningDelay: 3 * time.Minute, ActuatorClosingDelay: 3 * time.Minute,
		RelayRetry: 30 * time.Second, RelayStateTimeout: 2 * time.Minute,
	}
}

func newControllerWithStore(t *testing.T, cfg *config.Config, store *state.Store) (*Controller, *fakeMQ, *time.Time) {
	t.Helper()
	mq := &fakeMQ{}
	c, err := NewController(cfg, mq, store, slog.New(slog.NewTextHandler(io.Discard, nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	return c, mq, &now
}

func sensorMsg(payload string) mqtt.Message {
	return mqtt.Message{Topic: "z2m/s1", Payload: []byte(payload)}
}

func TestControllerHeatsAndStopsOnStaleSensor(t *testing.T) {
	c, mq, now := newTestController(t)
	const cmd = "cmnd/heating_device/POWER2"

	c.onSensor("s1", sensorMsg(`{"temperature": 19.5}`))
	c.Evaluate()
	if got, _ := mq.last(cmd); got != "ON" {
		t.Fatalf("expected ON command, got %q", got)
	}

	c.onDeviceStat("d1", mqtt.Message{Topic: "stat/heating_device/POWER2", Payload: []byte("ON")})
	*now = now.Add(2 * time.Hour) // sensor becomes stale
	c.Evaluate()
	if got, _ := mq.last(cmd); got != "OFF" {
		t.Fatalf("stale sensor must switch relay OFF, got %q", got)
	}
	if got, _ := mq.last("heatstack/zones/room/status"); got != "sensor_unavailable" {
		t.Errorf("status = %q", got)
	}
}

func TestControllerPublishesChartStates(t *testing.T) {
	c, mq, _ := newTestController(t)
	c.onSensor("s1", sensorMsg(`{"temperature":19.5}`))
	c.Evaluate()

	if got, _ := mq.last("heatstack/zones/room/temperature"); got != "19.5" {
		t.Errorf("temperature state = %q", got)
	}
	if got, _ := mq.last("heatstack/zones/room/heating"); got != "ON" {
		t.Errorf("heating state = %q", got)
	}
	if got, _ := mq.last("heatstack/zones/room/relay_state"); got != "unknown" {
		t.Errorf("relay state = %q", got)
	}

	c.onDeviceStat("d1", mqtt.Message{
		Topic:   "stat/heating_device/POWER2",
		Payload: []byte("ON"),
	})
	c.Evaluate()
	if got, _ := mq.last("heatstack/zones/room/relay_state"); got != "ON" {
		t.Errorf("reported relay state = %q", got)
	}
}

func TestControllerManualTargetChangeBypassesMinimumOffTime(t *testing.T) {
	c, mq, now := newTestController(t)
	c.cfg.Timing.MinRelayOffTime = 10 * time.Minute
	c.onSensor("s1", sensorMsg(`{"temperature": 20}`))
	c.zones["room"].desired = true
	c.zones["room"].lastChange = now.Add(-10 * time.Minute)
	c.onTargetSet("room", mqtt.Message{Payload: []byte("19")})
	c.Evaluate()
	if c.zones["room"].desired {
		t.Fatal("temperature above the lower target should turn heating off")
	}

	c.onTargetSet("room", mqtt.Message{Payload: []byte("22")})
	c.Evaluate()
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "ON" {
		t.Fatalf("manual target increase must start heating immediately, got %q", got)
	}
	if got := c.zones["room"].reason; got != "heating" {
		t.Errorf("reason = %q, want heating", got)
	}
}

func TestControllerIgnoresUntimestampedRetainedSensor(t *testing.T) {
	c, _, _ := newTestController(t)
	m := sensorMsg(`{"temperature": 19.5}`)
	m.Retained = true
	c.onSensor("s1", m)
	if c.sensors["s1"].hasData {
		t.Error("retained reading without last_seen must be ignored")
	}
}

func TestControllerRestoresRecentSensorAfterRestart(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{
		MQTT:    config.MQTT{BaseTopic: "heatstack", DiscoveryPrefix: "homeassistant"},
		Sensors: map[string]config.Sensor{"s1": {Topic: "z2m/s1", Field: "temperature"}},
		Devices: map[string]config.Device{"d1": {Topic: "heating_device", Channels: 4}},
		Zones: map[string]config.Zone{
			"room": {Name: "Room", Sensor: "s1", Device: "d1", Relay: 1, TargetTemperature: 21, Hysteresis: 0.5},
		},
		Timing: timingForTest(),
		Bounds: config.TemperatureBounds{MinValid: -10, MaxValid: 50, MinTarget: 5, MaxTarget: 30},
	}
	store := state.New(filepath.Join(dir, "state.json"))
	c1, _, now := newControllerWithStore(t, cfg, store)
	c1.onSensor("s1", sensorMsg(`{"temperature": 19.5}`))

	c2, _, _ := newControllerWithStore(t, cfg, state.New(filepath.Join(dir, "state.json")))
	if !c2.sensors["s1"].hasData || c2.sensors["s1"].value != 19.5 {
		t.Fatalf("recent sensor reading was not restored")
	}
	if c2.sensors["s1"].at != *now {
		t.Fatalf("restored sensor timestamp = %v, want %v", c2.sensors["s1"].at, *now)
	}
}

func TestControllerTargetFromHA(t *testing.T) {
	c, mq, _ := newTestController(t)
	c.onSensor("s1", sensorMsg(`{"temperature": 20.8}`))
	c.Evaluate()
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "OFF" {
		t.Fatalf("20.8 within band of 21±0.5 should stay off, got %q", got)
	}

	c.onTargetSet("room", mqtt.Message{Payload: []byte("23")})
	c.onTargetSet("room", mqtt.Message{Payload: []byte("99")}) // rejected
	c.Evaluate()
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "ON" {
		t.Errorf("raising target must request heat, got %q", got)
	}
	if got, _ := mq.last("heatstack/zones/room/target_temperature"); got != "23" {
		t.Errorf("target state = %q", got)
	}
}

func TestControllerHysteresisFromHA(t *testing.T) {
	c, mq, _ := newTestController(t)
	c.onHysteresisSet("room", mqtt.Message{Payload: []byte("1.2")})
	c.onHysteresisSet("room", mqtt.Message{Payload: []byte("0")})
	c.onSensor("s1", sensorMsg(`{"temperature": 19.8}`))
	c.Evaluate()
	if got, _ := mq.last("heatstack/zones/room/hysteresis"); got != "1.2" {
		t.Errorf("hysteresis state = %q", got)
	}
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "ON" {
		t.Errorf("temperature below target minus hysteresis must heat, got %q", got)
	}
}

func TestControllerRefreshesRelayStateAfterDeviceRecovery(t *testing.T) {
	c, mq, _ := newTestController(t)
	c.onSensor("s1", sensorMsg(`{"temperature": 18}`))
	z := c.zones["room"]
	z.desired = true
	z.reported = relayOn
	z.haveCmd = true

	c.onDeviceLWT("d1", mqtt.Message{Payload: []byte("Offline")})
	if !c.devices["d1"].offline || z.reported != relayUnknown || z.haveCmd {
		t.Fatalf("device outage did not invalidate relay state")
	}

	c.onDeviceLWT("d1", mqtt.Message{Payload: []byte("Online")})
	if c.devices["d1"].offline || len(c.pending) != 4 {
		t.Fatalf("device recovery did not request fresh relay state")
	}
	c.Evaluate()
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "ON" {
		t.Errorf("desired state was not re-applied after recovery, got %q", got)
	}
}

func TestControllerRestoresMinimumTimeAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	cfg := &config.Config{
		MQTT:    config.MQTT{BaseTopic: "heatstack", DiscoveryPrefix: "homeassistant"},
		Sensors: map[string]config.Sensor{"s1": {Topic: "z2m/s1", Field: "temperature"}},
		Devices: map[string]config.Device{"d1": {Topic: "heating_device", Channels: 4}},
		Zones: map[string]config.Zone{
			"room": {Name: "Room", Sensor: "s1", Device: "d1", Relay: 1, TargetTemperature: 21, Hysteresis: 0.5},
		},
		Timing: timingForTest(),
		Bounds: config.TemperatureBounds{MinValid: -10, MaxValid: 50, MinTarget: 5, MaxTarget: 30},
	}
	c1, _, now := newControllerWithStore(t, cfg, state.New(path))
	c1.onSensor("s1", sensorMsg(`{"temperature": 18}`))
	c1.Evaluate()
	if !c1.zones["room"].desired {
		t.Fatal("expected heat demand")
	}

	c2, _, _ := newControllerWithStore(t, cfg, state.New(path))
	z := c2.zones["room"]
	if !z.desired || !z.lastChange.Equal(*now) {
		t.Fatalf("demand not restored: desired=%v lastChange=%v", z.desired, z.lastChange)
	}
}
