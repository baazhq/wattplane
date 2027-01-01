// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventorymanager

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata" // the time zone database, for site.time_zone: the image has none
	"unicode"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/inventorymanager/postgres"
)

// The keys of the settings. The part before the dot is the program that
// uses the setting.
const (
	KeyAgentReportInterval     = "agent.report_interval"
	KeyAgentRediscoverInterval = "agent.rediscover_interval"
	KeyAgentCallTimeout        = "agent.call_timeout"
	KeyAgentLimitMode          = "agent.limit_mode"
	KeyAgentBasePowerPoll      = "agent.base_power_poll_interval"
	KeySafeLimit               = "gpu.safe_limit"
	KeyNodeStaleAfter          = "inventory.node_stale_after"
	KeyLimitsValidFor          = "inventory.limits_valid_for"
	KeyControllerPollInterval  = "controller.poll_interval"
	KeyControllerSupplyStale   = "controller.supply_stale_after"
	KeyControllerInverterTime  = "controller.inverter_timeout"
	KeyControllerRaiseCooldown = "controller.raise_cooldown"
	KeyControllerMargin        = "controller.margin"
	KeyControllerMinRaise      = "controller.min_raise"
	KeyControllerBatteryUntil  = "controller.battery_until"
	KeyControllerHoldLimit     = "controller.hold_limit"
	KeyControllerReserveMargin = "controller.reserve_margin"
	KeyControllerReadyBy       = "controller.ready_by"
	KeyControllerNightAllow    = "controller.night_allowance"
	KeyControllerIdleRelease   = "controller.idle_release"
	KeyControllerIdleBelow     = "controller.idle_below"
	KeyControllerIdleAfter     = "controller.idle_after"
	KeyControllerOutsideNeeded = "controller.outside_budget_required"
	// The site: its name and the sizes of its power source. The console
	// reads them, and sends the sizes to the simulator with every replay.
	KeySiteName                = "site.name"
	KeySitePVPeak              = "site.pv_peak"
	KeySiteRatedAC             = "site.rated_ac"
	KeySiteBatteryCapacity     = "site.battery_capacity"
	KeySiteBatteryReserve      = "site.battery_reserve"
	KeySiteBatteryMaxDischarge = "site.battery_max_discharge"
	// The kind of the site's power source, and the sizes of a site on a
	// grid connection. The site controller reads the connection limit.
	KeySiteKind            = "site.kind"
	KeySiteConnectionLimit = "site.connection_limit"
	KeySiteOtherLoadPeak   = "site.other_load_peak"
	// Where the GPUs are, and for a room or a venue what the connection
	// limit was worked out from. Only the console reads them.
	KeySitePlace        = "site.place"
	KeySiteBreakerAmps  = "site.breaker_amps"
	KeySiteVoltage      = "site.voltage"
	KeySiteSupply       = "site.supply"
	KeySiteBreakerShare = "site.breaker_share"
	// What the site follows: a recorded day or its power as it is now.
	// Stored when the site is made, by SiteService.CreateSite alone.
	KeySiteSource = "site.source"
	// Where a real site's power is read, and the clock it keeps. The site
	// controller's loop of the site reads them.
	KeySiteEvccURL  = "site.evcc_url"
	KeySiteTimeZone = "site.time_zone"
)

// The words of the site.kind setting.
const (
	SiteKindSolarBattery = "solar_battery"
	SiteKindGrid         = "grid"
)

// The values of site.place, and of site.supply.
const (
	SitePlaceRack         = "rack"
	SitePlaceRoom         = "room"
	SitePlaceVenue        = "venue"
	SitePlaceShared       = "shared"
	SitePlaceSolarBattery = "solar_battery"

	SiteSupplySinglePhase = "single_phase"
	SiteSupplyThreePhase  = "three_phase"
)

// The words of the agent.limit_mode setting.
const (
	_modeRecommend  = "recommend"
	_modeAutonomous = "autonomous"
	_modeRestore    = "restore"
)

// The words of the controller.idle_release setting.
const (
	_idleReleaseOff = "off"
	_idleReleaseOn  = "on"
)

// The words of the controller.outside_budget_required setting.
const (
	_outsideRequiredOff = "off"
	_outsideRequiredOn  = "on"
)

// _settingsMaxAge is how long the settings read from the database are used
// before they are read again. A change made through this inventory manager
// is seen at once; the age only matters when another one made the change.
const _settingsMaxAge = time.Second

// settingDef describes one setting: what it is and which values it takes.
type settingDef struct {
	key  string
	kind inventoryv1.SettingKind
	desc string
	// def is the value used when none is stored.
	def string
	// fromFlag is true if, with no stored value, each program uses its own
	// start-up flag, of which def is the default.
	fromFlag bool
	// builtin is the default built into the inventory manager, for a
	// setting whose def comes from its config. Empty for the others.
	builtin string
	// min and max bound the value. Empty means no bound. With above, the
	// value must be above min, not at it. For a text setting max is the
	// most characters.
	min, max string
	above    bool
	choices  []string
	// check, if set, is asked about a text setting's value after the
	// checks every text gets.
	check func(string) error
}

