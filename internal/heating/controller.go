package heating

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"heatstack/internal/config"
	"heatstack/internal/mqtt"
	"heatstack/internal/state"
)

const (
	tickInterval   = 5 * time.Second
	republishEvery = 60 * time.Second
	minHysteresis  = 0.1
	maxHysteresis  = 5.0
)

type relayState int

const (
	relayUnknown relayState = iota
	relayOff
	relayOn
)

type sensor struct {
	cfg       config.Sensor
	value     float64
	at        time.Time
	hasData   bool
	available bool
}

type device struct {
	id      string
	cfg     config.Device
	offline bool // only true once Tasmota explicitly reports Offline
	lastOn  time.Time
}

type zone struct {
	id       string
	cfg      config.Zone
	sensorID string
	sensor   *sensor
	device   *device
	relay    int

	mode       Mode
	target     float64
	hysteresis float64

	desired      bool
	targetChange bool // manual target changes bypass relay minimum times once
	reason       string
	decisionKey  string
	lockUntil    time.Time
	lastChange   time.Time
	reported     relayState
	reportedAt   time.Time
	lastCmd      time.Time
	lastCmdState bool
	haveCmd      bool
	mismatchAt   time.Time
	preheat      bool // heating started early because of outdoor compensation
}

type Controller struct {
	cfg    *config.Config
	mq     mqtt.Client
	store  *state.Store
	log    *slog.Logger
	now    func() time.Time
	dryRun bool

	mu                sync.Mutex
	zones             map[string]*zone
	order             []string
	sensors           map[string]*sensor
	devices           map[string]*device
	byRelay           map[string]*zone // "device/channel"
	published         map[string]published
	pending           []command // commands queued by inbound handlers
	trigger           chan struct{}
	tick              time.Duration
	lastSensorPersist time.Time
	roomAverages      map[string]average

	// Outdoor temperature (only used when cfg.Outdoor.Sensor is set).
	smooth            average
	daily             average
	summer            bool
	outdoor           outdoorView
	lastHistory       time.Time
	waterTarget       float64
	waterAt           time.Time
	waterSeq          uint64
	waterPublishedSeq uint64
}

type published struct {
	payload string
	at      time.Time
}

func NewController(cfg *config.Config, mq mqtt.Client, store *state.Store, log *slog.Logger, dryRun bool) (*Controller, error) {
	c := &Controller{
		cfg: cfg, mq: mq, store: store, log: log, dryRun: dryRun,
		now:          time.Now,
		zones:        map[string]*zone{},
		sensors:      map[string]*sensor{},
		devices:      map[string]*device{},
		byRelay:      map[string]*zone{},
		published:    map[string]published{},
		roomAverages: map[string]average{},
		trigger:      make(chan struct{}, 1),
		order:        cfg.ZoneIDs(),
		tick:         tickInterval,
	}
	saved, err := store.Load()
	if err != nil {
		return nil, fmt.Errorf("load state: %w", err)
	}
	for id, s := range cfg.Sensors {
		c.sensors[id] = &sensor{cfg: s, available: true}
	}
	for id, d := range cfg.Devices {
		c.devices[id] = &device{id: id, cfg: d}
	}
	c.restoreOutdoor()
	relays := c.initialRelays(saved)
	for _, id := range c.order {
		zc := cfg.Zones[id]
		z := &zone{id: id, cfg: zc, mode: ModeHeat, target: zc.TargetTemperature, sensorID: zc.Sensor}
		if s, ok := saved[id]; ok {
			if s.Target >= cfg.Bounds.MinTarget && s.Target <= cfg.Bounds.MaxTarget {
				z.target = s.Target
			}
			if s.Hysteresis >= minHysteresis && s.Hysteresis <= maxHysteresis {
				z.hysteresis = s.Hysteresis
			}
			if s.Mode == string(ModeOff) || s.Mode == string(ModeHeat) {
				z.mode = Mode(s.Mode)
			}
			if _, ok := c.sensors[s.Sensor]; ok && s.Sensor != cfg.Outdoor.Sensor {
				z.sensorID = s.Sensor
			}
		}
		if z.hysteresis == 0 {
			z.hysteresis = zc.Hysteresis
		}
		z.sensor = c.sensors[z.sensorID]
		if s, ok := saved[id]; ok && s.Sensor == z.sensorID && !s.SensorAt.IsZero() {
			z.sensor.value = s.SensorValue
			z.sensor.at = s.SensorAt
			z.sensor.hasData = true
		}
		if s, ok := saved[id]; ok && !s.ChangedAt.IsZero() {
			// Keeps minimum on/off times effective across restarts.
			z.desired, z.lastChange = s.Desired, s.ChangedAt
		}
		devID, ch, _ := c.parseRelay(relays[id])
		z.device, z.relay = c.devices[devID], ch
		c.zones[id] = z
		c.byRelay[relayKey(devID, ch)] = z
	}
	return c, nil
}

