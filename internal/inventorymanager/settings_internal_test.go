package inventorymanager

import (
	"testing"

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