// settingDefs returns every setting, ordered by key. The defaults of the
// settings the inventory manager applies itself come from cfg.
func settingDefs(cfg Config) []settingDef {
	duration := inventoryv1.SettingKind_SETTING_KIND_DURATION
	watts := inventoryv1.SettingKind_SETTING_KIND_WATTS
	percent := inventoryv1.SettingKind_SETTING_KIND_PERCENT
	defs := []settingDef{
		{
			key: KeyAgentReportInterval, kind: duration, def: cfg.ReportInterval.String(), builtin: DefaultReportInterval.String(), min: "100ms", max: "1m0s",
			desc: "How often each node agent reads its GPUs and reports them. A new limit reaches a GPU within this time.",
		},
		{
			key: KeyAgentRediscoverInterval, kind: duration, def: "30s", fromFlag: true, min: "1s", max: "1h0m0s",
			desc: "How often each node agent looks for a change in its node labels and GPUs.",
		},
		{
			key: KeyAgentCallTimeout, kind: duration, def: "5s", fromFlag: true, min: "100ms", max: "1m0s",
			desc: "How long a node agent waits for one call to the inventory manager or to its GPU backend.",
		},
		{
			key: KeyAgentBasePowerPoll, kind: duration, def: "10s", fromFlag: true, min: "1s", max: "10m0s",
			desc: "How often each node agent that reads its server's BMC asks it for the server's power, from which the node's base power is worked out.",
		},
		{
			key: KeyAgentLimitMode, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE, def: _modeRecommend, fromFlag: true,
			choices: []string{_modeAutonomous, _modeRecommend, _modeRestore},
			desc: "What node agents do with limits: \"autonomous\" sets them on the GPUs, \"recommend\" only records them for a person to apply. " +
				"\"restore\" sets every GPU to its default limit once, and after that acts as \"recommend\". " +
				"An agent that has no way to set limits stays in recommend mode.",
		},
		{
			key: KeySafeLimit, kind: watts, def: "0", min: "0",
			desc: "The limit every GPU falls to when the supply cannot be seen or the site controller stops, fitted into the range each GPU accepts. " +
				"0 means each GPU model's own safe limit.",
		},
		{
			key: KeyNodeStaleAfter, kind: duration, def: cfg.StaleAfter.String(), builtin: DefaultStaleAfter.String(), min: "100ms", max: "10m0s",
			desc: "How long after its last report a node counts as stale. Must be longer than " + KeyAgentReportInterval + ".",
		},
		{
			key: KeyLimitsValidFor, kind: duration, def: cfg.LimitsValidFor.String(), builtin: DefaultLimitsValidFor.String(), min: "1s", max: "10m0s",
			desc: "How long limits stay in force after the site controller's last tick. After that every GPU falls to its safe limit. " +
				"Must be longer than " + KeyAgentReportInterval + " and " + KeyControllerPollInterval + ".",
		},
		{
			key: KeyControllerPollInterval, kind: duration, def: "2s", fromFlag: true, min: "100ms", max: "1m0s",
			desc: "How often the site controller reads the inverters and decides limits.",
		},
		{
			key: KeyControllerSupplyStale, kind: duration, def: "15s", fromFlag: true, min: "1s", max: "10m0s",
			desc: "How long after the last good inverter reading the supply counts as stale. The controller then moves every GPU to its safe limit.",
		},
		{
			key: KeyControllerInverterTime, kind: duration, def: "3s", fromFlag: true, min: "100ms", max: "1m0s",
			desc: "How long the site controller waits for one inverter request.",
		},
		{
			key: KeyControllerRaiseCooldown, kind: duration, def: "2s", fromFlag: true, min: "0s", max: "10m0s",
			desc: "The least time between two raises of one GPU's limit. Limits are lowered at once.",
		},
		{
			key: KeyControllerMargin, kind: watts, def: "0", fromFlag: true, min: "0",
			desc: "Power held back from what the site can supply before it is shared among the GPUs.",
		},
		{
			key: KeyControllerMinRaise, kind: watts, def: "5", fromFlag: true, min: "1",
			desc: "The smallest raise of a GPU's limit worth making.",
		},
		{
			key: KeyControllerBatteryUntil, kind: inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY,
			desc: "The time of day, on the site's clock and in its time zone, from which the sun alone carries the fleet's full draw, with every GPU at its maximum. " +
				"With a value stored, the site controller spreads the battery's energy above the reserve over the hours until then. " +
				"With none, the battery's whole discharge power counts as available until the reserve.",
		},
		{
			key: KeyControllerHoldLimit, kind: watts, min: "1",
			desc: "One limit held on every GPU, fitted into the range each GPU accepts, whatever the supply is. " +
				"The supply is still read and stored. For comparing a fixed limit with limits that follow the supply. With no value stored, limits follow the supply.",
		},
		{
			key: KeyControllerReadyBy, kind: inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY,
			desc: "The time of day, on the site's clock, by which the batteries should hold the energy for the coming night: two hours before the sun stops carrying the fleet's full draw on a clear day. " +
				"With a value stored, by day the site controller leaves part of the sun for the batteries while they hold less than the night needs. " +
				"It does nothing without " + KeyControllerBatteryUntil + ", and must be at least an hour later on the clock than it.",
		},
		{
			key: KeyControllerNightAllow, kind: percent, def: "0", fromFlag: true, min: "0", max: "50",
			desc: "Extra energy counted for the night, in percent of what the fleet's lowest draw takes, for what is lost between the batteries and the servers. Used with " + KeyControllerReadyBy + ".",
		},
		{
			key: KeyControllerReserveMargin, kind: percent, def: "0", fromFlag: true, min: "0", max: "30",
			desc: "How many points of charge above the reserve the site controller leaves in the batteries when it paces them (" + KeyControllerBatteryUntil + "). " +
				"A battery's charge reading is an estimate, and the plan does not count what the inverter and the battery lose: the margin keeps the plan clear of the reserve.",
		},
		{
			key: KeyControllerIdleRelease, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE, def: _idleReleaseOff, fromFlag: true,
			choices: []string{_idleReleaseOff, _idleReleaseOn},
			desc: "Whether idle GPUs give up their power: \"on\" lowers a GPU that has done no work for " + KeyControllerIdleAfter +
				" to its lowest limit and shares the power it held among the GPUs that are working. \"off\" shares the power by class only. " +
				"An idle GPU draws its idle power whatever its limit is: this saves no energy on that GPU, it hands the held power to working GPUs.",
		},
		{
			key: KeyControllerIdleBelow, kind: percent, def: "5", fromFlag: true, min: "0", max: "100",
			desc: "A GPU whose use is below this, in percent, is idle.",
		},
		{
			key: KeyControllerIdleAfter, kind: duration, def: "5m0s", fromFlag: true, min: "0s", max: "24h0m0s",
			desc: "How long a GPU must stay idle before it gives up its power, on the site controller's own clock. A GPU with no pod gives it up at once. Used with " + KeyControllerIdleRelease + ".",
		},
		{
			key: KeyControllerOutsideNeeded, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE, def: _outsideRequiredOff, fromFlag: true,
			choices: []string{_outsideRequiredOff, _outsideRequiredOn},
			desc: "What the site controller does with no external cap in force: \"off\" follows the site's own supply, as it does with no such cap at all. " +
				"\"on\" sends every GPU to its safe limit until a cap arrives, for a site whose only power figure comes from outside. " +
				"An external cap in force comes on top of the site's own supply either way.",
		},
	}
	defs = append(defs, siteDefs()...)
	slices.SortFunc(defs, func(a, b settingDef) int { return compare(a.key, b.key) })
	return defs
}