func relayKey(dev string, ch int) string { return fmt.Sprintf("%s/%d", dev, ch) }

// parseRelay validates a "<device>/<channel>" label against the configured devices.
func (c *Controller) parseRelay(label string) (string, int, bool) {
	i := strings.LastIndex(label, "/")
	if i < 0 {
		return "", 0, false
	}
	d, ok := c.devices[label[:i]]
	ch, err := strconv.Atoi(label[i+1:])
	if !ok || err != nil || ch < 1 || ch > d.cfg.Channels {
		return "", 0, false
	}
	return label[:i], ch, true
}

// initialRelays picks each zone's relay from saved state, falling back to the
// configured mapping if the saved one is invalid or ambiguous.
func (c *Controller) initialRelays(saved map[string]state.ZoneState) map[string]string {
	defaults := map[string]string{}
	chosen := map[string]string{}
	seen := map[string]bool{}
	valid := true
	for _, id := range c.order {
		zc := c.cfg.Zones[id]
		defaults[id] = relayKey(zc.Device, zc.Relay)
		chosen[id] = defaults[id]
		if s, ok := saved[id]; ok && s.Relay != "" {
			if _, _, ok := c.parseRelay(s.Relay); ok {
				chosen[id] = s.Relay
			}
		}
		if seen[chosen[id]] {
			valid = false
		}
		seen[chosen[id]] = true
	}
	if !valid {
		c.log.Warn("saved relay mapping is ambiguous, using configured mapping")
		return defaults
	}
	return chosen
}

// relayOptions lists every selectable relay label in stable order.
func (c *Controller) relayOptions() []string {
	var opts []string
	for _, id := range c.sortedDevices() {
		for ch := 1; ch <= c.devices[id].cfg.Channels; ch++ {
			opts = append(opts, relayKey(id, ch))
		}
	}
	return opts
}

func (c *Controller) sensorOptions() []string {
	opts := make([]string, 0, len(c.sensors))
	for id := range c.sensors {
		if id == c.cfg.Outdoor.Sensor {
			continue
		}
		opts = append(opts, id)
	}
	sortStrings(opts)
	return opts
}

// SetClock replaces the time source and speeds the evaluation loop up by
// scale. It is meant for accelerated tests and must be called before Run.
func (c *Controller) SetClock(now func() time.Time, scale float64) {
	c.now = now
	if scale > 1 {
		c.tick = time.Duration(float64(tickInterval) / scale)
	}
}

// ScaledClock returns a clock that runs scale times faster than real time.
func ScaledClock(scale float64) func() time.Time {
	start := time.Now()
	return func() time.Time {
		return start.Add(time.Duration(float64(time.Since(start)) * scale))
	}
}

func (c *Controller) StatusTopic() string { return c.cfg.MQTT.BaseTopic + "/status" }

func (c *Controller) zoneTopic(id, name string) string {
	return fmt.Sprintf("%s/zones/%s/%s", c.cfg.MQTT.BaseTopic, id, name)
}

