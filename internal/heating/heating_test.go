package heating

import (
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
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
	if got, _ := mq.last("heatstack/zones/room/average_temperature"); got != "19.5" {
		t.Errorf("average temperature state = %q", got)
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

func TestRoomAverageTemperatureUses24HourWindow(t *testing.T) {
	c, mq, now := newTestController(t)
	c.cfg.Timing.SensorTimeout = 48 * time.Hour
	c.onSensor("s1", sensorMsg(`{"temperature":19.5}`))
	c.Evaluate()
	*now = now.Add(24 * time.Hour)
	c.onSensor("s1", sensorMsg(`{"temperature":20.5}`))
	c.Evaluate()
	want := 19.5 + (1-math.Exp(-1))*1
	if got := c.roomAverages["room"].value; math.Abs(got-want) > 1e-9 {
		t.Errorf("24-hour average = %v, want %v", got, want)
	}
	if got, _ := mq.last("heatstack/zones/room/average_temperature"); got != "20.1" {
		t.Errorf("published average temperature = %q, want 20.1", got)
	}

	c.publishDiscovery()
	var discovery map[string]any
	for _, p := range mq.pubs {
		if p.topic == "homeassistant/sensor/heatstack_room_average_temperature/config" {
			if err := json.Unmarshal([]byte(p.payload), &discovery); err != nil {
				t.Fatal(err)
			}
		}
	}
	if got := discovery["state_topic"]; got != "heatstack/zones/room/average_temperature" {
		t.Errorf("average discovery state topic = %v", got)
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

	c2, mq2, _ := newControllerWithStore(t, cfg, state.New(filepath.Join(dir, "state.json")))
	if !c2.sensors["s1"].hasData || c2.sensors["s1"].value != 19.5 {
		t.Fatalf("recent sensor reading was not restored")
	}
	if c2.sensors["s1"].at != *now {
		t.Fatalf("restored sensor timestamp = %v, want %v", c2.sensors["s1"].at, *now)
	}
	c2.Evaluate()
	if got, _ := mq2.last("heatstack/zones/room/average_temperature"); got != "19.5" {
		t.Errorf("restored average temperature = %q, want 19.5", got)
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

func TestDecideOutdoor(t *testing.T) {
	base := Input{Mode: ModeHeat, Target: 21, Hysteresis: 0.5, TempValid: true, Temp: 20.8}
	if Decide(base).On {
		t.Error("inside band must not start heating without lead")
	}
	in := base
	in.Lead = 0.4
	if !Decide(in).On {
		t.Error("positive lead must start heating earlier")
	}
	in.Lead = 5
	in.Temp = 21.45
	if Decide(in).On {
		t.Error("lead must be capped below the turn-off threshold")
	}
	in = base
	in.Temp, in.Lead = 20.4, -0.2
	if Decide(in).On {
		t.Error("negative lead must start heating later")
	}
	in = base
	in.Temp, in.Summer = 19, true
	if Decide(in).On {
		t.Error("summer must suppress heating")
	}
	in.Mode, in.Frost, in.Temp = ModeOff, 8, 7
	if !Decide(in).On {
		t.Error("frost protection must work in summer")
	}
}

func TestAverageRestartsAfterGap(t *testing.T) {
	var a average
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a.add(10, t0, time.Hour, 2*time.Hour)
	a.add(20, t0.Add(time.Hour), time.Hour, 2*time.Hour)
	if a.value <= 10 || a.value >= 20 {
		t.Errorf("average should move towards new sample, got %v", a.value)
	}
	a.add(30, t0.Add(10*time.Hour), time.Hour, 2*time.Hour)
	if a.value != 30 || !a.since.Equal(t0.Add(10*time.Hour)) {
		t.Errorf("gap must restart the average, got %+v", a)
	}
}

func newOutdoorController(t *testing.T, o config.Outdoor) (*Controller, *fakeMQ, *time.Time) {
	t.Helper()
	o.Sensor = "out"
	o.MinValid, o.MaxValid = -40, 50
	o.Smoothing = 30 * time.Minute
	o.SummerLockout.Window = time.Hour
	timing := timingForTest()
	timing.SensorTimeout = 3 * time.Hour
	cfg := &config.Config{
		MQTT: config.MQTT{BaseTopic: "heatstack", DiscoveryPrefix: "homeassistant"},
		Sensors: map[string]config.Sensor{
			"s1":  {Topic: "z2m/s1", Field: "temperature"},
			"out": {Topic: "z2m/out", Field: "temperature"},
		},
		Devices: map[string]config.Device{"d1": {Topic: "heating_device", Channels: 4}},
		Zones: map[string]config.Zone{
			"room": {Name: "Room", Sensor: "s1", Device: "d1", Relay: 2, TargetTemperature: 21, Hysteresis: 0.5},
		},
		Timing:  timing,
		Safety:  config.Safety{FrostProtection: 8},
		Bounds:  config.TemperatureBounds{MinValid: -10, MaxValid: 50, MinTarget: 5, MaxTarget: 30},
		Outdoor: o,
	}
	return newControllerWithStore(t, cfg, state.New(filepath.Join(t.TempDir(), "state.json")))
}

func outdoorMsg(v string) mqtt.Message {
	return mqtt.Message{Topic: "z2m/out", Payload: []byte(`{"temperature":` + v + `}`)}
}

func TestOutdoorCompensationPreheats(t *testing.T) {
	c, mq, _ := newOutdoorController(t, config.Outdoor{
		Compensation: config.Compensation{Enabled: true, Reference: 10, Gain: 0.05, MaxShift: 0.5},
	})
	c.onSensor("out", outdoorMsg("-10"))
	c.onSensor("s1", sensorMsg(`{"temperature": 20.8}`)) // inside the 20.5..21.5 band
	c.Evaluate()
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "ON" {
		t.Fatalf("cold outdoor must start heating early, got %q", got)
	}
	if got, _ := mq.last("heatstack/zones/room/reason"); got != "preheating" {
		t.Errorf("reason = %q", got)
	}
	if got, _ := mq.last("heatstack/zones/room/attributes"); got != `{"outdoor_compensation":0.5,"outdoor_temperature":-10}` {
		t.Errorf("attributes = %q", got)
	}
	if got, _ := mq.last("heatstack/outdoor/temperature"); got != "-10" {
		t.Errorf("outdoor temperature = %q", got)
	}
}

func TestOutdoorIgnoredWhenStaleOrImplausible(t *testing.T) {
	c, mq, now := newOutdoorController(t, config.Outdoor{
		Compensation: config.Compensation{Enabled: true, Reference: 10, Gain: 0.05, MaxShift: 0.5},
	})
	c.onSensor("out", outdoorMsg("-10"))
	*now = now.Add(4 * time.Hour) // outdoor reading becomes stale
	c.onSensor("s1", sensorMsg(`{"temperature": 20.8}`))
	c.Evaluate()
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got == "ON" {
		t.Error("stale outdoor reading must not change control")
	}
	c.onSensor("out", outdoorMsg("-99"))
	c.Evaluate()
	if got, _ := mq.last("heatstack/outdoor/temperature"); got != "None" {
		t.Errorf("implausible outdoor reading published as %q", got)
	}
}

func TestSummerLockout(t *testing.T) {
	c, mq, now := newOutdoorController(t, config.Outdoor{
		SummerLockout: config.SummerLockout{Enabled: true, OnAbove: 17, OffBelow: 15},
	})
	feed := func(outdoor string) {
		c.onSensor("out", mqtt.Message{Topic: "z2m/out", Payload: []byte(`{"temperature":` + outdoor + `,"last_seen":` +
			strconv.FormatInt(now.UnixMilli(), 10) + `}`)})
		c.onSensor("s1", mqtt.Message{Topic: "z2m/s1", Payload: []byte(`{"temperature":19,"last_seen":` +
			strconv.FormatInt(now.UnixMilli(), 10) + `}`)})
		c.Evaluate()
	}
	feed("22")
	if got, _ := mq.last("heatstack/outdoor/season"); got != "winter" {
		t.Fatalf("season must wait for a full window, got %q", got)
	}
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "ON" {
		t.Fatalf("heating expected before summer starts, got %q", got)
	}
	*now = now.Add(61 * time.Minute)
	feed("22")
	if got, _ := mq.last("heatstack/outdoor/season"); got != "summer" {
		t.Fatalf("season = %q, want summer", got)
	}
	*now = now.Add(11 * time.Minute) // past the minimum on/off times
	feed("22")
	if got, _ := mq.last("heatstack/zones/room/reason"); got != "summer_lockout" {
		t.Errorf("reason = %q", got)
	}
	if got, _ := mq.last("cmnd/heating_device/POWER2"); got != "OFF" {
		t.Errorf("summer must switch heating off, got %q", got)
	}
	for i := 0; i < 6; i++ { // average falls below off_below
		*now = now.Add(30 * time.Minute)
		feed("5")
	}
	if got, _ := mq.last("heatstack/outdoor/season"); got != "winter" {
		t.Errorf("season = %q, want winter", got)
	}
}

func TestOutdoorSensorNotSelectableForZone(t *testing.T) {
	c, _, _ := newOutdoorController(t, config.Outdoor{})
	c.onSensorSet("room", mqtt.Message{Payload: []byte("out")})
	if c.zones["room"].sensorID != "s1" {
		t.Error("outdoor sensor must not be assignable to a zone")
	}
	for _, o := range c.sensorOptions() {
		if o == "out" {
			t.Error("outdoor sensor listed as a zone sensor option")
		}
	}
}

func TestOutdoorHistoryCSV(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.csv")
	c, _, now := newOutdoorController(t, config.Outdoor{HistoryPath: path, HistoryInterval: 10 * time.Minute})
	c.onSensor("out", outdoorMsg("3.5"))
	c.onSensor("s1", sensorMsg(`{"temperature": 19.5}`))
	c.Evaluate()
	c.Evaluate() // within the interval: no second sample
	*now = now.Add(11 * time.Minute)
	c.onSensor("s1", sensorMsg(`{"temperature": 19.7}`))
	c.Evaluate()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "time,zone,room_temp") {
		t.Fatalf("unexpected history:\n%s", raw)
	}
	if !strings.Contains(lines[1], ",room,19.50,21,0.5,3.50,") {
		t.Errorf("row = %q", lines[1])
	}
}