// siteDefs returns the settings of the site. A site has no name and no
// sizes until a person gives them: only the other load's peak has a
// default.
func siteDefs() []settingDef {
	watts := inventoryv1.SettingKind_SETTING_KIND_WATTS
	return []settingDef{
		{
			key: KeySiteName, kind: inventoryv1.SettingKind_SETTING_KIND_TEXT, max: "60",
			desc: "The site's name, shown on every page of the console. With none stored the console asks for one after sign-in.",
		},
		{
			key: KeySitePVPeak, kind: watts, min: "0", above: true,
			desc: "The most the solar panels make in full sun, in watts. A replay scales its solar data to it.",
		},
		{
			key: KeySiteRatedAC, kind: watts, min: "0", above: true,
			desc: "The inverter's rating, in watts: the most power the site can deliver at one time.",
		},
		{
			key: KeySiteBatteryCapacity, kind: inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS, min: "0", above: true,
			desc: "How much energy the battery holds when full, in watt-hours.",
		},
		{
			key: KeySiteBatteryReserve, kind: inventoryv1.SettingKind_SETTING_KIND_PERCENT, min: "0", max: "50",
			desc: "The share of the battery kept back and never used, in percent.",
		},
		{
			key: KeySiteBatteryMaxDischarge, kind: watts, min: "0", above: true,
			desc: "The most the battery can give at one time, in watts. A real solar + battery site needs it: the site controller reads the battery through evcc, which does not know it. " +
				"With none stored on such a site every GPU goes to its safe limit. A simulated site does not use it: the simulator's inverter reports its own.",
		},
		{
			key: KeySiteKind, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE,
			choices: []string{SiteKindGrid, SiteKindSolarBattery},
			desc: "The site's power source: \"" + SiteKindSolarBattery + "\" is solar panels and a battery behind an inverter, \"" + SiteKindGrid +
				"\" is a grid connection with a ceiling that compute shares with chargers. With none stored the site is a solar + battery site. " +
				"The console asks for the figures of the kind and starts replays of it. The site controller does not read it: it goes by the device it reads, an inverter or a meter.",
		},
		{
			key: KeySiteConnectionLimit, kind: watts, min: "0", above: true,
			desc: "The ceiling of a grid connection, in watts: the most the GPUs, the servers and everything else on the connection may draw together. " +
				"On a meter's reading the site controller hands out this less what the meter measures. With none stored and a meter read, every GPU goes to its safe limit.",
		},
		{
			key: KeySiteOtherLoadPeak, kind: watts, def: "0", min: "0",
			desc: "The charger peak: the most the chargers on a grid connection draw, in watts. A replay scales a recorded day of charger load to it. 0 means nothing else is on the connection.",
		},
		{
			key: KeySitePlace, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE,
			choices: []string{SitePlaceRack, SitePlaceRoom, SitePlaceShared, SitePlaceSolarBattery, SitePlaceVenue},
			desc: "Where the GPUs are: a data center rack, a room or closet, a temporary venue, a grid connection shared with chargers, or a site with solar panels and a battery. " +
				"The console asks for what a person at such a place knows and words its pages for it. With none stored a solar site is shown as solar + battery and a grid site as an EV charging site. " +
				"On a simulated site nothing else reads it: the site controller goes by the device it reads and by site.connection_limit. " +
				"On a real site the site controller goes by it: a rack, a room and a venue have a fixed limit, which is site.connection_limit.",
		},
		{
			key: KeySiteSource, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE,
			choices: []string{postgres.SourceLive, postgres.SourceSimulation},
			desc: "What the site follows: \"" + postgres.SourceSimulation + "\" replays a recorded day and reads nothing real, \"" + postgres.SourceLive +
				"\" follows the site's power as it is now. With none stored the site is a simulation. " +
				"It is stored when the site is made and cannot be changed. While a real site exists it stays open, no other site is made or opened and no replay starts.",
		},
		{
			key: KeySiteEvccURL, kind: inventoryv1.SettingKind_SETTING_KIND_TEXT, max: "2000", check: checkEvccURL,
			desc: "Where a real solar + battery site's power is read: the address of the site's evcc, such as \"http://evcc.example:7070\". " +
				"The site controller asks it on every tick of the site. With none stored on such a site every read fails and says so, and every GPU of the site goes to its safe limit. " +
				"A simulated site, a rack, a room and a venue do not use it.",
		},
		{
			key: KeySiteTimeZone, kind: inventoryv1.SettingKind_SETTING_KIND_TEXT, max: "64", check: checkTimeZone,
			desc: "The time zone a real site keeps its clock in, as a name of the time zone database such as \"Europe/Berlin\". " +
				"A time of day in the site's settings is a time on that clock. With none stored the site controller's own time zone is used. A simulated site does not use it.",
		},
		{
			key: KeySiteBreakerAmps, kind: inventoryv1.SettingKind_SETTING_KIND_NUMBER, min: "0", above: true,
			desc: "For a room or a venue: the breaker's rating in amps. The console works site.connection_limit out from it, the voltage, the supply and the share.",
		},
		{
			key: KeySiteVoltage, kind: inventoryv1.SettingKind_SETTING_KIND_NUMBER, min: "0", above: true,
			desc: "For a room or a venue: the supply's voltage in volts, between phases for a three-phase supply.",
		},
		{
			key: KeySiteSupply, kind: inventoryv1.SettingKind_SETTING_KIND_CHOICE,
			choices: []string{SiteSupplySinglePhase, SiteSupplyThreePhase},
			desc:    "For a room or a venue: whether the supply is single-phase or three-phase.",
		},
		{
			key: KeySiteBreakerShare, kind: inventoryv1.SettingKind_SETTING_KIND_PERCENT, def: "80", min: "1", max: "100",
			desc: "For a room or a venue: the share of the breaker's rating to use, in percent.",
		},
	}
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// parse checks a value written for the setting and returns it in the form
// it is stored in.
func (d *settingDef) parse(value string) (string, error) {
	switch d.kind {
	case inventoryv1.SettingKind_SETTING_KIND_DURATION:
		v, err := time.ParseDuration(value)
		if err != nil {
			return "", fmt.Errorf("%q is not a duration such as \"2s\" or \"500ms\"", value)
		}
		if lo := mustDuration(d.min); d.min != "" && v < lo {
			return "", fmt.Errorf("%s is below the lowest value, %s", v, lo)
		}
		if hi := mustDuration(d.max); d.max != "" && v > hi {
			return "", fmt.Errorf("%s is above the highest value, %s", v, hi)
		}
		return v.String(), nil
	case inventoryv1.SettingKind_SETTING_KIND_WATTS:
		mw, err := parseWatts(value)
		if err != nil {
			return "", err
		}
		if lo := mustWatts(d.min); d.min != "" && (mw < lo || d.above && mw == lo) {
			return "", d.belowMin(formatWatts(mw)+" W", d.min+" W")
		}
		if hi := mustWatts(d.max); d.max != "" && mw > hi {
			return "", fmt.Errorf("%s W is above the highest value, %s W", formatWatts(mw), d.max)
		}
		return formatWatts(mw), nil
	case inventoryv1.SettingKind_SETTING_KIND_PERCENT:
		v, err := parsePercent(value)
		if err != nil {
			return "", err
		}
		if lo := mustPercent(d.min); d.min != "" && (v < lo || d.above && v == lo) {
			return "", d.belowMin(formatPercent(v), d.min)
		}
		if hi := mustPercent(d.max); d.max != "" && v > hi {
			return "", fmt.Errorf("%s is above the highest value, %s", formatPercent(v), d.max)
		}
		return formatPercent(v), nil
	case inventoryv1.SettingKind_SETTING_KIND_WATT_HOURS:
		v, err := parseWattHours(value)
		if err != nil {
			return "", err
		}
		if lo := mustWattHours(d.min); d.min != "" && (v < lo || d.above && v == lo) {
			return "", d.belowMin(formatPercent(v)+" Wh", d.min+" Wh")
		}
		if hi := mustWattHours(d.max); d.max != "" && v > hi {
			return "", fmt.Errorf("%s Wh is above the highest value, %s Wh", formatPercent(v), d.max)
		}
		return formatPercent(v), nil
	case inventoryv1.SettingKind_SETTING_KIND_NUMBER:
		v, err := strconv.ParseFloat(value, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > _maxWattHours {
			return "", fmt.Errorf("%q is not a number such as \"16\"", value)
		}
		if lo := mustWattHours(d.min); d.min != "" && (v < lo || d.above && v == lo) {
			return "", d.belowMin(formatPercent(v), d.min)
		}
		if hi := mustWattHours(d.max); d.max != "" && v > hi {
			return "", fmt.Errorf("%s is above the highest value, %s", formatPercent(v), d.max)
		}
		return formatPercent(v), nil
	case inventoryv1.SettingKind_SETTING_KIND_TEXT:
		return d.parseText(value)
	case inventoryv1.SettingKind_SETTING_KIND_CHOICE:
		if !slices.Contains(d.choices, value) {
			return "", fmt.Errorf("%q is not one of %q", value, d.choices)
		}
		return value, nil
	case inventoryv1.SettingKind_SETTING_KIND_TIME_OF_DAY:
		t, err := time.Parse(_timeOfDay, value)
		if err != nil {
			return "", fmt.Errorf("%q is not a time of day such as \"07:30\"", value)
		}
		return t.Format(_timeOfDay), nil
	default:
		return "", fmt.Errorf("setting of unknown kind %s", d.kind)
	}
}

// belowMin is the error of a value under the setting's lowest, or at it
// when the value must be above it.
func (d *settingDef) belowMin(value, lowest string) error {
	if d.above {
		return fmt.Errorf("%s is not above %s", value, lowest)
	}
	return fmt.Errorf("%s is below the lowest value, %s", value, lowest)
}

// parseText checks words written for a text setting.
func (d *settingDef) parseText(value string) (string, error) {
	switch {
	case value == "":
		return "", errors.New("the value is empty")
	case strings.TrimSpace(value) != value:
		return "", errors.New("the value starts or ends with a space")
	case strings.IndexFunc(value, unicode.IsControl) >= 0:
		return "", errors.New("the value has a line break or another control character")
	case !utf8.ValidString(value):
		return "", errors.New("the value is not UTF-8 text")
	}
	if most, err := strconv.Atoi(d.max); err == nil && utf8.RuneCountInString(value) > most {
		return "", fmt.Errorf("the value is longer than %d characters", most)
	}
	if d.check != nil {
		if err := d.check(value); err != nil {
			return "", err
		}
	}
	return value, nil
}

// checkEvccURL says whether value can be the address of an evcc: an
// http or https address with a host.
func checkEvccURL(value string) error {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%q is not an address such as \"http://evcc.example:7070\"", value)
	}
	return nil
}

