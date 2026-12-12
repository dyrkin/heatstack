// Package e2e runs the whole controller against a real MQTT broker with an
// accelerated clock.
//
// By default everything is simulated: an embedded broker plus a fake Tasmota
// device, so the tests are hermetic. To test real hardware set:
//
//	E2E_HARDWARE=1                 explicit confirmation: relays WILL switch
//	E2E_BROKER=tcp://host:1883     broker the Sonoff is connected to
//	E2E_MQTT_USER / E2E_MQTT_PASSWORD
//	E2E_TASMOTA_TOPIC=heating_device    the device's Tasmota Topic
//	E2E_RELAYS=1,2,3               relays the tests may switch (at least 2)
//
// Sensors are always simulated (published on private test topics) and the
// controller uses its own topic namespace and discovery prefix, so Home
// Assistant entities are not affected. Actuators on the listed relays WILL
// move: disconnect them or accept that.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	paho "github.com/eclipse/paho.mqtt.golang"
	mochi "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/hooks/auth"
	"github.com/mochi-mqtt/server/v2/listeners"

	"heatstack/internal/config"
	"heatstack/internal/heating"
	"heatstack/internal/mqtt"
	"heatstack/internal/state"
)

// timeScale is how many simulated seconds pass per real second.
const timeScale = 600

const (
	baseTopic       = "heatstack-e2e"
	discoveryPrefix = "heatstack-e2e-discovery"
	sensorPrefix    = baseTopic + "/z2m/"
)

type harness struct {
	t        *testing.T
	hardware bool
	tasmota  string
	relays   []int
	obs      paho.Client
	fake     *fakeTasmota

	mu   sync.Mutex
	vals map[string]string

	tempMu sync.Mutex
	temps  map[string]float64 // sensors currently being reported

	ctrlDone chan struct{}
	cancel   context.CancelFunc
}

