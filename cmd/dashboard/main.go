package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"heatstack/internal/config"
)

type dashboardZone struct {
	ID     string
	Name   string
	Device string
	Relay  int
}

func main() {
	configPath := flag.String("config", "configs/config.yaml", "path to the local runtime config")
	templatePath := flag.String("template", "homeassistant/dashboard.template.yaml", "path to the dashboard template")
	outputPath := flag.String("output", "homeassistant/dashboard.generated.yaml", "path for the generated dashboard")
	flag.Parse()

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
	generated, err := renderDashboard(string(template), cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "generate dashboard:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outputPath, []byte(generated), 0o600); err != nil {
		fmt.Fprintln(os.Stderr, "write dashboard:", err)
		os.Exit(1)
	}
	fmt.Println("Generated local dashboard:", *outputPath)
}

func renderDashboard(template string, cfg *config.Config) (string, error) {
	zones := make([]dashboardZone, 0, len(cfg.Zones))
	for _, id := range cfg.ZoneIDs() {
		zone := cfg.Zones[id]
		zones = append(zones, dashboardZone{
			ID: id, Name: zone.Name, Device: zone.Device, Relay: zone.Relay,
		})
	}
	sort.Slice(zones, func(i, j int) bool {
		if zones[i].Device != zones[j].Device {
			return zones[i].Device < zones[j].Device
		}
		if zones[i].Relay != zones[j].Relay {
			return zones[i].Relay < zones[j].Relay
		}
		return zones[i].ID < zones[j].ID
	})
	if len(zones) != 4 {
		return "", fmt.Errorf("dashboard template requires exactly 4 zones; config has %d", len(zones))
	}

	replacements := map[string]string{}
	var zoneEntries []string
	for i, zone := range zones {
		name, err := json.Marshal(zone.Name)
		if err != nil {
			return "", fmt.Errorf("encode zone name: %w", err)
		}
		id, err := json.Marshal(zone.ID)
		if err != nil {
			return "", fmt.Errorf("encode zone id: %w", err)
		}
		slot := i + 1
		replacements[fmt.Sprintf("__ZONE_%d_ID__", slot)] = zone.ID
		replacements[fmt.Sprintf("__ZONE_%d_NAME__", slot)] = string(name)
		averageName, err := json.Marshal(zone.Name + " 24 h average")
		if err != nil {
			return "", fmt.Errorf("encode average label: %w", err)
		}
		replacements[fmt.Sprintf("__ZONE_%d_AVERAGE_NAME__", slot)] = string(averageName)
		zoneEntries = append(zoneEntries, string(name)+": "+string(id))
	}
	replacements["__ZONE_MAP__"] = "{" + strings.Join(zoneEntries, ", ") + "}"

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
