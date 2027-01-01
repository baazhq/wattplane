// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package dcgm

import (
	_ "embed" // for the built-in profiles
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// DefaultProfile names the profile used for a product that has none.
const DefaultProfile = "default"

//go:embed profiles.yaml
var _builtinProfiles []byte

// Profile is the power figures of one GPU product.
type Profile struct {
	// MinLimitMW and MaxLimitMW are the range of limits the GPU accepts.
	MinLimitMW int64 `yaml:"min_limit_mw"`
	MaxLimitMW int64 `yaml:"max_limit_mw"`
	// DefaultLimitMW is the limit after a reboot.
	DefaultLimitMW int64 `yaml:"default_limit_mw"`
	// SafeLimitMW may be zero, which means MinLimitMW.
	SafeLimitMW int64 `yaml:"safe_limit_mw"`
	// IdleMW is the draw at 0% utilization. Used only when power is
	// simulated.
	IdleMW int64 `yaml:"idle_mw"`
}

// Profiles maps a GPU product, as the DCGM exporter names it, to its power
// figures.
type Profiles map[string]Profile

// BuiltinProfiles returns the profiles built into the binary.
func BuiltinProfiles() (Profiles, error) {
	return parseProfiles(_builtinProfiles)
}

// LoadProfiles reads profiles from a YAML file.
func LoadProfiles(path string) (Profiles, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read power profiles: %w", err)
	}
	p, err := parseProfiles(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return p, nil
}

func parseProfiles(raw []byte) (Profiles, error) {
	var file struct {
		Profiles Profiles `yaml:"profiles"`
	}
	if err := yaml.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("parse power profiles: %w", err)
	}
	if len(file.Profiles) == 0 {
		return nil, errors.New("no power profiles defined")
	}
	for name, p := range file.Profiles {
		if err := p.validate(); err != nil {
			return nil, fmt.Errorf("profile %s: %w", name, err)
		}
	}
	return file.Profiles, nil
}

func (p Profile) validate() error {
	switch {
	case p.MinLimitMW <= 0:
		return errors.New("min_limit_mw: must be positive")
	case p.MaxLimitMW < p.MinLimitMW:
		return errors.New("max_limit_mw: must not be below min_limit_mw")
	case p.DefaultLimitMW < p.MinLimitMW || p.DefaultLimitMW > p.MaxLimitMW:
		return errors.New("default_limit_mw: must be between min_limit_mw and max_limit_mw")
	case p.SafeLimitMW != 0 && (p.SafeLimitMW < p.MinLimitMW || p.SafeLimitMW > p.MaxLimitMW):
		return errors.New("safe_limit_mw: must be zero or between min_limit_mw and max_limit_mw")
	case p.IdleMW < 0 || p.IdleMW > p.MaxLimitMW:
		return errors.New("idle_mw: must be between zero and max_limit_mw")
	}
	return nil
}

// lookup returns the profile of a product, or the default profile.
func (p Profiles) lookup(product string) (Profile, error) {
	if prof, ok := p[product]; ok {
		return prof, nil
	}
	if prof, ok := p[DefaultProfile]; ok {
		return prof, nil
	}
	return Profile{}, fmt.Errorf("no power profile for GPU product %q and no %q profile", product, DefaultProfile)
}
