package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// ZoneState holds the user-adjustable settings that must survive restarts.
type ZoneState struct {
	Target      float64   `json:"target"`
	Hysteresis  float64   `json:"hysteresis,omitempty"`
	Mode        string    `json:"mode"`
	Sensor      string    `json:"sensor,omitempty"`
	Relay       string    `json:"relay,omitempty"` // "<device>/<channel>"
	SensorValue float64   `json:"sensor_value,omitempty"`
	SensorAt    time.Time `json:"sensor_at,omitempty"`
	Desired     bool      `json:"desired,omitempty"`
	ChangedAt   time.Time `json:"changed_at,omitempty"`
}

// OutdoorState is the long-term outdoor average and the season derived from
// it, so the summer lockout survives restarts.
type OutdoorState struct {
	Mean   float64   `json:"mean"`
	MeanAt time.Time `json:"mean_at"`
	Since  time.Time `json:"since"`
	Summer bool      `json:"summer,omitempty"`
}

type Store struct {
	path string
}

func New(path string) *Store { return &Store{path: path} }

func (s *Store) Load() (map[string]ZoneState, error) {
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]ZoneState{}, nil
	}
	if err != nil {
		return nil, err
	}
	m := map[string]ZoneState{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	return m, nil
}

func (s *Store) Save(m map[string]ZoneState) error { return writeJSON(s.path, m) }

func (s *Store) outdoorPath() string { return s.path + ".outdoor" }

// LoadOutdoor returns the saved outdoor state; ok is false if there is none.
func (s *Store) LoadOutdoor() (OutdoorState, bool, error) {
	raw, err := os.ReadFile(s.outdoorPath())
	if errors.Is(err, os.ErrNotExist) {
		return OutdoorState{}, false, nil
	}
	if err != nil {
		return OutdoorState{}, false, err
	}
	var o OutdoorState
	if err := json.Unmarshal(raw, &o); err != nil {
		return OutdoorState{}, false, err
	}
	return o, true, nil
}

func (s *Store) SaveOutdoor(o OutdoorState) error { return writeJSON(s.outdoorPath(), o) }

func writeJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
