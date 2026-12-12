package heating

import (
	"encoding/json"
	"fmt"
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
	}
	return out
}

func (c *Controller) publishDiscovery() {
	prefix := c.cfg.MQTT.DiscoveryPrefix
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
		entities := []struct {
			component, suffix string
			body              map[string]any
		}{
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
				"options":         []string{"idle", "heating", "minimum_on_time", "minimum_off_time", "sensor_unavailable", "device_offline", "mode_off"},
				"entity_category": "diagnostic",
			}},
			{"sensor", "_lock_remaining", map[string]any{
				"name":                "Relay lock remaining",
				"state_topic":         c.zoneTopic(id, "lock_remaining"),
				"unit_of_measurement": "min",
				"entity_category":     "diagnostic",
			}},
		}
		for _, e := range entities {
			e.body["unique_id"] = uid + e.suffix
			e.body["device"] = dev
			for k, v := range avail {
				e.body[k] = v
			}
			raw, err := json.Marshal(e.body)
			if err != nil {
				c.log.Error("discovery marshal", "zone", id, "err", err)
				continue
			}
			topic := fmt.Sprintf("%s/%s/%s%s/config", prefix, e.component, uid, e.suffix)
			c.publish(topic, true, string(raw))
		}
	}
}
