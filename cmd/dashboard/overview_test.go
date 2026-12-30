package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"heatstack/internal/config"
)

type overviewCondition struct {
	Condition  string
	Entity     string
	State      any
	StateNot   any                 `yaml:"state_not"`
	Conditions []overviewCondition `yaml:"conditions"`
}

type overviewCard struct {
	Type          string
	Heading       string
	Entity        string
	Icon          string
	Color         string
	EntityID      []string `yaml:"entity_id"`
	Name          string
	Title         string
	HoursToShow   int    `yaml:"hours_to_show"`
	LabelPosition string `yaml:"label_position"`
	Entities      []struct {
		Entity string
		Name   string
	}
	Content       string
	ShowEmpty     *bool                   `yaml:"show_empty"`
	HideState     bool                    `yaml:"hide_state"`
	TapAction     struct{ Action string } `yaml:"tap_action"`
	IconTapAction struct{ Action string } `yaml:"icon_tap_action"`
	GridOptions   struct{ Columns any }   `yaml:"grid_options"`
	Badges        []overviewBadge
	Visibility    []overviewCondition
	Features      []struct {
		Type   string
		Style  string
		Hours  int `yaml:"hours_to_show"`
		Detail bool
	}
}

type overviewBadge struct {
	Type         string
	Text         string
	Entity       string
	Icon         string
	Color        string
	ShowState    *bool    `yaml:"show_state"`
	StateContent []string `yaml:"state_content"`
	Visibility   []overviewCondition
}