// Setup registers subscriptions and the reconnect hook.
func (c *Controller) Setup() {
	for id, s := range c.sensors {
		id, s := id, s
		c.mq.Subscribe(s.cfg.Topic, func(m mqtt.Message) { c.onSensor(id, m) })
		c.mq.Subscribe(s.cfg.Topic+"/availability", func(m mqtt.Message) { c.onSensorAvailability(id, m) })
	}
	for id, d := range c.devices {
		id, t := id, d.cfg.Topic
		c.mq.Subscribe("stat/"+t+"/+", func(m mqtt.Message) { c.onDeviceStat(id, m) })
		c.mq.Subscribe("tele/"+t+"/STATE", func(m mqtt.Message) { c.onDeviceState(id, m) })
		c.mq.Subscribe("tele/"+t+"/LWT", func(m mqtt.Message) { c.onDeviceLWT(id, m) })
	}
	for _, zid := range c.order {
		zid := zid
		c.mq.Subscribe(c.zoneTopic(zid, "target_temperature/set"), func(m mqtt.Message) { c.onTargetSet(zid, m) })
		c.mq.Subscribe(c.zoneTopic(zid, "hysteresis/set"), func(m mqtt.Message) { c.onHysteresisSet(zid, m) })
		c.mq.Subscribe(c.zoneTopic(zid, "mode/set"), func(m mqtt.Message) { c.onModeSet(zid, m) })
		c.mq.Subscribe(c.zoneTopic(zid, "sensor/set"), func(m mqtt.Message) { c.onSensorSet(zid, m) })
		c.mq.Subscribe(c.zoneTopic(zid, "relay/set"), func(m mqtt.Message) { c.onRelaySet(zid, m) })
	}
	c.mq.OnConnect(c.onConnect)
}

func (c *Controller) onConnect() {
	c.mu.Lock()
	c.published = map[string]published{}
	c.mu.Unlock()
	if err := c.mq.Publish(c.StatusTopic(), true, "online"); err != nil {
		c.log.Error("publish status", "err", err)
	}
	c.publishDiscovery()
	if !c.dryRun {
		c.configureDevices()
	}
	c.kick()
}

// configureDevices applies the Tasmota fail-safe and asks for current relay states.
func (c *Controller) configureDevices() {
	for _, id := range c.sortedDevices() {
		d := c.devices[id]
		for ch := 1; ch <= d.cfg.Channels; ch++ {
			if p := c.cfg.Safety.FailsafePulse; p > 0 {
				c.publish(fmt.Sprintf("cmnd/%s/PulseTime%d", d.cfg.Topic, ch), false, strconv.Itoa(100+int(p.Seconds())))
			}
			c.publish(fmt.Sprintf("cmnd/%s/POWER%d", d.cfg.Topic, ch), false, "")
		}
	}
}

func (c *Controller) sortedDevices() []string {
	ids := make([]string, 0, len(c.devices))
	for id := range c.devices {
		ids = append(ids, id)
	}
	sortStrings(ids)
	return ids
}

func (c *Controller) kick() {
	select {
	case c.trigger <- struct{}{}:
	default:
	}
}

// Run evaluates all zones until the context ends, then switches relays off.
func (c *Controller) Run(ctx context.Context) {
	t := time.NewTicker(c.tick)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			c.shutdown()
			return
		case <-t.C:
		case <-c.trigger:
		}
		c.Evaluate()
	}
}

func (c *Controller) shutdown() {
	c.log.Info("shutting down, switching all relays off")
	if c.dryRun {
		return
	}
	for _, id := range c.order {
		z := c.zones[id]
		c.publish(fmt.Sprintf("cmnd/%s/POWER%d", z.device.cfg.Topic, z.relay), false, "OFF")
	}
}

func (c *Controller) publish(topic string, retain bool, payload string) {
	if err := c.mq.Publish(topic, retain, payload); err != nil {
		c.log.Warn("publish failed", "topic", topic, "err", err)
	}
}

// ---- inbound handlers (must not block) ----

