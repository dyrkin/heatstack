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

func (s *Store) Save(m map[string]ZoneState) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*")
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
	return os.Rename(tmp.Name(), s.path)
}
