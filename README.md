# heatstack

Go heating controller: Zigbee2MQTT temperatures in, Tasmota relays out,
Home Assistant UI through MQTT Discovery. See `plan.md` for the design.

## Run

```sh
cp configs/config.example.yaml configs/config.yaml   # edit broker, relays
export MQTT_USER=... MQTT_PASSWORD=...
go run ./cmd/heatstack -config configs/config.yaml -dry-run   # log only
go run ./cmd/heatstack -config configs/config.yaml
go test ./...
```

Each zone appears in Home Assistant as a thermostat (`climate`) plus actuator,
status and sensor-age entities. Target and mode are set from HA and persisted
in `state_path`, together with each relay's demand and last-change time so
minimum on/off times hold across restarts.

Automatic temperature-driven changes respect the configured minimum relay
on/off times to prevent rapid cycling. A manual target-temperature change from
Home Assistant is treated as an explicit request and bypasses that lock once,
while sensor safety, device availability and relay turn-on staggering still
apply.

Scope: heatstack only switches the zone relays (relay ON energises the actuator and
opens the valve). It does not control the boiler.

## Outdoor temperature

Set `outdoor.sensor` (see `configs/config.example.yaml`) to expose the outdoor
sensor in Home Assistant as a "Heating outdoor" device: temperature, 24 h
average, sensor age and (with the lockout enabled) season. Each thermostat also
gets `outdoor_temperature` attributes. The sensor is reserved and cannot be
chosen for a zone.

- `history_path` appends a CSV row per zone every `history_interval` (room and
  outdoor temperature, target, demand, reason) to help tune the options below.
- `summer_lockout` keeps zones idle while the long-term outdoor average is
  above `on_above` (until it falls below `off_below`); reason
  `summer_lockout`. Frost protection still applies, and the season state is
  persisted next to `state_path`.
- `compensation` raises the turn-on threshold by `gain` per degree the smoothed
  outdoor temperature is below `reference`, up to `max_shift`; reason
  `preheating`. The turn-off threshold is unchanged.

Both features fall back to plain thermostat behaviour whenever the outdoor
reading is stale or implausible.

## Heating-water recommendation

With `heating_water.enabled`, heatstack calculates a conservative heating-circuit
supply-temperature recommendation from outdoor temperature and the largest
active room temperature error. It publishes the result to
`heatstack/heating_water/recommended_temperature`; changes are rounded to 0.5°C
and rate-limited by `minimum_change_interval` and `change_threshold`.

Heatstack does not call the ViCare API. The
`homeassistant/vicare_heating_water_automation.yaml` file is a disabled
placeholder, not a working integration: a writable heating-circuit setpoint
entity must first be identified. Any future integration should rate-limit
requests to the ViCare API.

Each zone also publishes a JSON decision event when its demand, reason, mode,
relay state or target changes. The periodic CSV history includes the recommended
water temperature, while Home Assistant exposes the latest decision as
diagnostic attributes for dashboard inspection.

## Docker

```sh
cp configs/config.example.yaml configs/config.yaml
echo 'MQTT_USER=...' > .env && echo 'MQTT_PASSWORD=...' >> .env
docker compose up -d --build
docker compose logs -f heatstack
```

The image is a static binary on distroless; state persists in the `heatstack-data`
volume. Use `command: [..., "-dry-run"]` in the compose file for a log-only first run.

## Home Assistant

Entities appear automatically (MQTT Discovery) per zone: a thermostat, actuator
state, current-temperature sensor, heating-demand and relay-state binary
sensors, status, sensor age and two config selects: **Temperature sensor** (which
configured sensor feeds the zone) and **Relay** (which `device/channel` it
switches). Changing the relay switches the old one off; a relay already used by
another zone is rejected. Choices persist across restarts.

Zone identifiers and display names belong in the gitignored
`configs/config.yaml`. Generate the local dashboard from that config with
`make build-dashboard`; paste the generated, gitignored
`homeassistant/dashboard.generated.yaml` into Dashboard > Edit > Raw configuration editor.
Set the optional `dashboard.water_target_entity` in the ignored runtime config
to include a Home Assistant sensor for the circuit target.
For a separate compact dashboard, run `make build-dashboard-overview`, create a
new Home Assistant dashboard, and paste `homeassistant/dashboard.overview.generated.yaml`
into its raw configuration editor. Each room section combines valve status,
target and hysteresis controls with a 24-hour temperature chart. For its optional scoped
theme, install `homeassistant/heatstack-calm.theme.yaml` in Home Assistant's
configured themes directory and reload themes.
Alternatively, it can be installed as a YAML-mode dashboard; update its YAML file
from the generated output rather than editing it in the dashboard UI.
For foldable floors, include the generated
`homeassistant/dashboard.overview.helpers.generated.yaml` as Home Assistant's
`input_boolean` configuration (merge its entries if `input_boolean` already
exists), then reload input booleans. Turn the new helpers on once to initially
show the rooms. Floor visibility is shared between users and does not change
heating settings; Home Assistant restores the last visibility state on restart.
An optional zone `floor` groups its cards in the generated dashboard; set the
same `floor_order` on each zone of a floor to sort floors numerically (default
0). Assign the zone and its temperature-sensor devices to matching Home
Assistant areas to make them available by room and floor there. Only the generic
dashboard template and example config are tracked.

## Tests

```sh
go test ./...        # unit + simulated end-to-end (embedded broker, fake Tasmota)
```

The end-to-end test (`e2e/`) runs the real controller on an accelerated clock
(600x: a 20-minute minimum on-time takes 2 s) against an MQTT broker. It uses
its own topic namespace (`heatstack-e2e/...`), so Home Assistant is untouched.

Against real hardware (**relays will switch, actuators will move**):

```sh
E2E_HARDWARE=1 E2E_BROKER=tcp://MQTT_BROKER_IP:1883 \
E2E_MQTT_USER=... E2E_MQTT_PASSWORD=... \
E2E_TASMOTA_TOPIC=heating_device E2E_RELAYS=1,2,3 \
go test ./e2e/ -v -count=1
```

At least two relays are needed (three to also test relay remapping). Sensors
are always simulated. Relays are switched off at the end.

## Tasmota setup (Sonoff, console or `cm?cmnd=`)

```text
Topic heating_device
PowerOnState 0
PowerRetain 0
```

`PulseTime` is applied by the controller itself (`safety.failsafe_pulse`). The
controller expects `stat/heating_device/POWERn`, `tele/heating_device/STATE` and
`tele/heating_device/LWT` (default FullTopic `%prefix%/%topic%/`).

If the Sonoff becomes unavailable, its MQTT LWT marks the device offline and
the controller stops sending relay commands. Any energized relay is then
turned off by its Tasmota `PulseTime`; the desired zone state is retained by
heatstack. When the device returns, relay state is requested again and the
desired state is reapplied.

## Adding hardware

Add a `devices:` entry for a new Sonoff, a `sensors:` entry for a new
Zigbee2MQTT sensor, and a `zones:` entry referencing them. No code changes.
