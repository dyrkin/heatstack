package heating

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"
)

func sortStrings(s []string) { sort.Strings(s) }

func formatFloat(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

func relayPayload(on bool) string {
	if on {
		return "ON"
	}
	return "OFF"
}

// stateMessagesLocked returns retained state messages that changed or are due
// for a refresh. The caller must hold c.mu.
func (c *Controller) stateMessagesLocked(now time.Time) [][2]string {
	var out [][2]string
	add := func(topic, payload string) {
		if p, ok := c.published[topic]; ok && p.payload == payload && now.Sub(p.at) < republishEvery {
			return
		}
		c.published[topic] = published{payload, now}
		out = append(out, [2]string{topic, payload})
	}
	for _, id := range c.order {
		z := c.zones[id]
		temp, valid := c.tempValid(z.sensor, now)
		if valid {
			daily := c.roomAverages[id]
			daily.add(temp, z.sensor.at, 24*time.Hour, c.cfg.Timing.SensorTimeout)
			c.roomAverages[id] = daily
		}
		cur := "None"
		if valid {
			cur = formatFloat(temp)
		}
		action := "idle"
		switch {
		case z.mode == ModeOff && !z.desired:
			action = "off"
		case z.desired:
			action = "heating"
		}
		age := "unknown"
		if z.sensor.hasData {
			age = strconv.Itoa(int(now.Sub(z.sensor.at).Minutes()))
		}
		add(c.zoneTopic(id, "current_temperature"), cur)
		add(c.zoneTopic(id, "temperature"), cur)
		avg := "None"
		if daily, ok := c.roomAverages[id]; ok && daily.hasSample {
			avg = strconv.FormatFloat(daily.value, 'f', 1, 64)
		}
		add(c.zoneTopic(id, "average_temperature"), avg)
		add(c.zoneTopic(id, "target_temperature"), formatFloat(z.target))
		add(c.zoneTopic(id, "hysteresis"), formatFloat(z.hysteresis))
		add(c.zoneTopic(id, "mode"), string(z.mode))
		add(c.zoneTopic(id, "action"), action)
		add(c.zoneTopic(id, "heating"), relayPayload(z.desired))
		reported := "unknown"
		switch z.reported {
		case relayOn:
			reported = "ON"
		case relayOff:
			reported = "OFF"
		}
		add(c.zoneTopic(id, "relay_state"), reported)
		add(c.zoneTopic(id, "actuator"), c.actuatorState(z, now))
		add(c.zoneTopic(id, "status"), c.zoneStatus(z, now))
		add(c.zoneTopic(id, "sensor_age"), age)
		reason := z.reason
		if reason == "" {
			reason = "idle"
		}
		add(c.zoneTopic(id, "reason"), reason)
		remaining := 0.0
		if !z.lockUntil.IsZero() && z.lockUntil.After(now) {
			remaining = z.lockUntil.Sub(now).Minutes()
		}
		add(c.zoneTopic(id, "lock_remaining"), formatFloat(remaining))
		add(c.zoneTopic(id, "sensor"), z.sensorID)
		add(c.zoneTopic(id, "relay"), relayKey(z.device.id, z.relay))
		if c.outdoorConfigured() {
			add(c.zoneTopic(id, "attributes"), c.zoneAttributes(c.outdoor))
		}
	}
	if c.outdoorConfigured() {
		ov := c.outdoor
		temp, avg, age := "None", "None", "unknown"
		if ov.valid {
			temp = formatFloat(ov.temp)
		}
		if ov.hasAvg {
			avg = strconv.FormatFloat(ov.daily, 'f', 1, 64)
		}
		if s := c.sensors[c.cfg.Outdoor.Sensor]; s.hasData {
			age = strconv.Itoa(int(now.Sub(s.at).Minutes()))
		}
		add(c.outdoorTopic("temperature"), temp)
		add(c.outdoorTopic("average"), avg)
		add(c.outdoorTopic("age"), age)
		add(c.outdoorTopic("season"), ov.season())
	}
	return out
}

func (c *Controller) outdoorTopic(name string) string {
	return c.cfg.MQTT.BaseTopic + "/outdoor/" + name
}

// zoneAttributes is the JSON attribute set shown on the zone's thermostat.
func (c *Controller) zoneAttributes(ov outdoorView) string {
	attrs := map[string]any{"outdoor_temperature": nil}
	if ov.valid {
		attrs["outdoor_temperature"] = math.Round(ov.temp*10) / 10
	}
	if c.cfg.Outdoor.Compensation.Enabled {
		attrs["outdoor_compensation"] = math.Round(ov.lead*100) / 100
	}
	if c.cfg.Outdoor.SummerLockout.Enabled {
		attrs["season"] = ov.season()
	}
	raw, _ := json.Marshal(attrs)
	return string(raw)
}

func (c *Controller) publishDiscovery() {
	for _, id := range c.order {
		z := c.zones[id]
		uid := "heatstack_" + id
		dev := map[string]any{
			"identifiers":  []string{uid},
			"name":         "Heating " + z.cfg.Name,
			"manufacturer": "heatstack",
			"model":        "Heating zone",
		}
		avail := map[string]any{
			"availability_topic":    c.StatusTopic(),
			"payload_available":     "online",
			"payload_not_available": "offline",
		}
		entities := []entity{
			{"climate", "", map[string]any{
				"name":                      nil,
				"modes":                     []string{"off", "heat"},
				"temperature_command_topic": c.zoneTopic(id, "target_temperature/set"),
				"temperature_state_topic":   c.zoneTopic(id, "target_temperature"),
				"mode_command_topic":        c.zoneTopic(id, "mode/set"),
				"mode_state_topic":          c.zoneTopic(id, "mode"),
				"current_temperature_topic": c.zoneTopic(id, "current_temperature"),
				"action_topic":              c.zoneTopic(id, "action"),
				"min_temp":                  c.cfg.Bounds.MinTarget,
				"max_temp":                  c.cfg.Bounds.MaxTarget,
				"temp_step":                 0.5,
				"precision":                 0.1,
				"temperature_unit":          "C",
			}},
			{"select", "_sensor", map[string]any{
				"name":            "Temperature sensor",
				"state_topic":     c.zoneTopic(id, "sensor"),
				"command_topic":   c.zoneTopic(id, "sensor/set"),
				"options":         c.sensorOptions(),
				"entity_category": "config",
			}},
			{"select", "_relay", map[string]any{
				"name":            "Relay",
				"state_topic":     c.zoneTopic(id, "relay"),
				"command_topic":   c.zoneTopic(id, "relay/set"),
				"options":         c.relayOptions(),
				"entity_category": "config",
			}},
			{"number", "_hysteresis", map[string]any{
				"name":                "Hysteresis",
				"state_topic":         c.zoneTopic(id, "hysteresis"),
				"command_topic":       c.zoneTopic(id, "hysteresis/set"),
				"min":                 minHysteresis,
				"max":                 maxHysteresis,
				"step":                0.1,
				"unit_of_measurement": "°C",
				"entity_category":     "config",
			}},
			{"sensor", "_temperature", map[string]any{
				"name":                "Temperature",
				"state_topic":         c.zoneTopic(id, "temperature"),
				"device_class":        "temperature",
				"state_class":         "measurement",
				"unit_of_measurement": "°C",
			}},
			{"sensor", "_average_temperature", map[string]any{
				"name":                "Average temperature",
				"state_topic":         c.zoneTopic(id, "average_temperature"),
				"device_class":        "temperature",
				"state_class":         "measurement",
				"unit_of_measurement": "°C",
			}},
			{"binary_sensor", "_heating", map[string]any{
				"name":         "Heating demand",
				"state_topic":  c.zoneTopic(id, "heating"),
				"payload_on":   "ON",
				"payload_off":  "OFF",
				"device_class": "heat",
			}},
			{"binary_sensor", "_relay_state", map[string]any{
				"name":         "Relay state",
				"state_topic":  c.zoneTopic(id, "relay_state"),
				"payload_on":   "ON",
				"payload_off":  "OFF",
				"device_class": "power",
			}},
			{"sensor", "_actuator", map[string]any{
				"name":         "Actuator",
				"state_topic":  c.zoneTopic(id, "actuator"),
				"device_class": "enum",
				"options":      []string{"closed", "opening", "open", "closing", "unknown"},
			}},
			{"sensor", "_status", map[string]any{
				"name":            "Status",
				"state_topic":     c.zoneTopic(id, "status"),
				"device_class":    "enum",
				"options":         []string{"ok", "sensor_unavailable", "device_offline", "relay_mismatch"},
				"entity_category": "diagnostic",
			}},
			{"sensor", "_sensor_age", map[string]any{
				"name":                "Sensor age",
				"state_topic":         c.zoneTopic(id, "sensor_age"),
				"unit_of_measurement": "min",
				"entity_category":     "diagnostic",
			}},
			{"sensor", "_reason", map[string]any{
				"name":            "Control reason",
				"state_topic":     c.zoneTopic(id, "reason"),
				"device_class":    "enum",
				"options":         []string{"idle", "heating", "preheating", "summer_lockout", "minimum_on_time", "minimum_off_time", "sensor_unavailable", "device_offline", "mode_off"},
				"entity_category": "diagnostic",
			}},
			{"sensor", "_lock_remaining", map[string]any{
				"name":                "Relay lock remaining",
				"state_topic":         c.zoneTopic(id, "lock_remaining"),
				"unit_of_measurement": "min",
				"entity_category":     "diagnostic",
			}},
		}
		if c.outdoorConfigured() {
			entities[0].body["json_attributes_topic"] = c.zoneTopic(id, "attributes")
		}
		c.publishEntities(uid, dev, avail, entities)
	}
	if c.outdoorConfigured() {
		c.publishOutdoorDiscovery()
	}
}

type entity struct {
	component, suffix string
	body              map[string]any
}

func (c *Controller) publishEntities(uid string, dev, avail map[string]any, entities []entity) {
	prefix := c.cfg.MQTT.DiscoveryPrefix
	for _, e := range entities {
		e.body["unique_id"] = uid + e.suffix
		e.body["device"] = dev
		for k, v := range avail {
			e.body[k] = v
		}
		raw, err := json.Marshal(e.body)
		if err != nil {
			c.log.Error("discovery marshal", "device", uid, "err", err)
			continue
		}
		c.publish(fmt.Sprintf("%s/%s/%s%s/config", prefix, e.component, uid, e.suffix), true, string(raw))
	}
}

func (c *Controller) publishOutdoorDiscovery() {
	uid := "heatstack_outdoor"
	dev := map[string]any{
		"identifiers":  []string{uid},
		"name":         "Heating outdoor",
		"manufacturer": "heatstack",
		"model":        "Outdoor temperature",
	}
	avail := map[string]any{
		"availability_topic":    c.StatusTopic(),
		"payload_available":     "online",
		"payload_not_available": "offline",
	}
	entities := []entity{
		{"sensor", "_temperature", map[string]any{
			"name":                "Temperature",
			"state_topic":         c.outdoorTopic("temperature"),
			"device_class":        "temperature",
			"state_class":         "measurement",
			"unit_of_measurement": "°C",
		}},
		{"sensor", "_average", map[string]any{
			"name":                "Average temperature",
			"state_topic":         c.outdoorTopic("average"),
			"device_class":        "temperature",
			"state_class":         "measurement",
			"unit_of_measurement": "°C",
		}},
		{"sensor", "_age", map[string]any{
			"name":                "Sensor age",
			"state_topic":         c.outdoorTopic("age"),
			"unit_of_measurement": "min",
			"entity_category":     "diagnostic",
		}},
	}
	if c.cfg.Outdoor.SummerLockout.Enabled {
		entities = append(entities, entity{"sensor", "_season", map[string]any{
			"name":         "Season",
			"state_topic":  c.outdoorTopic("season"),
			"device_class": "enum",
			"options":      []string{"winter", "summer"},
		}})
	}
	c.publishEntities(uid, dev, avail, entities)
}