func (c *Controller) onSensor(id string, m mqtt.Message) {
	var body map[string]any
	if err := json.Unmarshal(m.Payload, &body); err != nil {
		return
	}
	s := c.sensors[id]
	raw, ok := body[s.cfg.Field]
	if !ok {
		return
	}
	v, ok := raw.(float64)
	if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
		c.log.Warn("invalid sensor value", "sensor", id, "payload", string(m.Payload))
		return
	}
	at := c.now()
	if ls, ok := parseLastSeen(body["last_seen"]); ok {
		at = ls
	} else if m.Retained {
		// A retained message without a timestamp could be arbitrarily old.
		return
	}
	c.mu.Lock()
	updated := false
	if !s.hasData || at.After(s.at) {
		s.value, s.at, s.hasData = v, at, true
		updated = true
		if id == c.cfg.Outdoor.Sensor {
			c.outdoorSampleLocked(v, at)
		}
		if c.lastSensorPersist.IsZero() || c.now().Sub(c.lastSensorPersist) >= time.Minute {
			c.persistLocked()
			c.persistOutdoorLocked()
			c.lastSensorPersist = c.now()
		}
	}
	c.mu.Unlock()
	if updated {
		c.log.Debug("temperature", "sensor", id, "value", v)
		c.kick()
	}
}