// checkTimeZone says whether value names a time zone of the time zone
// database.
func checkTimeZone(value string) error {
	if value == "Local" {
		return errors.New("\"Local\" is not a time zone of a site: name it, such as \"Europe/Berlin\"")
	}
	if _, err := time.LoadLocation(value); err != nil {
		return fmt.Errorf("%q is not a time zone such as \"Europe/Berlin\" or \"UTC\"", value)
	}
	return nil
}

// _maxWattHours keeps an amount of energy to a size a battery can have.
const _maxWattHours = 1e12

// parseWattHours reads an amount of energy in watt-hours.
func parseWattHours(value string) (float64, error) {
	v, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > _maxWattHours {
		return 0, fmt.Errorf("%q is not an amount of energy in watt-hours such as \"32000\"", value)
	}
	return v, nil
}

func mustWattHours(s string) float64 {
	if s == "" {
		return 0
	}
	v, err := parseWattHours(s)
	if err != nil {
		panic(fmt.Sprintf("inventorymanager: bad energy %q in a setting's definition", s))
	}
	return v
}

// _timeOfDay is how a SETTING_KIND_TIME_OF_DAY value is written: hours and
// minutes on a 24-hour clock, each of two digits.
const _timeOfDay = "15:04"

// minutesOfDay is a time of day, written as _timeOfDay, in minutes since
// midnight.
func minutesOfDay(value string) int {
	t, err := time.Parse(_timeOfDay, value)
	if err != nil {
		panic(fmt.Sprintf("inventorymanager: bad time of day %q", value))
	}
	return t.Hour()*60 + t.Minute()
}

