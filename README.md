# heatstack

**Room-by-room heating control for Home Assistant, built to run locally.**

Heatstack turns MQTT temperature readings into relay commands for thermal valve
actuators. Home Assistant discovers each room as a thermostat, so you can set
targets and inspect heating status in the UI you already use.

Licensed under the [MIT License](LICENSE).

![Home Assistant dashboard showing room thermostats and temperature history](assets/home-assistant-dashboard.png)

It is a DIY controller for hydronic heating zones, not a complete boiler
controller or a plug-and-play thermostat kit.

> **Budget reality:** Heatstack itself needs no cloud account or recurring
> subscription. Hardware is not included, and a complete setup still needs
> compatible sensors, relays and valve actuators. If you already run Home
> Assistant, MQTT and Zigbee2MQTT, you may be able to reuse that infrastructure.
> Total cost depends on your heating system and the parts you already own.

## Is it a good fit?

| A good fit if you... | Probably not a fit if you... |
| --- | --- |
| Have (or want to run) Home Assistant, an MQTT broker and Zigbee2MQTT. | Want a ready-to-install commercial kit with no configuration. |
| Have hydronic heating with a separately controlled valve/actuator per zone. | Need Heatstack to control the boiler directly. |
| Are comfortable configuring MQTT devices and commissioning a DIY system. | Need a system that works without MQTT, Zigbee2MQTT or Tasmota-compatible relays. |

Heatstack switches zone relays: turning a relay on energizes its actuator and
opens the valve. It does **not** operate the boiler. An optional heating-water
feature can publish a recommended circuit temperature, but applying it to a
boiler is a separate Home Assistant integration/automation.

## How it works

```mermaid
flowchart LR
    S["Room sensor<br/>Zigbee2MQTT"] -->|"temperature over MQTT"| H["heatstack"]
    H -->|"relay command over MQTT"| R["Tasmota relay"]
    R --> V["Thermal actuator<br/>opens zone valve"]
    H -. "MQTT Discovery" .-> HA["Home Assistant"]
```

## Hardware and prerequisites

You need a host for Heatstack (Docker or Go; it does not need a dedicated
appliance), Home Assistant, an MQTT broker, Zigbee2MQTT for room sensors,
Tasmota for relay devices, and a compatible thermal actuator and valve for each
zone.

The reference hardware used by this project is:

| Role | Example |
| --- | --- |
| Room temperature sensor | SONOFF SNZB-02D paired through Zigbee2MQTT |
| Multi-zone relay | SONOFF 4CH PRO R3 flashed with Tasmota |
| Thermal valve actuator | Tech STT-230/2 M, M30 × 1.5, 230 V |

These are examples, not a universal bill of materials. Before buying, check the
actuator's voltage and mechanical fit against your valve, and make sure relay
outputs and sensors can be exposed through the expected MQTT integrations.
Mains-powered relay and actuator wiring should be installed by a qualified
electrician.

## Quick start

1. Set up Home Assistant, an MQTT broker and Zigbee2MQTT. Make sure Heatstack,
   Tasmota and Home Assistant can all reach the broker.