func TestOverviewDashboard(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	template, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../homeassistant/dashboard.overview.template.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Zones: map[string]config.Zone{
		"a": {Name: "Room A", Floor: "Upstairs", FloorOrder: 1},
		"b": {Name: "Room B", Floor: "Downstairs", FloorOrder: 0},
		"c": {Name: "Room C", Floor: "Downstairs", FloorOrder: 0},
	}}
	generated, err := renderOverviewDashboard(string(template), cfg)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Views []struct {
			Path     string
			Theme    string
			Sections []struct {
				Background bool
				ColumnSpan int `yaml:"column_span"`
				Visibility []overviewCondition
				Cards      []overviewCard
			}
		}
	}
	if err := yaml.Unmarshal([]byte(generated), &document); err != nil {
		t.Fatalf("generated overview is not valid YAML: %v", err)
	}
	if len(document.Views) != 1 || document.Views[0].Path != "overview" {
		t.Fatalf("unexpected dashboard views: %+v", document.Views)
	}
	for _, view := range document.Views {
		if view.Theme != "Heatstack Calm" {
			t.Errorf("view %s does not use the overview theme", view.Path)
		}
	}
	overview := document.Views[0].Sections
	if len(overview) != 7 {
		t.Fatalf("unexpected floor grouping: %+v", overview)
	}
	history := overview[6]
	if history.ColumnSpan != 3 || len(history.Cards) != 2 {
		t.Fatalf("missing full-width heating history: %+v", history)
	}
	header := history.Cards[0]
	if header.Type != "heading" || header.Heading != "Heating activity" ||
		header.GridOptions.Columns != "full" || len(header.Badges) != 1 ||
		header.Badges[0].Text != "Last 24 hours" {
		t.Fatalf("unexpected heating history header: %+v", header)
	}
	chart := history.Cards[1]
	if chart.Type != "history-graph" || chart.HoursToShow != 24 || chart.GridOptions.Columns != "full" ||
		chart.LabelPosition != "side" || len(chart.Entities) != 3 {
		t.Fatalf("unexpected heating history chart: %+v", chart)
	}
	for i, room := range []struct{ entity, name string }{
		{"room_b", "Room B"},
		{"room_c", "Room C"},
		{"room_a", "Room A"},
	} {
		if chart.Entities[i].Entity != "binary_sensor.heating_"+room.entity+"_heating_demand" ||
			chart.Entities[i].Name != room.name {
			t.Errorf("unexpected heating history entity: %+v", chart.Entities[i])
		}
	}
	summary := overview[0].Cards[1]
	for _, entity := range []string{
		"climate.heating_room_b", "sensor.heating_room_b_status",
		"binary_sensor.heating_room_b_heating_demand", "binary_sensor.heating_room_b_relay_state",
		"sensor.heating_room_b_actuator",
	} {
		if !containsString(summary.EntityID, entity) {
			t.Errorf("summary does not watch %s", entity)
		}
	}
	if !strings.Contains(summary.Content, "Needs attention") {
		t.Error("summary must show unavailable or unhealthy zones")
	}
	if summary.ShowEmpty == nil || *summary.ShowEmpty || strings.Contains(summary.Content, "Relays on:") ||
		strings.Contains(summary.Content, "Each room has target") {
		t.Error("overview should hide the status text and empty alert card")
	}
	zones, err := dashboardZones(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var helpers map[string]struct{ Name string }
	if err := yaml.Unmarshal([]byte(renderOverviewHelpers(zones)), &helpers); err != nil {
		t.Fatalf("generated helpers are not valid YAML: %v", err)
	}
	for _, test := range []struct {
		index int
		floor string
	}{
		{1, "Downstairs"},
		{4, "Upstairs"},
	} {
		section := overview[test.index]
		helper := overviewFloorHelper(test.floor)
		entity := "input_boolean." + helper
		if helpers[helper].Name != "Heating overview: "+test.floor+" rooms visible" ||
			section.ColumnSpan != 3 || len(section.Cards) != 2 {
			t.Fatalf("missing floor header or helper: %+v", section)
		}
		for i, value := range []string{"on", "off"} {
			card := section.Cards[i]
			states := map[string]string{entity: value}
			if card.Type != "tile" || card.Entity != entity || !card.HideState ||
				card.TapAction.Action != "toggle" || card.IconTapAction.Action != "toggle" ||
				card.GridOptions.Columns != "full" ||
				!conditionsMatch(card.Visibility, states) ||
				conditionsMatch(section.Cards[1-i].Visibility, states) {
				t.Errorf("floor %s does not provide the right toggle for %s: %+v", test.floor, value, card)
			}
		}
	}
	for _, test := range []struct {
		index int
		floor string
		room  string
	}{
		{2, "Downstairs", "room_b"},
		{3, "Downstairs", "room_c"},
		{5, "Upstairs", "room_a"},
	} {
		section := overview[test.index]
		helper := "input_boolean." + overviewFloorHelper(test.floor)
		if !section.Background || len(section.Cards) != 9 || section.Cards[0].Heading != "Room status" ||
			!conditionsMatch(section.Visibility, map[string]string{helper: "on"}) ||
			conditionsMatch(section.Visibility, map[string]string{helper: "off"}) ||
			!conditionsMatch(section.Visibility, nil) {
			t.Fatalf("unexpected room section: %+v", section)
		}
		if badges := section.Cards[0].Badges; len(badges) != 6 ||
			badges[0].Entity != "sensor.heating_"+test.room+"_actuator" ||
			badges[5].Entity != "sensor.heating_"+test.room+"_control_reason" {
			t.Errorf("missing room status badges: %+v", badges)
		}
		for _, card := range section.Cards[1:7] {
			if card.Entity != "climate.heating_"+test.room || len(card.Features) != 1 ||
				card.Features[0].Type != "target-temperature" || card.Features[0].Style != "buttons" ||
				card.TapAction.Action != "none" || card.IconTapAction.Action != "none" {
				t.Errorf("room card must have target controls but no mode controls: %+v", card)
			}
		}
		chart := section.Cards[7]
		if chart.Entity != "sensor.heating_"+test.room+"_temperature" || len(chart.Features) != 1 ||
			chart.Features[0].Type != "trend-graph" || chart.Features[0].Hours != 24 || !chart.Features[0].Detail {
			t.Errorf("missing room temperature graph: %+v", chart)
		}
		hysteresis := section.Cards[8]
		if hysteresis.Entity != "number.heating_"+test.room+"_hysteresis" || len(hysteresis.Features) != 1 ||
			hysteresis.Features[0].Type != "numeric-input" {
			t.Errorf("missing room hysteresis control: %+v", hysteresis)
		}
	}
	if strings.Contains(generated, "| Room |") || strings.ContainsAny(generated, "🔥⚠️🟠⏳") {
		t.Error("overview should not use tables or emoji")
	}

	cards := overview[2].Cards[1:7]
	badges := overview[2].Cards[0].Badges[:5]
	for _, test := range []struct {
		valve, mode, label, icon, color string
	}{
		{"open", "heat", "", "mdi:radiator", "deep-orange"},
		{"opening", "heat", "Valve opening", "mdi:radiator", "amber"},
		{"closed", "heat", "", "mdi:radiator-off", "blue"},
		{"closing", "heat", "Valve closing", "mdi:radiator-off", "blue"},
		{"unknown", "heat", "Valve unknown", "mdi:help-circle-outline", "grey"},
		{"unavailable", "heat", "Valve unknown", "mdi:help-circle-outline", "grey"},
		{"open", "off", "Thermostat off", "mdi:power", "grey"},
	} {
		states := map[string]string{
			"sensor.heating_room_b_actuator": test.valve,
			"climate.heating_room_b":         test.mode,
		}
		var visible []overviewCard
		for _, card := range cards {
			if conditionsMatch(card.Visibility, states) {
				visible = append(visible, card)
			}
		}
		want := "Room B"
		if test.label != "" {
			want += " - " + test.label
		}
		if len(visible) != 1 || visible[0].Name != want ||
			visible[0].Icon != test.icon || visible[0].Color != test.color {
			t.Errorf("states %+v: visible cards = %+v, want %s with %s/%s", states, visible, want, test.icon, test.color)
		}
	}
	for _, valve := range []string{"opening", "open", "closing", "closed", "unknown", "unavailable"} {
		for _, mode := range []string{"heat", "off", "unknown", "unavailable"} {
			states := map[string]string{
				"sensor.heating_room_b_actuator": valve,
				"climate.heating_room_b":         mode,
			}
			cardCount, badgeCount := 0, 0
			for _, card := range cards {
				if conditionsMatch(card.Visibility, states) {
					cardCount++
				}
			}
			for _, badge := range badges {
				if conditionsMatch(badge.Visibility, states) {
					badgeCount++
					if valve == "open" || valve == "closed" {
						if badge.ShowState == nil || *badge.ShowState || len(badge.StateContent) != 0 {
							t.Errorf("valve %s badge should show only its icon: %+v", valve, badge)
						}
					} else if len(badge.StateContent) != 2 || badge.StateContent[0] != "name" || badge.StateContent[1] != "state" {
						t.Errorf("valve %s badge should retain its label and state: %+v", valve, badge)
					}
					if valve == "open" && badge.Color != "deep-orange" ||
						valve == "closed" && badge.Color != "blue" {
						t.Errorf("valve %s has wrong status badge: %+v", valve, badge)
					}
				}
			}
			if cardCount != 1 || badgeCount != 1 {
				t.Errorf("states %+v: %d cards and %d valve badges visible, want one each", states, cardCount, badgeCount)
			}
		}
	}
}

