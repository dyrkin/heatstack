# Heating Controller - Technical Specification

**Version:** 2.0  
**Status:** Design for implementation

## 1. Goals and scope

Build a Go service that controls hydronic heating zones through Tasmota relay
modules and uses Home Assistant (HA) for temperature inputs, monitoring and
setpoint control.

The first installation has:

- one Sonoff 4CH relay at `192.168.1.45`;
- four normally closed thermal actuators, one per room;
- four HA temperature entities;
- one MQTT broker shared by the Go service, HA and Tasmota.

The service must support adding zones, relay devices and sensors through
configuration only. It must not require source changes for normal expansion.

The boiler is deliberately out of scope until its model and control interface
are confirmed.

## 2. Design decisions

1. The Go service is the single source of truth for heating decisions.
2. HA supplies measurements and provides the user interface; it does not run a
   second thermostat for these zones.
3. Tasmota executes relay commands and reports relay/device state.
4. MQTT is the Go service's only integration protocol.
5. The controller publishes MQTT Discovery entities to HA. This avoids
   hand-maintained HA entities and makes new zones appear automatically.
6. A relay state is not valve-position feedback. Thermal actuator state is
   inferred from the last relay command and configured actuator delays.

The Sonoff IP address is used for commissioning and diagnostics only. Runtime
control uses the configured Tasmota MQTT topic, not a direct HTTP connection.
Give the device a DHCP reservation.

## 3. Current zone configuration

Logical IDs are stable application identifiers. HA entity IDs are external
inputs and remain configurable.

| Zone | Room | HA temperature entity | Initial relay |
|---|---|---|---|
| `karina` | Children's room | `sensor.0x18dc12fffeafde09_temperature` | `POWER1` |
| `yevhen` | Yevhen's office | `sensor.0xcc36bbfffe80919a_temperature` | `POWER2` |
| `masza` | Masha's office | `sensor.temp_masza_temperature` | `POWER3` |
| `sypialnia` | Bedroom | `sensor.temp_sypialnia_temperature` | `POWER4` |

The live HA installation calls the third sensor `temp_yevhen`; the requested
name `temp_yevneh` should not be used as an entity ID.

`temp_yard` is an outdoor sensor (area "Yard", about 0 °C); it is configured as
a read-only input, not as a zone. Relay-to-room mapping in the example config
is a placeholder to match your wiring. All four relays are used.

The entity IDs above must be verified during installation and may be replaced
by aliases or MQTT topics in configuration.

## 4. MQTT topology

### 4.1 Temperature inputs

The controller subscribes directly to Zigbee2MQTT device topics
(`zigbee2mqtt/<friendly_name>`, JSON with a `temperature` field). No HA
automations are involved; all control logic lives in the Go service.

Freshness uses the `last_seen` field (enable `advanced.last_seen: ISO_8601` in
Zigbee2MQTT). A retained message without `last_seen` is ignored because its age
is unknown. Invalid, non-finite, out-of-range (-10..50 °C) and stale values
(`sensor_timeout`) are rejected, and the zone fails safe (relay off).
Optional `<topic>/availability` messages mark a sensor offline.

### 4.2 Tasmota relays

Use the configured Tasmota `Topic` and `FullTopic`; do not assume the topic
from the IP address. The service publishes:

```text
cmnd/<tasmota-topic>/POWER1
cmnd/<tasmota-topic>/POWER2
```

and subscribes to the corresponding `stat/.../POWERn` topics plus
`tele/<tasmota-topic>/LWT` (`Online`/`Offline`) and `tele/.../STATE`. On
startup, request state by publishing an empty payload to `cmnd/.../POWERn`
(or `Power0`/`Status 11`). Set Tasmota `PowerOnState 0` (relays off at boot)
and `PowerRetain Off`, and give the controller a dedicated MQTT account. Exact topics must be verified against the
device before implementation.

Commands are QoS 1 and non-retained. Reported state is tracked separately
from desired state. A successful publish is never treated as proof that a
relay changed.

### 4.3 Controller entities exposed to HA

For each zone, publish MQTT Discovery entities under a stable prefix:

- `climate`: one thermostat entity per zone (current temperature, target
  temperature, `off`/`heat` mode, `heating`/`idle` action). This gives HA's
  native thermostat card and replaces separate temperature and target
  entities;
- `sensor`: heating demand;
- `binary_sensor`: sensor available;
- `sensor`: sensor age;
- `sensor`: inferred actuator state (`closed`, `opening`, `open`,
  `closing`, `unknown`);
- `binary_sensor`: desired relay state;
- `binary_sensor`: reported relay state;
- `binary_sensor`: relay/device fault or state mismatch.

The climate entity's command topics go to the Go service. The service
validates bounds (for example 5-30 °C), persists the target and mode to a
local state file so they survive restarts, recalculates the zone and publishes
the new state (retained). Config-file targets are only first-run defaults. HA must not write directly to Tasmota.

Also publish device-level availability and controller health entities.

## 5. Configuration

Use YAML or equivalent external configuration. Secrets come from environment
variables or a secret store and never from the committed example file.

See `configs/config.example.yaml` for the authoritative example. Sensors,
devices and zones are separate sections; a zone references a sensor and a
`device`/`relay`, so adding a Sonoff or room is a config-only change.