2. Flash the relay with Tasmota, configure MQTT and set its Tasmota `Topic`.
   See [Tasmota setup](#tasmota-setup-sonoff-4ch-pro-r3).
3. Pair the room sensors with Zigbee2MQTT and note their MQTT topics.
4. Create local config and credentials:

   ```sh
   cp configs/config.example.yaml configs/config.yaml
   ```

   Edit `configs/config.yaml` with the broker address, sensor topics, Tasmota
   topic, and each zone's sensor, relay channel, target temperature and
   hysteresis. Put broker credentials in `.env` (or export them in the shell),
   not in a committed config:

   ```dotenv
   MQTT_USER=your_mqtt_user
   MQTT_PASSWORD=your_mqtt_password
   ```

5. Test without switching relays. Temporarily add this under `heatstack` in
   `docker-compose.yml`:

   ```yaml
   command: ["-config", "/config/config.yaml", "-dry-run"]
   ```

   Then start the service and inspect its logs:

   ```sh
   docker compose up -d --build
   docker compose logs -f heatstack
   ```

6. After verifying MQTT topics and relay mapping, remove `-dry-run` and start
   Heatstack normally:

   ```sh
   docker compose up -d --build heatstack
   ```

The example config has four room zones and one optional outdoor sensor. Add or
remove entries to match your installation. Generated runtime config is
gitignored.

## What you get

- Each zone appears in Home Assistant through MQTT Discovery as a thermostat
  (`climate`), with actuator, temperature, demand, relay, status and sensor-age
  entities.
- Target temperature and mode are stored alongside relay demand and last-change
  time, so configured minimum on/off times survive restarts.
- Automatic changes respect minimum relay on/off times. A manual target change
  from Home Assistant bypasses that lock once; sensor safety, device
  availability and relay turn-on staggering still apply.
- Home Assistant config selects can change a zone's temperature sensor and
  relay. Choices persist; an already assigned relay cannot be selected by a
  second zone.
- Optional outdoor temperature features include summer lockout, heating
  compensation and CSV history. Stale or implausible outdoor readings disable
  those features and return the zone to ordinary thermostat behavior.
- Each zone publishes a decision event when its demand, reason, mode, relay
  state or target changes. The latest decision is available in Home Assistant
  diagnostics.

### Optional heating-water recommendation

With `heating_water.enabled`, Heatstack calculates a conservative heating
circuit supply-temperature recommendation from outdoor temperature and the
largest active room temperature error. It publishes to
`heatstack/heating_water/recommended_temperature`; changes are rounded to 0.5°C
and rate-limited by `minimum_change_interval` and `change_threshold`.

This only publishes a recommendation. It does not change the boiler setpoint.
If you connect it to Home Assistant, use an entity for the boiler's heating
circuit setpoint (not a room thermostat target), and verify its supported range
and behavior first. The disabled
`homeassistant/heating_water_automation.example.yaml` is an example to adapt to
your boiler integration.

## Home Assistant dashboard

Generate a dashboard from your local config with `make build-dashboard`, then
paste `homeassistant/dashboard.generated.yaml` into Dashboard > Edit > Raw
configuration editor. For a separate compact dashboard, use
`make build-dashboard-overview`. Generated dashboards and helper YAML are
gitignored; templates and example configs are tracked.

An optional zone `floor` groups its cards; `floor_order` sorts floors. A
`dashboard_name` changes the displayed label only. Home Assistant entity IDs
are derived from the zone's configured `name`.

## Run without Docker

For a non-Docker run, change `state_path` (and `outdoor.history_path` if used)
in the config to writable local paths; the example config uses `/data/` paths
for Docker.

```sh
cp configs/config.example.yaml configs/config.yaml
export MQTT_USER=... MQTT_PASSWORD=...
go run ./cmd/heatstack -config configs/config.yaml -dry-run
go run ./cmd/heatstack -config configs/config.yaml
```

## Docker image

GitHub Actions publishes the image to
[`ghcr.io/dyrkin/heatstack`](https://github.com/dyrkin/heatstack/pkgs/container/heatstack)
on pushes to `main` and version tags (`v*`). To use the published image instead
of building locally:

```sh
docker compose pull heatstack
docker compose up -d --no-build heatstack
```

The image is a static binary on distroless. State is persisted in the
`heatstack-data` volume.

## Tasmota setup (SONOFF 4CH PRO R3)

Set the device topic and power behavior:

```text
Topic heating_device
PowerOnState 0
PowerRetain 0
```

The controller applies `PulseTime` through `safety.failsafe_pulse`. It expects
`stat/heating_device/POWERn`, `tele/heating_device/STATE` and
`tele/heating_device/LWT` (default FullTopic `%prefix%/%topic%/`).

If the device becomes unavailable, its MQTT LWT marks it offline and Heatstack
stops sending relay commands. Tasmota `PulseTime` turns off an energized relay;
Heatstack retains the desired zone state and reapplies it when the device
returns.

## Add hardware

Add a `devices:` entry for a Tasmota relay, a `sensors:` entry for a
Zigbee2MQTT sensor, and a `zones:` entry referencing them. No code changes are
needed for additional supported devices or zones.

## Tests

```sh
go test ./...
```

This runs unit tests and simulated end-to-end tests using an embedded MQTT
broker and fake Tasmota device. The end-to-end test uses its own topic namespace
(`heatstack-e2e/...`), so Home Assistant is untouched.

**Hardware test warning:** the following test switches real relays and moves
actuators:

```sh
E2E_HARDWARE=1 E2E_BROKER=tcp://MQTT_BROKER_IP:1883 \
E2E_MQTT_USER=... E2E_MQTT_PASSWORD=... \
E2E_TASMOTA_TOPIC=heating_device E2E_RELAYS=1,2,3 \
go test ./e2e/ -v -count=1
```

At least two relays are needed (three to also test relay remapping). Sensors
are always simulated. Relays are switched off at the end.
