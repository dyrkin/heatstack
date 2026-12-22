package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"heatstack/internal/config"
)

func TestRenderDashboardUsesConfigNamesAndIDs(t *testing.T) {
	cfg := &config.Config{
		Zones: map[string]config.Zone{
			"room_d": {Name: "Room D", Device: "heater", Relay: 4},
			"room_b": {Name: `Room "B"`, Device: "heater", Relay: 2},
			"room_a": {Name: "Room A", Device: "heater", Relay: 1},
			"room_c": {Name: "Room C", Device: "heater", Relay: 3},
		},
	}
	template := `title: __ZONE_1_NAME__
zones:
  - id: __ZONE_1_ID__
    name: __ZONE_1_NAME__
  - id: __ZONE_2_ID__
    name: __ZONE_2_NAME__
    entity: sensor.heating___ZONE_2_ID___temperature
  - id: __ZONE_3_ID__
    name: __ZONE_3_NAME__
  - id: __ZONE_4_ID__
    name: __ZONE_4_NAME__
content: >-
  {% set zones = __ZONE_MAP__ %}
`
	got, err := renderDashboard(template, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `title: "Room A"`) ||
		!strings.Contains(got, `sensor.heating_room_b_temperature`) ||
		!strings.Contains(got, `{"Room A": "room_a", "Room \"B\"": "room_b", "Room C": "room_c", "Room D": "room_d"}`) {
		t.Fatalf("generated dashboard did not use configured zone order and names:\n%s", got)
	}
	var document any
	if err := yaml.Unmarshal([]byte(got), &document); err != nil {
		t.Fatalf("generated dashboard is not valid YAML: %v", err)
	}
}

func TestRenderDashboardRejectsUnsupportedZoneCount(t *testing.T) {
	cfg := &config.Config{Zones: map[string]config.Zone{"room": {Name: "Room"}}}
	if _, err := renderDashboard("__ZONE_MAP__", cfg); err == nil {
		t.Fatal("expected an error for unsupported zone count")
	}
}

func TestTrackedDashboardTemplateRendersAsYAML(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	template, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../homeassistant/dashboard.template.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Zones: map[string]config.Zone{}}
	for i := 1; i <= 4; i++ {
		id := fmt.Sprintf("room_%d", i)
		cfg.Zones[id] = config.Zone{Name: fmt.Sprintf("Room %d", i), Device: "heater", Relay: i}
	}
	generated, err := renderDashboard(string(template), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(generated, "sensor.heating_outdoor_average_temperature") {
		t.Fatal("expected the outdoor average temperature series")
	}
	for i := 1; i <= 4; i++ {
		entity := fmt.Sprintf("sensor.heating_room_%d_average_temperature", i)
		if strings.Contains(generated, entity) {
			t.Fatalf("room average temperature series should be omitted: %s", entity)
		}
	}
	var document any
	if err := yaml.Unmarshal([]byte(generated), &document); err != nil {
		t.Fatalf("generated dashboard is not valid YAML: %v", err)
	}
}