func TestHeatingEndToEnd(t *testing.T) {
	h := newHarness(t)
	a, b := "e2e_a", "e2e_b"
	r1, r2 := h.relays[0], h.relays[1]

	t.Run("publishes home assistant discovery", func(t *testing.T) {
		raw := h.waitValue(discoveryPrefix+"/climate/heatstack_e2e_a/config", nonEmpty)
		var d map[string]any
		if err := json.Unmarshal([]byte(raw), &d); err != nil || d["temperature_command_topic"] == nil {
			t.Fatalf("bad climate discovery payload: %v %s", err, raw)
		}
		h.waitValue(discoveryPrefix+"/select/heatstack_e2e_a_sensor/config", nonEmpty)
		h.waitValue(discoveryPrefix+"/select/heatstack_e2e_a_relay/config", nonEmpty)
		h.waitValue(discoveryPrefix+"/number/heatstack_e2e_a_hysteresis/config", nonEmpty)
		h.waitValue(discoveryPrefix+"/sensor/heatstack_e2e_a_reason/config", nonEmpty)
	})

	t.Run("cold room opens its valve", func(t *testing.T) {
		h.setTemp("sa", 18)
		h.waitRelay(r1, "ON")
		h.waitZone(a, "action", "heating")
		h.waitZone(a, "actuator", "open") // opening delay elapses on the accelerated clock
		h.waitZone(a, "status", "ok")
	})

	t.Run("minimum on time holds the valve", func(t *testing.T) {
		h.setTemp("sa", 24)
		h.holdRelay(r1, "ON", 300*time.Millisecond)
		h.waitRelay(r1, "OFF")
		h.waitZone(a, "actuator", "closed")
	})

	t.Run("minimum off time delays restart", func(t *testing.T) {
		h.setTemp("sa", 18)
		h.holdRelay(r1, "OFF", 400*time.Millisecond)
		h.waitRelay(r1, "ON")
	})

	t.Run("zones are independent", func(t *testing.T) {
		if got := h.relayState(r2); got == "ON" {
			t.Fatalf("relay %d of zone %s switched on by zone %s", r2, b, a)
		}
	})

	t.Run("target and mode from home assistant", func(t *testing.T) {
		h.setTemp("sa", 22)
		h.waitRelay(r1, "OFF")
		h.pub(zoneTopic(a, "target_temperature/set"), "25")
		h.waitRelay(r1, "ON")
		h.waitZone(a, "target_temperature", "25")
		h.pub(zoneTopic(a, "mode/set"), "off")
		h.waitRelay(r1, "OFF")
		h.waitZone(a, "mode", "off")
		h.pub(zoneTopic(a, "target_temperature/set"), "99") // out of bounds, ignored
		time.Sleep(200 * time.Millisecond)
		h.waitZone(a, "target_temperature", "25")
		h.pub(zoneTopic(a, "mode/set"), "heat")
		h.waitRelay(r1, "ON")
	})

	t.Run("sensor mapping from home assistant", func(t *testing.T) {
		h.pub(zoneTopic(a, "target_temperature/set"), "21")
		h.setTemp("sa", 25) // warm
		h.setTemp("sb", 15) // cold
		h.waitRelay(r1, "OFF")
		h.pub(zoneTopic(a, "sensor/set"), "sb")
		h.waitZone(a, "sensor", "sb")
		h.waitRelay(r1, "ON")
		h.pub(zoneTopic(a, "sensor/set"), "nonexistent")
		time.Sleep(200 * time.Millisecond)
		h.waitZone(a, "sensor", "sb")
		h.pub(zoneTopic(a, "sensor/set"), "sa")
		h.waitRelay(r1, "OFF")
	})

	t.Run("relay mapping from home assistant", func(t *testing.T) {
		h.setTemp("sa", 15) // cold, zone a heats on its current relay
		h.waitRelay(r1, "ON")
		label := func(r int) string { return fmt.Sprintf("d1/%d", r) }
		h.pub(zoneTopic(a, "relay/set"), label(r2)) // taken by zone b: rejected
		time.Sleep(200 * time.Millisecond)
		h.waitZone(a, "relay", label(r1))
		if len(h.relays) < 3 {
			t.Skip("need a third free relay to test remapping")
		}
		r3 := h.relays[2]
		h.pub(zoneTopic(a, "relay/set"), label(r3))
		h.waitZone(a, "relay", label(r3))
		h.waitRelay(r3, "ON")
		h.waitRelay(r1, "OFF") // abandoned relay is released
		h.pub(zoneTopic(a, "relay/set"), label(r1))
		h.waitRelay(r1, "ON")
		h.waitRelay(r3, "OFF")
	})

	t.Run("stale sensor switches valve off", func(t *testing.T) {
		h.setTemp("sa", 15)
		h.waitRelay(r1, "ON")
		h.silence("sa")
		h.waitRelayFor(r1, "OFF", 15*time.Second)
		h.waitZone(a, "status", "sensor_unavailable")
	})

	t.Run("sensor recovery resumes heating", func(t *testing.T) {
		h.setTemp("sa", 15)
		h.waitRelay(r1, "ON")
		h.waitZone(a, "status", "ok")
	})

	t.Run("offline device is reported", func(t *testing.T) {
		if h.hardware {
			t.Skip("cannot take real hardware offline")
		}
		h.fake.setOnline(false)
		h.waitZone(a, "status", "device_offline")
		h.fake.setOnline(true)
		h.waitZone(a, "status", "ok")
	})

	t.Run("shutdown switches relays off", func(t *testing.T) {
		h.waitRelay(r1, "ON")
		h.cancel()
		select {
		case <-h.ctrlDone:
		case <-time.After(5 * time.Second):
			t.Fatal("controller did not stop")
		}
		h.waitRelay(r1, "OFF")
	})
}

func nonEmpty(v string) bool { return v != "" }

// ---- harness ----

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, vals: map[string]string{}, temps: map[string]float64{}}
	broker, user, pass := os.Getenv("E2E_BROKER"), os.Getenv("E2E_MQTT_USER"), os.Getenv("E2E_MQTT_PASSWORD")
	h.hardware = os.Getenv("E2E_HARDWARE") == "1"
	h.tasmota, h.relays = "e2e_heating", []int{1, 2, 3}

	if h.hardware {
		h.tasmota = os.Getenv("E2E_TASMOTA_TOPIC")
		h.relays = parseRelays(os.Getenv("E2E_RELAYS"))
		if broker == "" || h.tasmota == "" || len(h.relays) < 2 {
			t.Fatal("hardware mode needs E2E_BROKER, E2E_TASMOTA_TOPIC and E2E_RELAYS (at least 2 relays)")
		}
		t.Logf("HARDWARE MODE: switching relays %v of %s", h.relays, h.tasmota)
	} else {
		broker = startBroker(t)
	}

	h.obs = h.connect("e2e-observer", broker, user, pass)
	for _, f := range []string{"stat/" + h.tasmota + "/+", "tele/" + h.tasmota + "/LWT", baseTopic + "/zones/#", discoveryPrefix + "/#"} {
		h.obs.Subscribe(f, 1, func(_ paho.Client, m paho.Message) {
			h.mu.Lock()
			h.vals[m.Topic()] = string(m.Payload())
			h.mu.Unlock()
		})
	}
	if !h.hardware {
		h.fake = newFakeTasmota(t, h, broker)
	}
	t.Cleanup(func() {
		for _, r := range h.relays {
			h.pub(fmt.Sprintf("cmnd/%s/POWER%d", h.tasmota, r), "OFF")
		}
		h.obs.Disconnect(250)
	})

	h.clearRetained()
	h.resetRelays()
	h.startController(broker, user, pass)
	go h.reportTemps()
	return h
}