func parseLastSeen(v any) (time.Time, bool) {
	switch t := v.(type) {
	case float64:
		return time.UnixMilli(int64(t)), true
	case string:
		if ts, err := time.Parse(time.RFC3339, t); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}

func (c *Controller) onSensorAvailability(id string, m mqtt.Message) {
	p := strings.ToLower(string(m.Payload))
	var body struct {
		State string `json:"state"`
	}
	if json.Unmarshal(m.Payload, &body) == nil && body.State != "" {
		p = strings.ToLower(body.State)
	}
	c.mu.Lock()
	c.sensors[id].available = !strings.Contains(p, "offline")
	c.mu.Unlock()
	c.kick()
}

func parsePower(p string) (relayState, bool) {
	switch strings.ToUpper(strings.TrimSpace(p)) {
	case "ON":
		return relayOn, true
	case "OFF":
		return relayOff, true
	}
	return relayUnknown, false
}

func (c *Controller) setReported(devID string, ch int, st relayState) {
	z, ok := c.byRelay[relayKey(devID, ch)]
	if !ok {
		return
	}
	if z.reported != st {
		if z.reported != relayUnknown {
			z.reportedAt = c.now()
		}
		c.log.Info("relay reported", "zone", z.id, "device", devID, "relay", ch, "state", st.String())
		z.reported = st
	}
}

func (c *Controller) onDeviceStat(devID string, m mqtt.Message) {
	name := m.Topic[strings.LastIndex(m.Topic, "/")+1:]
	if !strings.HasPrefix(name, "POWER") {
		return
	}
	ch, err := strconv.Atoi(strings.TrimPrefix(name, "POWER"))
	if err != nil {
		return
	}
	st, ok := parsePower(string(m.Payload))
	if !ok {
		return
	}
	c.mu.Lock()
	c.setReported(devID, ch, st)
	c.mu.Unlock()
	c.kick()
}

func (c *Controller) onDeviceState(devID string, m mqtt.Message) {
	var body map[string]any
	if json.Unmarshal(m.Payload, &body) != nil {
		return
	}
	c.mu.Lock()
	for ch := 1; ch <= c.devices[devID].cfg.Channels; ch++ {
		if s, ok := body[fmt.Sprintf("POWER%d", ch)].(string); ok {
			if st, ok := parsePower(s); ok {
				c.setReported(devID, ch, st)
			}
		}
	}
	c.mu.Unlock()
	c.kick()
}

func (c *Controller) onDeviceLWT(devID string, m mqtt.Message) {
	offline := strings.EqualFold(strings.TrimSpace(string(m.Payload)), "offline")
	c.mu.Lock()
	d := c.devices[devID]
	wasOffline := d.offline
	if d.offline != offline {
		c.log.Warn("device availability changed", "device", devID, "offline", offline)
	}
	d.offline = offline
	if offline {
		for _, z := range c.zones {
			if z.device == d {
				// The last reported state is no longer trustworthy after
				// losing the device connection.
				z.reported = relayUnknown
				z.reportedAt = time.Time{}
				z.haveCmd = false
				z.mismatchAt = time.Time{}
			}
		}
	} else if wasOffline {
		// Request fresh state before relying on reports from before the outage.
		for ch := 1; ch <= d.cfg.Channels; ch++ {
			c.pending = append(c.pending, command{
				fmt.Sprintf("cmnd/%s/POWER%d", d.cfg.Topic, ch), "",
			})
		}
	}
	c.mu.Unlock()
	c.kick()
}

func (c *Controller) onTargetSet(id string, m mqtt.Message) {
	v, err := strconv.ParseFloat(strings.TrimSpace(string(m.Payload)), 64)
	b := c.cfg.Bounds
	if err != nil || math.IsNaN(v) || v < b.MinTarget || v > b.MaxTarget {
		c.log.Warn("rejected target", "zone", id, "payload", string(m.Payload))
		return
	}
	c.mu.Lock()
	z := c.zones[id]
	z.target = v
	z.targetChange = true
	c.persistLocked()
	c.mu.Unlock()
	c.log.Info("target changed", "zone", id, "target", v)
	c.kick()
}

func (c *Controller) onHysteresisSet(id string, m mqtt.Message) {
	v, err := strconv.ParseFloat(strings.TrimSpace(string(m.Payload)), 64)
	if err != nil || math.IsNaN(v) || v < minHysteresis || v > maxHysteresis {
		c.log.Warn("rejected hysteresis", "zone", id, "payload", string(m.Payload))
		return
	}
	c.mu.Lock()
	c.zones[id].hysteresis = v
	c.persistLocked()
	c.mu.Unlock()
	c.log.Info("hysteresis changed", "zone", id, "hysteresis", v)
	c.kick()
}

func (c *Controller) onModeSet(id string, m mqtt.Message) {
	mode := Mode(strings.ToLower(strings.TrimSpace(string(m.Payload))))
	if mode != ModeOff && mode != ModeHeat {
		c.log.Warn("rejected mode", "zone", id, "payload", string(m.Payload))
		return
	}
	c.mu.Lock()
	c.zones[id].mode = mode
	c.persistLocked()
	c.mu.Unlock()
	c.log.Info("mode changed", "zone", id, "mode", mode)
	c.kick()
}

func (c *Controller) onSensorSet(id string, m mqtt.Message) {
	sid := strings.TrimSpace(string(m.Payload))
	c.mu.Lock()
	s, ok := c.sensors[sid]
	if !ok || sid == c.cfg.Outdoor.Sensor {
		c.mu.Unlock()
		c.log.Warn("rejected sensor", "zone", id, "payload", sid)
		return
	}
	z := c.zones[id]
	z.sensorID, z.sensor = sid, s
	delete(c.roomAverages, id)
	c.persistLocked()
	c.mu.Unlock()
	c.log.Info("sensor mapping changed", "zone", id, "sensor", sid)
	c.kick()
}

func (c *Controller) onRelaySet(id string, m mqtt.Message) {
	label := strings.TrimSpace(string(m.Payload))
	devID, ch, ok := c.parseRelay(label)
	c.mu.Lock()
	z := c.zones[id]
	if !ok || c.byRelay[label] != nil && c.byRelay[label] != z {
		c.mu.Unlock()
		c.log.Warn("rejected relay", "zone", id, "payload", label)
		return
	}
	if c.byRelay[label] == z {
		c.mu.Unlock()
		return
	}
	// Release the old relay: it must be switched off because nothing controls it any more.
	oldDev, oldRelay := z.device, z.relay
	delete(c.byRelay, relayKey(oldDev.id, oldRelay))
	if !c.dryRun {
		c.pending = append(c.pending, command{fmt.Sprintf("cmnd/%s/POWER%d", oldDev.cfg.Topic, oldRelay), "OFF"})
	}
	z.device, z.relay = c.devices[devID], ch
	c.byRelay[label] = z
	z.reported, z.reportedAt, z.haveCmd, z.mismatchAt = relayUnknown, time.Time{}, false, time.Time{}
	if !c.dryRun {
		c.pending = append(c.pending, command{fmt.Sprintf("cmnd/%s/POWER%d", z.device.cfg.Topic, ch), ""})
	}
	c.persistLocked()
	c.mu.Unlock()
	c.log.Info("relay mapping changed", "zone", id, "relay", label)
	c.kick()
}

func (c *Controller) persistLocked() {
	snap := map[string]state.ZoneState{}
	for id, z := range c.zones {
		snap[id] = state.ZoneState{
			Target: z.target, Hysteresis: z.hysteresis, Mode: string(z.mode),
			Sensor: z.sensorID, Relay: relayKey(z.device.id, z.relay),
			SensorValue: z.sensor.value, SensorAt: z.sensor.at,
			Desired: z.desired, ChangedAt: z.lastChange,
		}
	}
	if err := c.store.Save(snap); err != nil {
		c.log.Error("persist state", "err", err)
	}
}

// ---- control loop ----

func (c *Controller) tempValid(s *sensor, now time.Time) (float64, bool) {
	b := c.cfg.Bounds
	ok := s.hasData && s.available &&
		now.Sub(s.at) <= c.cfg.Timing.SensorTimeout &&
		s.value >= b.MinValid && s.value <= b.MaxValid
	return s.value, ok
}

// Evaluate recomputes every zone, sends needed relay commands and publishes state.
func (c *Controller) Evaluate() {
	now := c.now()
	type outbound struct {
		topic, payload string
		retain         bool
	}
	var out []outbound

	c.mu.Lock()
	for _, p := range c.pending {
		out = append(out, outbound{p.topic, p.payload, false})
	}
	c.pending = nil
	ov := c.outdoorViewLocked(now)
	c.outdoor = ov
	water := recommendWaterTemperature(c.cfg.Water, c.zoneList(), ov)
	if c.shouldPublishWater(water.temperature, now) {
		c.waterTarget = water.temperature
		c.waterAt = now
		c.waterSeq++
	}
	for _, id := range c.order {
		z := c.zones[id]
		temp, valid := c.tempValid(z.sensor, now)
		d := Decide(Input{
			Mode: z.mode, Target: z.target, Hysteresis: z.hysteresis,
			Frost: c.cfg.Safety.FrostProtection, Temp: temp, TempValid: valid, Current: z.desired,
			Lead: ov.lead, Summer: ov.summer,
		})
		want := ApplyMinTimes(d, z.desired, now.Sub(z.lastChange),
			c.cfg.Timing.MinRelayOnTime, c.cfg.Timing.MinRelayOffTime)
		if z.targetChange {
			// A user target change is an explicit request; do not make the
			// user wait for the automatic anti-chatter lock to expire.
			want = d.On
			z.targetChange = false
		}
		if want != z.desired {
			c.log.Info("demand changed", "zone", id, "heat", want, "temp", temp, "target", z.target, "sensor_valid", valid)
			z.desired, z.lastChange = want, now
			z.preheat = want && !d.Forced && temp > z.target-z.hysteresis
			z.mismatchAt = time.Time{}
			c.persistLocked()
		}
		if cmd, ok := c.relayCommand(z, now); ok {
			out = append(out, outbound{cmd.topic, cmd.payload, false})
		}
		z.reason, z.lockUntil = decisionReason(z, d, want, valid, ov.summer, now, c.cfg.Timing)
		if event := c.decisionEventLocked(z, id, temp, valid, ov, now); event != nil {
			out = append(out, outbound{c.zoneTopic(id, "decision"), string(event), true})
		}
	}
	historyRows := c.historyRowsLocked(now, ov)
	for _, p := range c.stateMessagesLocked(now) {
		out = append(out, outbound{p[0], p[1], true})
	}

	c.mu.Unlock()

	for _, o := range out {
		c.publish(o.topic, o.retain, o.payload)
	}
	if len(historyRows) > 0 {
		if err := appendHistory(c.cfg.Outdoor.HistoryPath, historyRows); err != nil {
			c.log.Warn("write outdoor history", "err", err)
		}
	}
}

func (c *Controller) zoneList() []*zone {
	zones := make([]*zone, 0, len(c.order))
	for _, id := range c.order {
		zones = append(zones, c.zones[id])
	}
	return zones
}

func (c *Controller) shouldPublishWater(next float64, now time.Time) bool {
	if !c.cfg.Water.Enabled || next == 0 {
		return false
	}
	if c.waterAt.IsZero() {
		return true
	}
	delta := next - c.waterTarget
	if math.Abs(delta) < c.cfg.Water.ChangeThreshold {
		return false
	}
	// Raise heat quickly when a room needs recovery, but lower the boiler
	// target slowly to avoid unnecessary ViCare API writes and cycling.
	return delta > 0 || now.Sub(c.waterAt) >= c.cfg.Water.MinimumChangeInterval
}

func decisionReason(z *zone, d Decision, want bool, valid bool, summer bool, now time.Time, timing config.Timing) (string, time.Time) {
	if !valid {
		return "sensor_unavailable", time.Time{}
	}
	if z.device.offline {
		return "device_offline", time.Time{}
	}
	if z.mode == ModeOff {
		return "mode_off", time.Time{}
	}
	if want != d.On {
		if z.desired {
			return "minimum_on_time", z.lastChange.Add(timing.MinRelayOnTime)
		}
		return "minimum_off_time", z.lastChange.Add(timing.MinRelayOffTime)
	}
	if want {
		if z.preheat {
			return "preheating", time.Time{}
		}
		return "heating", time.Time{}
	}
	if summer {
		return "summer_lockout", time.Time{}
	}
	return "idle", time.Time{}
}

type command struct{ topic, payload string }

func (c *Controller) relayCommand(z *zone, now time.Time) (command, bool) {
	want := relayOff
	if z.desired {
		want = relayOn
	}
	t := c.cfg.Timing
	mismatch := z.reported != want
	if mismatch {
		if z.mismatchAt.IsZero() {
			z.mismatchAt = now
		}
	} else {
		z.mismatchAt = time.Time{}
	}
	if z.device.offline {
		return command{}, false
	}
	retryDue := !z.haveCmd || z.lastCmdState != z.desired || now.Sub(z.lastCmd) >= t.RelayRetry
	keepalive := z.desired && !mismatch && c.cfg.Safety.RelayKeepalive > 0 &&
		now.Sub(z.lastCmd) >= c.cfg.Safety.RelayKeepalive
	if !(mismatch && retryDue) && !keepalive {
		return command{}, false
	}
	if z.desired && !keepalive && now.Sub(z.device.lastOn) < t.TurnOnStagger {
		return command{}, false
	}
	payload := "OFF"
	if z.desired {
		payload = "ON"
		z.device.lastOn = now
	}
	z.lastCmd, z.lastCmdState, z.haveCmd = now, z.desired, true
	c.log.Info("relay command", "zone", z.id, "device", z.device.id, "relay", z.relay, "payload", payload, "dry_run", c.dryRun)
	if c.dryRun {
		return command{}, false
	}
	return command{fmt.Sprintf("cmnd/%s/POWER%d", z.device.cfg.Topic, z.relay), payload}, true
}

func (r relayState) String() string {
	switch r {
	case relayOn:
		return "ON"
	case relayOff:
		return "OFF"
	}
	return "unknown"
}

func (c *Controller) actuatorState(z *zone, now time.Time) string {
	t := c.cfg.Timing
	switch z.reported {
	case relayOn:
		if !z.reportedAt.IsZero() && now.Sub(z.reportedAt) < t.ActuatorOpeningDelay {
			return "opening"
		}
		return "open"
	case relayOff:
		if !z.reportedAt.IsZero() && now.Sub(z.reportedAt) < t.ActuatorClosingDelay {
			return "closing"
		}
		return "closed"
	}
	return "unknown"
}

func (c *Controller) zoneStatus(z *zone, now time.Time) string {
	switch {
	case z.device.offline:
		return "device_offline"
	case !z.mismatchAt.IsZero() && now.Sub(z.mismatchAt) > c.cfg.Timing.RelayStateTimeout:
		return "relay_mismatch"
	}
	if _, ok := c.tempValid(z.sensor, now); !ok {
		return "sensor_unavailable"
	}
	return "ok"
}
