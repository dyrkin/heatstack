package main

import (
	"os"
	"path/filepath"
	"reflect"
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
	template := `zones: __ZONE_MAP__
conditions:
__ZONE_STATUS_CONDITIONS__
rooms:
__ZONE_ROOM_CARDS__
temperatures:
__ZONE_TEMPERATURE_ENTITIES__
demand:
__ZONE_DEMAND_ENTITIES__
history:
__ZONE_HISTORY_CARDS__
diagnostics:
__ZONE_DIAGNOSTIC_CARDS__
`
	got, err := renderDashboard(template, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, `name: "Room A"`) ||
		!strings.Contains(got, `sensor.heating_room_b_temperature`) ||
		!strings.Contains(got, `binary_sensor.heating_room_c_heating_demand`) ||
		!strings.Contains(got, `{"Room A": "room_a", "Room \"B\"": "room_b", "Room C": "room_c", "Room D": "room_d"}`) {
		t.Fatalf("generated dashboard did not use configured zone order and names:\n%s", got)
	}
	var document any
	if err := yaml.Unmarshal([]byte(got), &document); err != nil {
		t.Fatalf("generated dashboard is not valid YAML: %v", err)
	}
}

func TestDashboardNameChangesDisplayWithoutChangingEntityID(t *testing.T) {
	cfg := &config.Config{Zones: map[string]config.Zone{
		"living_room": {
			Name:          "Living room",
			DashboardName: "Living room + kitchen",
			Device:        "heater",
			Relay:         1,
		},
	}}
	zones, err := dashboardZones(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(zones) != 1 || zones[0].Name != "Living room + kitchen" || zones[0].Entity != "living_room" {
		t.Fatalf("dashboard name should change only the display label: %+v", zones)
	}
	history := renderOverviewHeatingHistory(zones)
	if !strings.Contains(history, `entity: binary_sensor.heating_living_room_heating_demand`) ||
		!strings.Contains(history, `name: "Living room + kitchen"`) {
		t.Fatalf("heating history did not use the display name and stable entity ID:\n%s", history)
	}
}

func TestRenderDashboardRequiresZones(t *testing.T) {
	cfg := &config.Config{Zones: map[string]config.Zone{}}
	if _, err := renderDashboard("__ZONE_MAP__", cfg); err == nil || !strings.Contains(err.Error(), "at least one zone") {
		t.Fatalf("expected a missing-zone error, got %v", err)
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
	cfg := &config.Config{Zones: map[string]config.Zone{
		"upper_a": {Name: "Room A", Floor: "First floor", FloorOrder: 1, Device: "heater_1", Relay: 1},
		"upper_b": {Name: "Room B", Floor: "First floor", FloorOrder: 1, Device: "heater_1", Relay: 2},
		"upper_c": {Name: "Room C", Floor: "First floor", FloorOrder: 1, Device: "heater_1", Relay: 3},
		"upper_d": {Name: "Room D", Floor: "First floor", FloorOrder: 1, Device: "heater_1", Relay: 4},
		"lower_e": {Name: "Room E", Floor: "Ground floor", Device: "heater_2", Relay: 1},
		"lower_f": {Name: "Room F", Floor: "Ground floor", Device: "heater_2", Relay: 2},
		"lower_g": {Name: "Room G", Floor: "Ground floor", Device: "heater_2", Relay: 3},
	}}
	generated, err := renderDashboard(string(template), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(generated, "sensor.heating_outdoor_average_temperature") {
		t.Fatal("expected the outdoor average temperature series")
	}
	for _, id := range []string{"room_a", "room_b", "room_c", "room_d", "room_e", "room_f", "room_g"} {
		entity := "sensor.heating_" + id + "_average_temperature"
		if strings.Contains(generated, entity) {
			t.Fatalf("room average temperature series should be omitted: %s", entity)
		}
	}
	for _, expected := range []string{
		"heading: Heating zones",
		"title: Zone temperatures",
		"heading: Per zone (24 h)",
		"**Temperature:**",
		"climate.heating_room_e",
		"climate.heating_room_f",
		"sensor.heating_room_f_temperature",
		"binary_sensor.heating_room_g_heating_demand",
		"select.heating_room_g_relay",
		"heading: \"Ground floor\"",
	} {
		if !strings.Contains(generated, expected) {
			t.Errorf("generated dashboard missing %q", expected)
		}
	}
	var document struct {
		Views []struct {
			Sections []struct {
				Cards []struct {
					Type    string
					Heading string
					Cards   []struct {
						Cards []struct{ Entity string }
					}
				}
			}
		}
	}
	if err := yaml.Unmarshal([]byte(generated), &document); err != nil {
		t.Fatalf("generated dashboard is not valid YAML: %v", err)
	}
	cards := document.Views[0].Sections[1].Cards
	if len(cards) != 5 || cards[1].Heading != "Ground floor" || cards[2].Type != "grid" ||
		cards[3].Heading != "First floor" || cards[4].Type != "grid" {
		t.Fatalf("unexpected floor groups: %+v", cards)
	}
	for _, test := range []struct {
		index int
		want  []string
	}{
		{2, []string{"climate.heating_room_e", "climate.heating_room_f", "climate.heating_room_g"}},
		{4, []string{"climate.heating_room_a", "climate.heating_room_b", "climate.heating_room_c", "climate.heating_room_d"}},
	} {
		var got []string
		for _, room := range cards[test.index].Cards {
			if len(room.Cards) == 0 {
				t.Fatal("room stack has no thermostat")
			}
			got = append(got, room.Cards[0].Entity)
		}
		if !reflect.DeepEqual(got, test.want) {
			t.Errorf("floor rooms = %v, want %v", got, test.want)
		}
	}
}

func TestRenderDashboardRejectsInconsistentFloorOrder(t *testing.T) {
	cfg := &config.Config{Zones: map[string]config.Zone{
		"a": {Floor: "First floor", FloorOrder: 1},
		"b": {Floor: "First floor", FloorOrder: 2},
	}}
	if _, err := renderDashboard("", cfg); err == nil || !strings.Contains(err.Error(), "inconsistent floor_order") {
		t.Fatalf("expected inconsistent floor order error, got %v", err)
	}
}

func TestDashboardOptionalWaterTarget(t *testing.T) {
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("could not locate test source")
	}
	for _, test := range []struct {
		template string
		render   func(string, *config.Config) (string, error)
		count    int
	}{
		{"dashboard.template.yaml", renderDashboard, 2},
		{"dashboard.overview.template.yaml", renderOverviewDashboard, 1},
	} {
		t.Run(test.template, func(t *testing.T) {
			template, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../homeassistant", test.template))
			if err != nil {
				t.Fatal(err)
			}
			cfg := &config.Config{Zones: map[string]config.Zone{"a": {Name: "Room A"}}}
			for _, entity := range []string{"", "sensor.boiler_target"} {
				cfg.Dashboard.WaterTargetEntity = entity
				generated, err := test.render(string(template), cfg)
				if err != nil {
					t.Fatal(err)
				}
				var document any
				if err := yaml.Unmarshal([]byte(generated), &document); err != nil {
					t.Fatalf("generated dashboard is not valid YAML: %v", err)
				}
				want := 0
				if entity != "" {
					want = test.count
				}
				if strings.Contains(generated, "__WATER_TARGET") ||
					strings.Count(generated, "sensor.boiler_target") != want ||
					strings.Contains(generated, "ViCare") ||
					entity != "" && test.template == "dashboard.template.yaml" &&
						strings.Count(generated, "name: Heating circuit target") != want {
					t.Errorf("water target %q not rendered correctly", entity)
				}
			}
			cfg.Dashboard.WaterTargetEntity = "sensor.bad\nentity"
			if _, err := test.render(string(template), cfg); err == nil {
				t.Error("invalid entity ID was accepted")
			}
		})
	}
}