While MQTT or a device is unreachable no software can switch a relay. The
protection is the Tasmota `PulseTime` fail-safe (section 6.1): relays drop out
by themselves when the controller stops refreshing them.

## 6. Control algorithm

Each zone has an independent hysteresis thermostat:

```text
turn ON  when temperature <= target - hysteresis
turn OFF when temperature >= target + hysteresis
otherwise keep the previous desired state
```

The desired relay state is additionally constrained by minimum ON/OFF times for
automatic temperature-driven changes. A manual target-temperature change from
HA is an explicit user request and bypasses that lock once, so the new target
is acted on immediately. Sensor validity, device availability and relay
turn-on staggering still apply. No zone may be controlled from an invalid or
stale measurement. The configured failure action is applied and exposed as a
fault in HA.

For a normally closed actuator:

- relay ON requests opening;
- after `actuator_opening_delay`, inferred state becomes `open`;
- relay OFF requests closing;
- after `actuator_closing_delay`, inferred state becomes `closed`.

### 6.1 Additional behaviors

- **Dead-controller fail-safe:** if the service or MQTT dies, an energized
  relay would otherwise stay on indefinitely. While a relay is ON the
  controller re-sends `ON` every `relay_keepalive`, and Tasmota `PulseTime<n>`
  is set slightly longer (Tasmota encodes values above 111 s as 100 + seconds,
  so verify the encoding), so the relay drops out by itself when keepalives
  stop. Verify on the device.
- **Frost protection** overrides `off` mode and sensor-failure `turn_off` only
  if a valid reading exists; with no valid reading, apply
  `invalid_sensor_action`.
- **Valve exercise** (not implemented yet): periodically open idle actuators in
  summer to prevent seizing.
- **Outdoor sensor (optional):** an outdoor temperature input can be exposed
  in HA and logged; it must not drive a zone thermostat.
- **Simultaneous switching:** stagger relay turn-on by a few seconds to limit
  inrush current from several actuators on one device.

If a relay device is unavailable or its reported state disagrees with the
desired state beyond the configured timeout, expose a fault and log the
zone/device context. Do not claim physical valve position without a feedback
sensor.

## 7. Reliability and recovery

The service must:

- reconnect to MQTT and restore all subscriptions;
- republish MQTT Discovery and controller state;
- receive retained/current temperatures;
- request or wait for current Tasmota relay states;
- distinguish desired, command-published and reported states;
- recompute every zone after startup and reconnect;
- avoid restoring stale in-memory commands blindly;
- shut down cleanly and publish unavailable status where possible.

Tasmota power-on behavior, MQTT retain settings and availability/LWT must be
configured and tested explicitly. The relay's boot behavior must not
unexpectedly energize an actuator.

Use structured logs with timestamps, zone IDs and device/channel IDs. Include
temperature changes, stale/available transitions, demand changes, commands,
reported states, mismatches and recovery events.

## 8. Software structure

```text
heating-controller/
├── cmd/heating/main.go
├── internal/
│   ├── config/
│   ├── mqtt/
│   ├── homeassistant/     # MQTT input publishing and discovery payloads
│   ├── devices/           # Tasmota device/channel state
│   ├── heating/           # zones, thermostat and actuator state machine
│   └── persistence/
├── configs/config.example.yaml
└── go.mod
```

Keep the thermostat pure and testable: input state plus configuration produces
a desired zone state. Keep MQTT transport, persistence and HA discovery outside
that logic.

## 9. Testing and commissioning

Implement tests before connecting actuators:

1. hysteresis boundaries and no-chatter behavior;
2. minimum relay ON/OFF timing;
3. invalid, unavailable and stale temperatures;
4. target-temperature validation and persistence;
5. relay-to-zone mapping and multi-device expansion;
6. MQTT reconnect and retained-message recovery;
7. relay state mismatch and device availability;
8. actuator opening/closing inferred states;
9. MQTT Discovery payloads and HA command handling.

Commission in this order:

1. Verify broker credentials and permissions.
2. Verify Tasmota `Topic`, `FullTopic`, relay numbering and boot behavior.
3. Test every relay with no actuator connected.
4. Verify each HA temperature entity and retained input topic.
5. Run the controller in dry-run/log-only mode.
6. Connect one actuator and validate ON/OFF timing.
7. Validate all mappings and failure scenarios.
8. Only then add further devices or boiler integration.

230 V wiring, actuator load, over-current protection and boiler interfaces
must be checked by a suitably qualified person. Software must not replace
mechanical, electrical or boiler safety controls.

## 10. Deferred boiler integration

When the boiler model and interface are known, add a separate demand module.
It should aggregate zone demand, wait for configured actuator opening delays,
and enforce minimum boiler ON/OFF times. The interface may be a dry contact,
OpenTherm or manufacturer-specific protocol; it must be confirmed from the
boiler documentation before implementation.

## 11. Implementation status

- Home Assistant can also change each zone's **temperature sensor** and
  **relay** through MQTT `select` entities; both persist and are validated
  (unknown sensors and relays already used by another zone are rejected; the
  abandoned relay is switched off).
- Runs in Docker (`Dockerfile`, `docker-compose.yml`).
- End-to-end tests (`e2e/`) run the controller on an accelerated clock against
  an embedded broker and fake Tasmota, or against real hardware via
  `E2E_HARDWARE=1` (see `README.md`).
- Not implemented: valve exercising, boiler control.