func parseRelays(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ",") {
		if n, err := strconv.Atoi(strings.TrimSpace(p)); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	return out
}

func startBroker(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	srv := mochi.New(&mochi.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	_ = srv.AddHook(new(auth.AllowHook), nil)
	if err := srv.AddListener(listeners.NewTCP(listeners.Config{ID: "e2e", Address: addr})); err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve() }()
	t.Cleanup(func() { _ = srv.Close() })
	return "tcp://" + addr
}

func (h *harness) connect(id, broker, user, pass string) paho.Client {
	o := paho.NewClientOptions().AddBroker(broker).SetClientID(id).SetUsername(user).SetPassword(pass).SetCleanSession(true)
	c := paho.NewClient(o)
	if tok := c.Connect(); !tok.WaitTimeout(10*time.Second) || tok.Error() != nil {
		h.t.Fatalf("connect %s to %s: %v", id, broker, tok.Error())
	}
	return c
}

// clearRetained removes retained leftovers of earlier runs from the test
// namespaces so they cannot satisfy waits.
func (h *harness) clearRetained() {
	time.Sleep(500 * time.Millisecond)
	h.mu.Lock()
	var stale []string
	for topic := range h.vals {
		if strings.HasPrefix(topic, baseTopic+"/") || strings.HasPrefix(topic, discoveryPrefix+"/") {
			stale = append(stale, topic)
		}
	}
	h.mu.Unlock()
	for _, topic := range stale {
		h.obs.Publish(topic, 1, true, "").Wait()
	}
	time.Sleep(300 * time.Millisecond)
	h.mu.Lock()
	h.vals = map[string]string{}
	h.mu.Unlock()
}