// _maxWatts keeps a power well inside what fits in milliwatts.
const _maxWatts = 1e12

// parseWatts reads a power in watts and returns it in milliwatts.
func parseWatts(value string) (int64, error) {
	w, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(w) || math.IsInf(w, 0) || math.Abs(w) > _maxWatts {
		return 0, fmt.Errorf("%q is not a power in watts such as \"150\"", value)
	}
	return int64(math.Round(w * 1000)), nil
}

func formatWatts(mw int64) string {
	return strconv.FormatFloat(float64(mw)/1000, 'f', -1, 64)
}

// parsePercent reads a percentage, or a number of points of charge.
func parsePercent(value string) (float64, error) {
	v, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("%q is not a number such as \"10\" or \"2.5\"", value)
	}
	return v, nil
}

func formatPercent(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}

func mustPercent(s string) float64 {
	if s == "" {
		return 0
	}
	v, err := parsePercent(s)
	if err != nil {
		panic(fmt.Sprintf("inventorymanager: bad percentage %q in a setting's definition", s))
	}
	return v
}

func mustDuration(s string) time.Duration {
	if s == "" {
		return 0
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		panic(fmt.Sprintf("inventorymanager: bad duration %q in a setting's definition", s))
	}
	return d
}

func mustWatts(s string) int64 {
	if s == "" {
		return 0
	}
	mw, err := parseWatts(s)
	if err != nil {
		panic(fmt.Sprintf("inventorymanager: bad power %q in a setting's definition", s))
	}
	return mw
}

