// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"testing"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

func TestTimeOfDaySettingIsWrittenAsHoursAndMinutes(t *testing.T) {
	def := settingDef{key: "test.time", kind: inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY}

	for _, value := range []string{"00:00", "07:30", "23:59"} {
		got, err := def.parse(value)
		if err != nil || got != value {
			t.Errorf("parse(%q) = %q, %v; want it back unchanged", value, got, err)
		}
	}
	// A missing leading zero is put back.
	if got, err := def.parse("7:30"); err != nil || got != "07:30" {
		t.Errorf("parse(%q) = %q, %v; want %q", "7:30", got, err, "07:30")
	}
	for _, value := range []string{"", "07:3", "24:00", "07:60", "0730", "07:30:00", "7.30", "07:30 ", "noon", "-1:00"} {
		if got, err := def.parse(value); err == nil {
			t.Errorf("parse(%q) = %q, want an error", value, got)
		}
	}
}

// A default the inventory manager applies itself is marked when it is the
// config's and not the one built in.
func TestDescribeMarksADefaultFromTheConfig(t *testing.T) {
	cfg := (&Config{StaleAfter: 8 * time.Second}).withDefaults()
	s := &Server{cfg: cfg, defs: settingDefs(cfg)}
	for _, st := range s.describe(nil, nil) {
		want := st.GetKey() == KeyNodeStaleAfter
		if st.GetDefaultFromConfig() != want {
			t.Errorf("%s: default_from_config = %v, want %v", st.GetKey(), st.GetDefaultFromConfig(), want)
		}
		if want && (st.GetDefaultValue() != "8s" || st.GetRunningValue() != "8s") {
			t.Errorf("%s: default %q, running %q; want 8s", st.GetKey(), st.GetDefaultValue(), st.GetRunningValue())
		}
	}
}
