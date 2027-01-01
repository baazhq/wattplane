// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package mock

import "encoding/json"

// PlayedConfig is what a request with this JSON body would play.
func (s *Sim) PlayedConfig(body string) (ReplayConfig, error) {
	var p playRequest
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		return ReplayConfig{}, err
	}
	return s.config(p)
}
