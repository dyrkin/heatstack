# Heatstack – Progress

_Last updated: 2026-12-12_

## Done
- `plan.md` analysed and rewritten (v2.0): 4 zones, extensibility, HA discovery, fail-safes.
- Go controller implemented: config, state persistence, MQTT client, thermostat (hysteresis, frost, min on/off), controller, HA MQTT Discovery (climate, sensor/relay selects, actuator, status, sensor age).
- Zones: room_1 (r1), room_2 (r2), room_3 (r3), room_4 (r4). `yard` is a read-only outdoor sensor.
- HA-configurable sensor→zone and relay→zone mapping (persisted).
- Fail-safe: Tasmota `PulseTime` plus keepalive re-send; stale-sensor shutoff; relays OFF on shutdown.
- Accelerated clock (`-time-scale`) and e2e tests (simulated broker, or real hardware with `E2E_HARDWARE=1`).
- Dockerfile, docker-compose.yml, README.
- Sonoff 4CH Pro (DEVICE_IP) configured: Topic `heating_device`, PowerOnState 0, PowerRetain 0, MQTT to MQTT_BROKER_IP:1883 as an MQTT account. Connected.
- Zigbee2MQTT verified with topics `zigbee2mqtt/temp_room_1`, `zigbee2mqtt/temp_room_2`, `zigbee2mqtt/temp_room_3`, `zigbee2mqtt/temp_room_4`, and `zigbee2mqtt/temp_yard`; `advanced.last_seen: ISO_8601` enabled through the MQTT bridge API.
- Runtime controller config created at `configs/config.yaml` with the verified sensor topics.
- Heatstack built and started live on `DEPLOYMENT_HOST` with MQTT credentials; all four relays reported `OFF` after startup.
- MQTT availability recovery verified; a fresh report request refreshed `temp_room_2`, while the other battery sensors did not respond and remain intentionally stale/unavailable.
- Home Assistant now exposes and persists a `Hysteresis` number control for each zone; target temperature remains on each climate entity.
- Home Assistant now exposes per-zone `Control reason` and `Relay lock remaining` diagnostics for explaining delayed relay changes.
- Sensor freshness timeout increased from 90 minutes to 4 hours to match SNZB-02D reporting cadence while retaining stale-sensor fail-safe behavior.
- Last accepted sensor readings and timestamps are persisted and restored on restart when still within the 4-hour timeout; verified with Room 3 resuming heating immediately after restart.
- Zigbee2MQTT MQTT retain was enabled (`force_disable_retain: false`) and the add-on restarted.
- Unit tests and simulated e2e pass with `-race`.
- Hardware e2e passed (11 passed, 1 skipped: offline device cannot be simulated). Relays all OFF afterwards.

- Docker image built and running on `DEPLOYMENT_HOST` (restart policy `unless-stopped`, state in the `heatstack-data` volume); MQTT reconnect after a broker drop verified in production logs.
- Relay demand and its last-change time are persisted, so minimum on/off times survive restarts.
- Manual target-temperature changes bypass the minimum relay lock once; automatic temperature changes remain protected against rapid cycling.
- Sonoff outage handling invalidates stale relay reports, requests fresh state on recovery, and reapplies the desired state.
- Dedicated temperature, heating-demand, and reported-relay entities are published for dashboard history charts.

- Outdoor sensor support (`outdoor:` config): HA device, CSV history, summer lockout and turn-on compensation. Deployed to `DEPLOYMENT_HOST` with all three enabled; history is written to `/data/outdoor_history.csv` in the `heatstack-data` volume. Waiting for the first `temp_yard` report (battery sensor, wakes on change).

## Not yet verified
- HA MQTT discovery verified: four devices appear as `Heating Room 1`, `Heating Room 2`, `Heating Room 3`, and `Heating Room 4`.
- Relay-to-room mapping is a guess; check during installation and fix via HA selects. Relay ON energises the actuator, which opens the valve.

## Out of scope
- Boiler control: the boiler (`Gas Boiler Heating` in HA) runs independently of heatstack.

## TODO
1. Installation: confirm each relay drives the intended room's actuator.

## Later / optional
- Fit a per-zone thermal model from `outdoor_history.csv` once a few weeks of data exist.
- Valve exercising (anti-seizure).
- Boiler control (interface unknown).
- Separate MQTT user for the controller vs. the Sonoff.
- Additional Sonoff devices and sensors (config only).

## Notes
- Tasmota HTTP needs a Referer: `curl -e http://DEVICE_IP/ "http://DEVICE_IP/cm?cmnd=..."`.
- `failsafe_pulse` must be ≥112s and greater than `relay_keepalive`.
- Hardware e2e: `E2E_HARDWARE=1 E2E_BROKER=tcp://MQTT_BROKER_IP:1883 E2E_MQTT_USER=... E2E_MQTT_PASSWORD=... E2E_TASMOTA_TOPIC=heating_device E2E_RELAYS=1,2,3 go test ./e2e/ -v -count=1`