// effective is the settings in force: each stored value, or the default
// where none is stored.
type effective struct {
	reportInterval time.Duration
	staleAfter     time.Duration
	limitsValidFor time.Duration

	agent      *inventoryv1.AgentSettings
	controller *inventoryv1.ControllerSettings
}

// resolve works out the settings in force from the stored ones, and checks
// that they fit together: it returns them with an error if they do not. A
// stored value that no longer parses, for example one stored by a later
// version, is treated as not stored.
func resolve(defs []settingDef, stored map[string]postgres.StoredSetting) (*effective, error) {
	value := func(key string) (v string, isStored bool) {
		for i := range defs {
			if defs[i].key != key {
				continue
			}
			if st, ok := stored[key]; ok {
				if parsed, err := defs[i].parse(st.Value); err == nil {
					return parsed, true
				}
			}
			return defs[i].def, false
		}
		panic("inventorymanager: no setting " + key)
	}
	dur := func(key string) (time.Duration, bool) {
		v, isStored := value(key)
		return mustDuration(v), isStored
	}
	// own is a duration the inventory manager sends only if it is stored:
	// with none stored, the program that uses it keeps its start-up flag.
	own := func(key string) *durationpb.Duration {
		if d, isStored := dur(key); isStored {
			return durationpb.New(d)
		}
		return nil
	}
	ownWatts := func(key string) *int64 {
		if v, isStored := value(key); isStored {
			mw := mustWatts(v)
			return &mw
		}
		return nil
	}

	e := &effective{}
	e.reportInterval, _ = dur(KeyAgentReportInterval)
	e.staleAfter, _ = dur(KeyNodeStaleAfter)
	e.limitsValidFor, _ = dur(KeyLimitsValidFor)
	safe, _ := value(KeySafeLimit)
	safeMW := mustWatts(safe)

	e.agent = &inventoryv1.AgentSettings{
		ReportInterval:        durationpb.New(e.reportInterval),
		RediscoverInterval:    own(KeyAgentRediscoverInterval),
		CallTimeout:           own(KeyAgentCallTimeout),
		BasePowerPollInterval: own(KeyAgentBasePowerPoll),
		SafeLimitMw:           safeMW,
	}
	if mode, isStored := value(KeyAgentLimitMode); isStored {
		e.agent.LimitMode = inventoryv1.LimitMode_LIMIT_MODE_RECOMMEND
		switch mode {
		case _modeAutonomous:
			e.agent.LimitMode = inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS
		case _modeRestore:
			e.agent.LimitMode = inventoryv1.LimitMode_LIMIT_MODE_RESTORE
		}
	}
	e.controller = &inventoryv1.ControllerSettings{
		PollInterval:     own(KeyControllerPollInterval),
		SupplyStaleAfter: own(KeyControllerSupplyStale),
		InverterTimeout:  own(KeyControllerInverterTime),
		RaiseCooldown:    own(KeyControllerRaiseCooldown),
		MarginMw:         ownWatts(KeyControllerMargin),
		MinRaiseMw:       ownWatts(KeyControllerMinRaise),
		SafeLimitMw:      safeMW,
	}
	if until, isStored := value(KeyControllerBatteryUntil); isStored {
		e.controller.BatteryUntil = until
	}
	e.controller.HoldLimitMw = ownWatts(KeyControllerHoldLimit)
	if v, isStored := value(KeyControllerReserveMargin); isStored {
		pct := mustPercent(v)
		e.controller.ReserveMarginPct = &pct
	}
	if v, isStored := value(KeyControllerNightAllow); isStored {
		pct := mustPercent(v)
		e.controller.NightAllowancePct = &pct
	}
	if v, isStored := value(KeyControllerIdleRelease); isStored {
		on := v == _idleReleaseOn
		e.controller.IdleRelease = &on
	}
	if v, isStored := value(KeyControllerIdleBelow); isStored {
		pct := mustPercent(v)
		e.controller.IdleBelowPct = &pct
	}
	e.controller.IdleAfter = own(KeyControllerIdleAfter)
	if v, isStored := value(KeyControllerOutsideNeeded); isStored {
		on := v == _outsideRequiredOn
		e.controller.OutsideBudgetRequired = &on
	}
	e.controller.ConnectionLimitMw = ownWatts(KeySiteConnectionLimit)
	// The place is the controller's on a real site alone: on a simulated
	// one it goes by the device it reads.
	if v, isStored := value(KeySiteSource); isStored {
		e.controller.SiteSource = v
		if place, hasPlace := value(KeySitePlace); hasPlace && v == postgres.SourceLive {
			e.controller.SitePlace = place
		}
		if v == postgres.SourceLive {
			e.controller.SiteEvccUrl, _ = value(KeySiteEvccURL)
			e.controller.SiteTimeZone, _ = value(KeySiteTimeZone)
			// What a person typed about the real site: laid over what
			// evcc gives.
			e.controller.SiteRatedAcMw = ownWatts(KeySiteRatedAC)
			e.controller.SiteBatteryMaxDischargeMw = ownWatts(KeySiteBatteryMaxDischarge)
			if pct, has := value(KeySiteBatteryReserve); has {
				p := mustPercent(pct)
				e.controller.SiteBatteryReservePct = &p
			}
			if wh, has := value(KeySiteBatteryCapacity); has {
				if f, err := strconv.ParseFloat(wh, 64); err == nil {
					e.controller.SiteBatteryCapacityWh = &f
				}
			}
		}
	}
	readyBy, hasReadyBy := value(KeyControllerReadyBy)
	if hasReadyBy {
		e.controller.ReadyBy = readyBy
	}

	// Limits that run out between two reports, or between two ticks of the
	// controller, would drop every GPU to its safe limit again and again.
	poll, _ := dur(KeyControllerPollInterval)
	// The day ends at ready_by and the night at battery_until: a day of
	// less than an hour is a mistake, such as the two times swapped.
	if until := e.controller.GetBatteryUntil(); hasReadyBy && until != "" {
		if minutesOfDay(readyBy)-minutesOfDay(until) < 60 {
			return e, fmt.Errorf("%s (%s) must be at least an hour later on the clock than %s (%s)",
				KeyControllerReadyBy, readyBy, KeyControllerBatteryUntil, until)
		}
	}
	switch {
	case e.staleAfter <= e.reportInterval:
		return e, fmt.Errorf("%s (%s) must be longer than %s (%s)",
			KeyNodeStaleAfter, e.staleAfter, KeyAgentReportInterval, e.reportInterval)
	case e.limitsValidFor <= e.reportInterval:
		return e, fmt.Errorf("%s (%s) must be longer than %s (%s)",
			KeyLimitsValidFor, e.limitsValidFor, KeyAgentReportInterval, e.reportInterval)
	case e.limitsValidFor <= poll:
		return e, fmt.Errorf("%s (%s) must be longer than %s (%s)",
			KeyLimitsValidFor, e.limitsValidFor, KeyControllerPollInterval, poll)
	}
	return e, nil
}

