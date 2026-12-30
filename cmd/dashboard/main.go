package main

import (
	"flag"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"heatstack/internal/config"
)

type dashboardZone struct {
	ID         string
	Name       string
	Entity     string
	Floor      string
	FloorOrder int
	Device     string
	Relay      int
}

func main() {
	configPath := flag.String("config", "configs/config.yaml", "path to the local runtime config")
	templatePath := flag.String("template", "", "path to the dashboard template")
	outputPath := flag.String("output", "", "path for the generated dashboard")
	overview := flag.Bool("overview", false, "generate the separate compact overview dashboard")
	helpersPath := flag.String("helpers-output", "", "path for the overview floor visibility helpers")
	flag.Parse()

	if *helpersPath != "" && !*overview {
		fmt.Fprintln(os.Stderr, "-helpers-output requires -overview")
		os.Exit(1)
	}
	if *templatePath == "" {
		*templatePath = "homeassistant/dashboard.template.yaml"
		if *overview {
			*templatePath = "homeassistant/dashboard.overview.template.yaml"
		}
	}
	if *outputPath == "" {
		*outputPath = "homeassistant/dashboard.generated.yaml"
		if *overview {
			*outputPath = "homeassistant/dashboard.overview.generated.yaml"
		}
	}

	cfg, err := config.Load(*configPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "load config:", err)
		os.Exit(1)
	}
	template, err := os.ReadFile(*templatePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "read dashboard template:", err)
		os.Exit(1)
	}
	render := renderDashboard
	if *overview {
		render = renderOverviewDashboard
	}
	generated, err := render(string(template), cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "generate dashboard:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outputPath, []byte(generated), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "write dashboard:", err)
		os.Exit(1)
	}
	fmt.Println("Generated local dashboard:", *outputPath)
	if *helpersPath != "" {
		zones, err := dashboardZones(cfg)
		if err != nil {
			fmt.Fprintln(os.Stderr, "generate helpers:", err)
			os.Exit(1)
		}
		if err := os.WriteFile(*helpersPath, []byte(renderOverviewHelpers(zones)), 0o600); err != nil {
			fmt.Fprintln(os.Stderr, "write helpers:", err)
			os.Exit(1)
		}
		fmt.Println("Generated floor visibility helpers:", *helpersPath)
	}
}

func renderDashboard(template string, cfg *config.Config) (string, error) {
	zones, err := dashboardZones(cfg)
	if err != nil {
		return "", err
	}
	waterTarget, err := dashboardWaterTarget(cfg)
	if err != nil {
		return "", err
	}
	replacements := map[string]string{}
	var zoneEntries []string
	for _, zone := range zones {
		zoneEntries = append(zoneEntries, strconv.Quote(zone.Name)+": "+strconv.Quote(zone.Entity))
	}
	replacements["__ZONE_STATUS_CONDITIONS__"] = renderZoneStatusConditions(zones)
	replacements["__ZONE_ROOM_CARDS__"] = renderZoneRoomCards(zones)
	replacements["__ZONE_TEMPERATURE_ENTITIES__"] = renderZoneEntities(zones, "sensor", "temperature")
	replacements["__ZONE_DEMAND_ENTITIES__"] = renderZoneEntities(zones, "binary_sensor", "heating_demand")
	replacements["__ZONE_HISTORY_CARDS__"] = renderZoneHistoryCards(zones)
	replacements["__ZONE_DIAGNOSTIC_CARDS__"] = renderZoneDiagnosticCards(zones)
	replacements["__ZONE_MAP__"] = "{" + strings.Join(zoneEntries, ", ") + "}"

	if strings.Contains(template, "__WATER_TARGET_ENTITY__") {
		entity := ""
		if waterTarget != "" {
			entity = fmt.Sprintf("              - entity: %s\n                name: Heating circuit target\n", waterTarget)
		}
		template = strings.ReplaceAll(template, "__WATER_TARGET_ENTITY__", entity)
	}
	if strings.Contains(template, "__WATER_TARGET_HISTORY_ENTITY__") {
		entity := ""
		if waterTarget != "" {
			entity = fmt.Sprintf("                  - entity: %s\n                    name: Heating circuit target\n", waterTarget)
		}
		template = strings.ReplaceAll(template, "__WATER_TARGET_HISTORY_ENTITY__", entity)
	}
	for token, value := range replacements {
		if !strings.Contains(template, token) {
			return "", fmt.Errorf("dashboard template is missing token %s", token)
		}
		template = strings.ReplaceAll(template, token, value)
	}
	if strings.Contains(template, "__ZONE_") {
		return "", fmt.Errorf("dashboard template contains an unresolved zone token")
	}
	return template, nil
}

var waterTargetEntityPattern = regexp.MustCompile(`^sensor\.[a-z0-9_]+$`)

func dashboardWaterTarget(cfg *config.Config) (string, error) {
	entity := cfg.Dashboard.WaterTargetEntity
	if entity != "" && !waterTargetEntityPattern.MatchString(entity) {
		return "", fmt.Errorf("dashboard.water_target_entity must be a Home Assistant sensor entity ID")
	}
	return entity, nil
}