func (h *harness) startController(broker, user, pass string) {
	cfg := &config.Config{
		MQTT:      config.MQTT{Broker: broker, Username: user, Password: pass, ClientID: "heatstack-e2e", DiscoveryPrefix: discoveryPrefix, BaseTopic: baseTopic},
		StatePath: filepath.Join(h.t.TempDir(), "state.json"),
		Sensors: map[string]config.Sensor{
			"sa": {Topic: sensorPrefix + "sa", Field: "temperature"},
			"sb": {Topic: sensorPrefix + "sb", Field: "temperature"},
		},
		Devices: map[string]config.Device{"d1": {Topic: h.tasmota, Channels: 4}},
		Zones: map[string]config.Zone{
			"e2e_a": {Name: "E2E A", Sensor: "sa", Device: "d1", Relay: h.relays[0], TargetTemperature: 21, Hysteresis: 0.5},
			"e2e_b": {Name: "E2E B", Sensor: "sb", Device: "d1", Relay: h.relays[1], TargetTemperature: 21, Hysteresis: 0.5},
		},
		// Durations are simulated time; see timeScale.
		Timing: config.Timing{
			SensorTimeout: 60 * time.Minute, ActuatorOpeningDelay: 3 * time.Minute, ActuatorClosingDelay: 3 * time.Minute,
			MinRelayOnTime: 20 * time.Minute, MinRelayOffTime: 20 * time.Minute, TurnOnStagger: 5 * time.Second,
			RelayRetry: 5 * time.Minute, RelayStateTimeout: 5 * time.Minute,
		},
		Bounds: config.TemperatureBounds{MinValid: -10, MaxValid: 50, MinTarget: 5, MaxTarget: 30},
	}
	if err := cfg.Validate(); err != nil {
		h.t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	mq := mqtt.New(mqtt.Options{
		Broker: broker, Username: user, Password: pass, ClientID: cfg.MQTT.ClientID,
		WillTopic: baseTopic + "/status", WillPayload: "offline",
	}, log)
	ctrl, err := heating.NewController(cfg, mq, state.New(cfg.StatePath), log, false)
	if err != nil {
		h.t.Fatal(err)
	}
	ctrl.SetClock(heating.ScaledClock(timeScale), timeScale)
	ctrl.Setup()
	mq.Connect()

	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.ctrlDone = make(chan struct{})
	go func() {
		ctrl.Run(ctx)
		close(h.ctrlDone)
	}()
	h.t.Cleanup(func() {
		cancel()
		<-h.ctrlDone
		mq.Close(baseTopic+"/status", "offline")
	})
}

func (h *harness) resetRelays() {
	for _, r := range h.relays {
		h.pub(fmt.Sprintf("cmnd/%s/POWER%d", h.tasmota, r), "OFF")
	}
	for _, r := range h.relays {
		h.waitRelay(r, "OFF")
	}
}

func (h *harness) pub(topic, payload string) {
	if tok := h.obs.Publish(topic, 1, false, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		h.t.Fatalf("publish %s: %v", topic, tok.Error())
	}
}

func zoneTopic(zone, name string) string { return baseTopic + "/zones/" + zone + "/" + name }

func (h *harness) get(topic string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.vals[topic]
}

func (h *harness) relayTopic(r int) string { return fmt.Sprintf("stat/%s/POWER%d", h.tasmota, r) }
func (h *harness) relayState(r int) string { return h.get(h.relayTopic(r)) }

func (h *harness) waitValue(topic string, ok func(string) bool) string {
	h.t.Helper()
	return h.waitValueFor(topic, ok, 8*time.Second)
}

func (h *harness) waitValueFor(topic string, ok func(string) bool, d time.Duration) string {
	h.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if v := h.get(topic); ok(v) {
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
	h.t.Fatalf("timeout waiting for %s (last value %q)", topic, h.get(topic))
	return ""
}

func (h *harness) waitRelay(r int, want string) { h.t.Helper(); h.waitRelayFor(r, want, 8*time.Second) }

func (h *harness) waitRelayFor(r int, want string, d time.Duration) {
	h.t.Helper()
	h.waitValueFor(h.relayTopic(r), func(v string) bool { return v == want }, d)
}

func (h *harness) waitZone(zone, name, want string) {
	h.t.Helper()
	h.waitValue(zoneTopic(zone, name), func(v string) bool { return v == want })
}

// holdRelay fails if the relay leaves the given state during d.
func (h *harness) holdRelay(r int, want string, d time.Duration) {
	h.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if got := h.relayState(r); got != want {
			h.t.Fatalf("relay %d left %s early (now %q)", r, want, got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// setTemp starts (or updates) reporting a temperature for a sensor.
func (h *harness) setTemp(sensor string, v float64) {
	h.tempMu.Lock()
	h.temps[sensor] = v
	h.tempMu.Unlock()
	h.publishTemp(sensor, v)
}

func (h *harness) silence(sensor string) {
	h.tempMu.Lock()
	delete(h.temps, sensor)
	h.tempMu.Unlock()
}

func (h *harness) publishTemp(sensor string, v float64) {
	h.obs.Publish(sensorPrefix+sensor, 1, false, fmt.Sprintf(`{"temperature": %g}`, v))
}

// reportTemps keeps active sensors fresh like a real Zigbee heartbeat.
func (h *harness) reportTemps() {
	t := time.NewTicker(500 * time.Millisecond)
	defer t.Stop()
	for {
		select {
		case <-h.ctrlDone:
			return
		case <-t.C:
			h.tempMu.Lock()
			snap := map[string]float64{}
			for k, v := range h.temps {
				snap[k] = v
			}
			h.tempMu.Unlock()
			for k, v := range snap {
				h.publishTemp(k, v)
			}
		}
	}
}

// ---- fake Tasmota ----

type fakeTasmota struct {
	c     paho.Client
	topic string
	mu    sync.Mutex
	power map[int]string
}

func newFakeTasmota(t *testing.T, h *harness, broker string) *fakeTasmota {
	f := &fakeTasmota{topic: h.tasmota, power: map[int]string{}}
	f.c = h.connect("e2e-fake-tasmota", broker, "", "")
	f.c.Subscribe("cmnd/"+f.topic+"/+", 1, func(_ paho.Client, m paho.Message) {
		name := m.Topic()[strings.LastIndex(m.Topic(), "/")+1:]
		n, err := strconv.Atoi(strings.TrimPrefix(name, "POWER"))
		if err != nil || !strings.HasPrefix(name, "POWER") {
			return
		}
		go f.handle(n, strings.ToUpper(string(m.Payload())))
	})
	f.setOnline(true)
	t.Cleanup(func() { f.c.Disconnect(250) })
	return f
}

func (f *fakeTasmota) handle(n int, payload string) {
	f.mu.Lock()
	if payload == "ON" || payload == "OFF" {
		f.power[n] = payload
	}
	state := f.power[n]
	if state == "" {
		state = "OFF"
	}
	f.mu.Unlock()
	f.c.Publish(fmt.Sprintf("stat/%s/POWER%d", f.topic, n), 1, false, state).Wait()
}

func (f *fakeTasmota) setOnline(on bool) {
	p := "Offline"
	if on {
		p = "Online"
	}
	f.c.Publish("tele/"+f.topic+"/LWT", 1, true, p).Wait()
}