// Check reports whether the durations of cfg fit together as the defaults of
// their settings: nodes must not go stale, nor limits run out, between two
// reports.
func (c Config) Check() error {
	if c.BudgetToken != "" && c.BudgetToken == c.AgentToken {
		return errors.New("the budget token is the agents' token: a GPU server must not be able to set the site's budget, so the two must differ")
	}
	_, err := resolve(settingDefs(c.withDefaults()), nil)
	return err
}

// settingsCache holds the settings in force of the simulated side and of
// each real site, each read from the database at most once every
// _settingsMaxAge.
type settingsCache struct {
	mu    sync.Mutex
	sites map[int64]*cachedSettings
}

type cachedSettings struct {
	current  *effective
	loadedAt time.Time
}

// settings returns the settings in force for the site of ctx. It fails
// with NOT_FOUND for a site that is not a real site.
func (s *Server) settings(ctx context.Context) (*effective, error) {
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()

	site := postgres.SiteOf(ctx)
	c := s.cache.sites[site]
	if c != nil && time.Since(c.loadedAt) < _settingsMaxAge {
		return c.current, nil
	}
	stored, err := s.store.Settings(ctx)
	if errors.Is(err, postgres.ErrNoSite) {
		delete(s.cache.sites, site)
		return nil, status.Errorf(codes.NotFound, "site %d is not a real site", site)
	}
	if err != nil {
		if c != nil {
			// Old settings are better than none: agents keep their limits.
			return c.current, nil
		}
		return nil, toStatus(ctx, err)
	}
	s.setCurrent(site, stored)
	return s.cache.sites[site].current, nil
}

// setCurrent puts a site's settings in force in the cache. The caller
// holds the cache's lock.
func (s *Server) setCurrent(site int64, stored map[string]postgres.StoredSetting) {
	e, err := resolve(s.defs, stored)
	if err != nil {
		// Stored values that do not fit together cannot come from
		// UpdateSettings, only from a change of the flags they are checked
		// against. The flags alone were checked at start (Config.Check).
		e, _ = resolve(s.defs, nil)
	}
	if s.cache.sites == nil {
		s.cache.sites = make(map[int64]*cachedSettings)
	}
	s.cache.sites[site] = &cachedSettings{current: e, loadedAt: time.Now()}
}

// forSite returns ctx for a call that names a site: zero is the simulated
// side, anything else must be the id of a real site, or the call fails
// with NOT_FOUND.
func (s *Server) forSite(ctx context.Context, site int64) (context.Context, error) {
	if site == postgres.SimulatedSide {
		return postgres.WithSite(ctx, site), nil
	}
	if site < 0 {
		return nil, invalid("site_id: %d is below zero", site)
	}
	ctx = postgres.WithSite(ctx, site)
	if _, err := s.settings(ctx); err != nil {
		return nil, err
	}
	return ctx, nil
}

// ListSettings implements SettingsService.
func (s *Server) ListSettings(ctx context.Context, req *inventoryv1.ListSettingsRequest) (*inventoryv1.ListSettingsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	stored, err := s.store.Settings(ctx)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	running, err := s.store.RunningSettings(ctx)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ListSettingsResponse{Settings: s.describe(stored, running)}, nil
}