func dashboardZones(cfg *config.Config) ([]dashboardZone, error) {
	zones := make([]dashboardZone, 0, len(cfg.Zones))
	floorOrders := make(map[string]int)
	for _, id := range cfg.ZoneIDs() {
		zone := cfg.Zones[id]
		if order, ok := floorOrders[zone.Floor]; ok && order != zone.FloorOrder {
			return nil, fmt.Errorf("floor %q has inconsistent floor_order values", zone.Floor)
		}
		floorOrders[zone.Floor] = zone.FloorOrder
		name := zone.DashboardName
		if name == "" {
			name = zone.Name
		}
		zones = append(zones, dashboardZone{
			ID: id, Name: name, Entity: dashboardEntitySuffix(zone.Name),
			Floor: zone.Floor, FloorOrder: zone.FloorOrder, Device: zone.Device, Relay: zone.Relay,
		})
	}
	sort.Slice(zones, func(i, j int) bool {
		if zones[i].FloorOrder != zones[j].FloorOrder {
			return zones[i].FloorOrder < zones[j].FloorOrder
		}
		if zones[i].Floor != zones[j].Floor {
			return zones[i].Floor < zones[j].Floor
		}
		if zones[i].Device != zones[j].Device {
			return zones[i].Device < zones[j].Device
		}
		if zones[i].Relay != zones[j].Relay {
			return zones[i].Relay < zones[j].Relay
		}
		return zones[i].ID < zones[j].ID
	})
	if len(zones) == 0 {
		return nil, fmt.Errorf("dashboard requires at least one zone")
	}
	return zones, nil
}

func renderZoneStatusConditions(zones []dashboardZone) string {
	var out strings.Builder
	for _, zone := range zones {
		fmt.Fprintf(&out, "                  - condition: state\n                    entity: sensor.heating_%s_status\n                    state_not: ok\n", zone.Entity)
	}
	return out.String()
}

func renderZoneRoomCards(zones []dashboardZone) string {
	var out strings.Builder
	lastFloor := ""
	for i, zone := range zones {
		if i == 0 || zone.Floor != lastFloor {
			if zone.Floor != "" {
				fmt.Fprintf(&out, "          - type: heading\n            heading: %s\n            icon: mdi:floor-plan\n", strconv.Quote(zone.Floor))
			}
			out.WriteString("          - type: grid\n            columns: 2\n            square: false\n            cards:\n")
		}
		lastFloor = zone.Floor
		fmt.Fprintf(&out, `              - type: vertical-stack
                cards:
                  - type: thermostat
                    entity: climate.heating_%s
                    name: %s
                  - type: entities
                    show_header_toggle: false
                    entities:
                      - entity: sensor.heating_%s_control_reason
                        name: Why
                      - entity: sensor.heating_%s_last_decision
                        name: Last decision
                      - entity: sensor.heating_%s_actuator
                        name: Valve
                      - entity: number.heating_%s_hysteresis
                        name: Hysteresis
                  - type: markdown
                    title: Decision details
                    content: >-
                      {%% set d = state_attr('sensor.heating_%s_last_decision', 'temperature') %%}
                      **Temperature:** {{ d | round(1) if d is not none else 'unknown' }} °C<br>
                      **Target:** {{ state_attr('sensor.heating_%s_last_decision', 'target') | default('unknown', true) }} °C<br>
                      **Outdoor:** {{ state_attr('sensor.heating_%s_last_decision', 'outdoor_temperature') | default('unknown', true) }} °C<br>
                      **Water recommendation:** {{ state_attr('sensor.heating_%s_last_decision', 'recommended_water_temperature') | default('unknown', true) }} °C<br>
                      **Lock remaining:** {{ state_attr('sensor.heating_%s_last_decision', 'lock_remaining_minutes') | default(0, true) | round(1) }} min
`, zone.Entity, strconv.Quote(zone.Name), zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity)
	}
	return out.String()
}

func renderZoneEntities(zones []dashboardZone, domain, entity string) string {
	var out strings.Builder
	for _, zone := range zones {
		fmt.Fprintf(&out, "                  - entity: %s.heating_%s_%s\n                    name: %s\n", domain, zone.Entity, entity, strconv.Quote(zone.Name))
	}
	return out.String()
}

func renderZoneHistoryCards(zones []dashboardZone) string {
	var out strings.Builder
	for _, zone := range zones {
		fmt.Fprintf(&out, `              - type: history-graph
                title: %s
                hours_to_show: 24
                show_names: true
                entities:
                  - entity: sensor.heating_%s_temperature
                    name: Temperature
                  - entity: binary_sensor.heating_%s_heating_demand
                    name: Demand
                  - entity: binary_sensor.heating_%s_relay_state
                    name: Relay
                  - entity: sensor.heating_%s_control_reason
                    name: Reason
`, strconv.Quote(zone.Name), zone.Entity, zone.Entity, zone.Entity, zone.Entity)
	}
	return out.String()
}

func renderZoneDiagnosticCards(zones []dashboardZone) string {
	var out strings.Builder
	for _, zone := range zones {
		fmt.Fprintf(&out, `              - type: entities
                title: %s
                show_header_toggle: false
                entities:
                  - entity: sensor.heating_%s_status
                    name: Status
                  - entity: sensor.heating_%s_control_reason
                    name: Reason
                  - entity: sensor.heating_%s_relay_lock_remaining
                    name: Relay lock remaining
                  - entity: sensor.heating_%s_sensor_age
                    name: Sensor age
                  - entity: binary_sensor.heating_%s_relay_state
                    name: Relay state
                  - type: section
                    label: Mapping
                  - entity: select.heating_%s_temperature_sensor
                    name: Temperature sensor
                  - entity: select.heating_%s_relay
                    name: Relay
`, strconv.Quote(zone.Name), zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity)
	}
	return out.String()
}

func dashboardEntitySuffix(name string) string {
	var out strings.Builder
	separator := false
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			if separator && out.Len() > 0 {
				out.WriteByte('_')
			}
			out.WriteRune(r)
			separator = false
		} else {
			separator = true
		}
	}
	return out.String()
}