func TestOverviewHeatingHistorySplitsLargeZoneLists(t *testing.T) {
	zones := make([]dashboardZone, 9)
	for i := range zones {
		zones[i] = dashboardZone{Entity: string(rune('a' + i)), Name: "Room"}
	}
	var cards []overviewCard
	if err := yaml.Unmarshal([]byte(renderOverviewHeatingHistory(zones)), &cards); err != nil {
		t.Fatal(err)
	}
	if len(cards) != 2 || len(cards[0].Entities) != 8 || len(cards[1].Entities) != 1 {
		t.Fatalf("heating history did not split all zones: %+v", cards)
	}
	if cards[0].Title != "Heating demand (1/2)" ||
		cards[1].Title != "Heating demand (2/2)" ||
		cards[1].Entities[0].Entity != "binary_sensor.heating_i_heating_demand" {
		t.Errorf("unexpected heating history charts: %+v", cards)
	}
}

func TestOverviewHelpersDistinguishUnnamedFloor(t *testing.T) {
	cfg := &config.Config{Zones: map[string]config.Zone{
		"a": {Name: "Room A"},
		"b": {Name: "Room B", Floor: "Rooms"},
	}}
	zones, err := dashboardZones(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var helpers map[string]any
	if err := yaml.Unmarshal([]byte(renderOverviewHelpers(zones)), &helpers); err != nil {
		t.Fatal(err)
	}
	if len(helpers) != 2 || overviewFloorHelper("") == overviewFloorHelper("Rooms") {
		t.Fatalf("unnamed and named floors must have separate helpers: %v", helpers)
	}
}

func TestOverviewThemeHasLightAndDarkModes(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../homeassistant/heatstack-calm.theme.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var themes map[string]struct {
		Modes map[string]map[string]string
	}
	if err := yaml.Unmarshal(data, &themes); err != nil {
		t.Fatalf("theme is not valid YAML: %v", err)
	}
	theme, ok := themes["Heatstack Calm"]
	if !ok || len(theme.Modes["light"]) == 0 || len(theme.Modes["dark"]) == 0 {
		t.Fatalf("overview theme must support light and dark mode: %+v", themes)
	}
}

func conditionsMatch(conditions []overviewCondition, states map[string]string) bool {
	for _, c := range conditions {
		switch c.Condition {
		case "state":
			state := states[c.Entity]
			if state == "" {
				state = "unknown"
			}
			if (c.State != nil && !conditionValueContains(c.State, state)) ||
				(c.StateNot != nil && conditionValueContains(c.StateNot, state)) {
				return false
			}
		case "and":
			if !conditionsMatch(c.Conditions, states) {
				return false
			}
		case "or":
			matched := false
			for _, child := range c.Conditions {
				matched = matched || conditionsMatch([]overviewCondition{child}, states)
			}
			if !matched {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func conditionValueContains(value any, state string) bool {
	switch v := value.(type) {
	case string:
		return v == state
	case []any:
		for _, item := range v {
			if item == state {
				return true
			}
		}
	}
	return false
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

func TestOverviewDashboardRejectsMissingTemplateTokens(t *testing.T) {
	cfg := &config.Config{Zones: map[string]config.Zone{"a": {Name: "A"}}}
	if _, err := renderOverviewDashboard("__ZONE_LIST__", cfg); err == nil || !strings.Contains(err.Error(), "missing token") {
		t.Fatalf("expected missing-token error, got %v", err)
	}
}