// _controllerPrefix starts the key of every setting the site controller
// uses.
const _controllerPrefix = "controller."

// _maxRunningValue is the most bytes of a reported running value.
const _maxRunningValue = 64

// ReportRunningSettings implements ControlService.
func (s *Server) ReportRunningSettings(ctx context.Context, req *inventoryv1.ReportRunningSettingsRequest) (*inventoryv1.ReportRunningSettingsResponse, error) {
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}
	values := make(map[string]string)
	seen := make(map[string]struct{}, len(req.GetSettings()))
	for _, rs := range req.GetSettings() {
		key := rs.GetKey()
		if _, dup := seen[key]; dup {
			return nil, invalid("setting %s: reported twice", key)
		}
		seen[key] = struct{}{}

		i := slices.IndexFunc(s.defs, func(d settingDef) bool { return d.key == key })
		if i < 0 || !strings.HasPrefix(key, _controllerPrefix) {
			// A setting of a later version, or not the controller's.
			continue
		}
		value := strings.TrimSpace(rs.GetValue())
		if value == "" {
			continue
		}
		// A value from the controller's config file can be one the
		// settings would not accept, such as a poll interval under the
		// lowest. It is what the controller runs with, so it is kept as
		// written.
		if parsed, err := s.defs[i].parse(value); err == nil {
			value = parsed
		} else if len(value) > _maxRunningValue || strings.ContainsFunc(value, unicode.IsControl) {
			return nil, invalid("setting %s: the running value is not one line of at most %d bytes", key, _maxRunningValue)
		}
		values[key] = value
	}
	if err := s.store.ReplaceRunningSettings(ctx, s.cfg.Now(), _controllerPrefix, values); err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.ReportRunningSettingsResponse{}, nil
}

// UpdateSettings implements SettingsService.
func (s *Server) UpdateSettings(ctx context.Context, req *inventoryv1.UpdateSettingsRequest) (*inventoryv1.UpdateSettingsResponse, error) {
	if len(req.GetChanges()) == 0 {
		return nil, invalid("changes: at least one is required")
	}
	ctx, err := s.forSite(ctx, req.GetSiteId())
	if err != nil {
		return nil, err
	}

	set := make(map[string]string)
	var remove []string
	seen := make(map[string]struct{}, len(req.GetChanges()))
	for _, c := range req.GetChanges() {
		key := c.GetKey()
		if _, dup := seen[key]; dup {
			return nil, invalid("setting %s: changed twice", key)
		}
		seen[key] = struct{}{}

		i := slices.IndexFunc(s.defs, func(d settingDef) bool { return d.key == key })
		if i < 0 {
			return nil, invalid("setting %q: no such setting", key)
		}
		if key == KeySiteSource {
			return nil, invalid("setting %s: it is set when the site is made and cannot be changed", key)
		}
		if c.GetValue() == "" {
			remove = append(remove, key)
			continue
		}
		value, err := s.defs[i].parse(c.GetValue())
		if err != nil {
			return nil, invalid("setting %s: %v", key, err)
		}
		set[key] = value
	}

	// The lock is held across the write so that no call caches the old
	// settings after the new ones are stored.
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()

	var misfit error
	stored, err := s.store.UpdateSettings(ctx, s.cfg.Now(), set, remove, func(after map[string]postgres.StoredSetting) error {
		_, misfit = resolve(s.defs, after)
		return misfit
	})
	if misfit != nil {
		return nil, invalid("%v", misfit)
	}
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	s.setCurrent(postgres.SiteOf(ctx), stored)
	// The running values are not part of the change: without them the
	// answer is still every setting as stored.
	running, err := s.store.RunningSettings(ctx)
	if err != nil {
		return nil, toStatus(ctx, err)
	}
	return &inventoryv1.UpdateSettingsResponse{Settings: s.describe(stored, running)}, nil
}

// describe returns every setting with its stored value and the value the
// program that uses it is running with, for a person.
func (s *Server) describe(stored map[string]postgres.StoredSetting, running map[string]postgres.RunningSetting) []*inventoryv1.Setting {
	out := make([]*inventoryv1.Setting, len(s.defs))
	for i, d := range s.defs {
		out[i] = &inventoryv1.Setting{
			Key:             d.key,
			Kind:            d.kind,
			Description:     d.desc,
			DefaultValue:    d.def,
			DefaultFromFlag: d.fromFlag,
			MinValue:        d.min,
			MaxValue:        d.max,
			MinExclusive:    d.above,
			Choices:         d.choices,
		}
		if st, ok := stored[d.key]; ok {
			out[i].Value = st.Value
			out[i].UpdatedAt = timestamppb.New(st.UpdatedAt)
		}
		switch r, reported := running[d.key]; {
		case reported:
			out[i].RunningValue = r.Value
			out[i].RunningReportedAt = timestamppb.New(r.ReportedAt)
		case !d.fromFlag && d.def != "":
			// Applied by this inventory manager: the stored value if it
			// reads, as resolve has it, or the default.
			out[i].RunningValue = d.def
			if parsed, err := d.parse(out[i].Value); out[i].Value != "" && err == nil {
				out[i].RunningValue = parsed
			}
			out[i].DefaultFromConfig = d.builtin != "" && d.def != d.builtin
		}
	}
	return out
}
