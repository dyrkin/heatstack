package main

import (
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	"heatstack/internal/config"
)

func renderOverviewDashboard(template string, cfg *config.Config) (string, error) {
	zones, err := dashboardZones(cfg)
	if err != nil {
		return "", err
	}
	waterTarget, err := dashboardWaterTarget(cfg)
	if err != nil {
		return "", err
	}
	waterBadge := ""
	if waterTarget != "" {
		waterBadge = fmt.Sprintf(`              - type: entity
                entity: %s
                name: Water target
                icon: mdi:water-thermometer
                state_content: [name, state]
                tap_action:
                  action: more-info`, waterTarget)
	}

	var entries []string
	var entities strings.Builder
	for _, zone := range zones {
		entries = append(entries, "["+strconv.Quote(zone.Name)+", "+strconv.Quote(zone.Entity)+"]")
		fmt.Fprintf(&entities, "              - climate.heating_%s\n              - sensor.heating_%s_status\n              - binary_sensor.heating_%s_heating_demand\n              - binary_sensor.heating_%s_relay_state\n              - sensor.heating_%s_actuator\n", zone.Entity, zone.Entity, zone.Entity, zone.Entity, zone.Entity)
	}
	replacements := map[string]string{
		"__ZONE_LIST__":              "[" + strings.Join(entries, ", ") + "]",
		"__ZONE_SUMMARY_ENTITIES__":  entities.String(),
		"__ZONE_OVERVIEW_SECTIONS__": renderOverviewSections(zones),
		"__ZONE_HEATING_HISTORY__":   renderOverviewHeatingHistory(zones),
		"__WATER_TARGET_BADGE__":     waterBadge,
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

func renderOverviewHeatingHistory(zones []dashboardZone) string {
	const maxEntities = 8
	var out strings.Builder
	charts := (len(zones) + maxEntities - 1) / maxEntities
	for i := 0; i < len(zones); i += maxEntities {
		end := min(i+maxEntities, len(zones))
		title := "Heating demand"
		if charts > 1 {
			title += fmt.Sprintf(" (%d/%d)", i/maxEntities+1, charts)
		}
		fmt.Fprintf(&out, `          - type: history-graph
            title: %s
            hours_to_show: 24
            label_position: side
            grid_options:
              columns: full
            entities:
`, strconv.Quote(title))
		for _, zone := range zones[i:end] {
			fmt.Fprintf(&out, "              - entity: binary_sensor.heating_%s_heating_demand\n                name: %s\n", zone.Entity, strconv.Quote(zone.Name))
		}
	}
	return out.String()
}

func forEachFloor(zones []dashboardZone, render func(string, []dashboardZone)) {
	for i := 0; i < len(zones); {
		j := i + 1
		for j < len(zones) && zones[j].Floor == zones[i].Floor {
			j++
		}
		floor := zones[i].Floor
		if floor == "" {
			floor = "Rooms"
		}
		render(floor, zones[i:j])
		i = j
	}
}

func overviewFloorHelper(floor string) string {
	h := fnv.New64a()
	_, _ = h.Write([]byte(floor))
	return fmt.Sprintf("heatstack_overview_floor_%016x", h.Sum64())
}

func renderOverviewHelpers(zones []dashboardZone) string {
	var out strings.Builder
	forEachFloor(zones, func(floor string, rooms []dashboardZone) {
		fmt.Fprintf(&out, "%s:\n  name: %s\n", overviewFloorHelper(rooms[0].Floor),
			strconv.Quote("Heating overview: "+floor+" rooms visible"))
	})
	return out.String()
}

type valveAppearance struct {
	label, icon, color, condition string
}

var valveAppearances = []valveAppearance{
	{"", "mdi:radiator", "deep-orange", `state: "open"`},
	{"Valve opening", "mdi:radiator", "amber", `state: "opening"`},
	{"", "mdi:radiator-off", "blue", `state: "closed"`},
	{"Valve closing", "mdi:radiator-off", "blue", `state: "closing"`},
	{"Valve unknown", "mdi:help-circle-outline", "grey", `state_not: ["open", "opening", "closed", "closing"]`},
}

func renderOverviewSections(zones []dashboardZone) string {
	var out strings.Builder
	forEachFloor(zones, func(floor string, rooms []dashboardZone) {
		helper := "input_boolean." + overviewFloorHelper(rooms[0].Floor)
		out.WriteString("      - type: grid\n        column_span: 3\n        cards:\n")
		for _, state := range []struct {
			name, icon, condition, value string
		}{
			{floor + " - Hide rooms", "mdi:chevron-up", "state_not", "off"},
			{floor + " - Show rooms", "mdi:chevron-down", "state", "off"},
		} {
			fmt.Fprintf(&out, `          - type: tile
            entity: %s
            name: %s
            icon: %s
            hide_state: true
            tap_action:
              action: toggle
            icon_tap_action:
              action: toggle
            grid_options:
              columns: full
              rows: auto
            visibility:
              - condition: state
                entity: %s
                %s: %s
`, helper, strconv.Quote(state.name), state.icon, helper, state.condition, strconv.Quote(state.value))
		}
		for _, zone := range rooms {
			fmt.Fprintf(&out, `      - type: grid
        background: true
        visibility:
          - condition: state
            entity: %s
            state_not: "off"
        cards:
          - type: heading
            heading: %s
            heading_style: subtitle
            icon: mdi:floor-plan
            badges:
`, helper, strconv.Quote("Room status"))
			valve := "sensor.heating_" + zone.Entity + "_actuator"
			climate := "climate.heating_" + zone.Entity
			for _, appearance := range valveAppearances {
				stateContent := "state_content: [name, state]"
				if appearance.label == "" {
					stateContent = "show_state: false"
				}
				fmt.Fprintf(&out, `              - type: entity
                entity: %s
                name: Valve
                icon: %s
                color: %s
                %s
                tap_action:
                  action: more-info
                visibility:
                  - condition: state
                    entity: %s
                    %s
`, valve, appearance.icon, appearance.color, stateContent, valve, appearance.condition)
			}
			fmt.Fprintf(&out, `              - type: entity
                entity: sensor.heating_%s_control_reason
                name: Reason
                state_content: [name, state]
                tap_action:
                  action: more-info
`, zone.Entity)
			for _, appearance := range valveAppearances {
				visibility := fmt.Sprintf(`              - condition: state
                entity: %s
                state_not: "off"
              - condition: state
                entity: %s
                %s
`, climate, valve, appearance.condition)
				renderRoomTile(&out, zone, appearance.label, appearance.icon, appearance.color, visibility)
			}
			renderRoomTile(&out, zone, "Thermostat off", "mdi:power", "grey", fmt.Sprintf(`              - condition: state
                entity: %s
                state: "off"
`, climate))
			fmt.Fprintf(&out, `          - type: tile
            entity: sensor.heating_%s_temperature
            name: Temperature - 24h
            icon: mdi:chart-line
            color: teal
            features_position: inline
            features:
              - type: trend-graph
                hours_to_show: 24
                detail: true
            tap_action:
              action: more-info
            icon_tap_action:
              action: more-info
            grid_options:
              columns: 12
              rows: auto
          - type: tile
            entity: number.heating_%s_hysteresis
            name: Hysteresis
            icon: mdi:thermometer-chevron-up
            hide_state: true
            features_position: inline
            features:
              - type: numeric-input
                style: buttons
            tap_action:
              action: more-info
            icon_tap_action:
              action: more-info
            grid_options:
              columns: 12
              rows: auto
`, zone.Entity, zone.Entity)
		}
	})
	return out.String()
}

func renderRoomTile(out *strings.Builder, zone dashboardZone, activity, icon, color, visibility string) {
	name := zone.Name
	if activity != "" {
		name += " - " + activity
	}
	fmt.Fprintf(out, `          - type: tile
            entity: climate.heating_%s
            name: %s
            icon: %s
            color: %s
            state_content: current_temperature
            features_position: inline
            features:
              - type: target-temperature
                style: buttons
            tap_action:
              action: none
            icon_tap_action:
              action: none
            grid_options:
              columns: 12
              rows: auto
            visibility:
%s`, zone.Entity, strconv.Quote(name), icon, color, visibility)
}
