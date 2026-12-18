package console

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The settings of the site: its name and the sizes of its power source.
// The sizes are stored in watts, watt-hours and percent; the pages show
// kW, kWh and percent.
const (
	_keySiteName    = "site.name"
	_keySitePVPeak  = "site.pv_peak"
	_keySiteRatedAC = "site.rated_ac"
	_keySiteBattery = "site.battery_capacity"
	_keySiteReserve = "site.battery_reserve"
	// What powers the site, and for a site on a grid connection the most
	// the connection may carry, in watts.
	_keySiteKind  = "site.kind"
	_keySiteLimit = "site.connection_limit"
	_keySitePeak  = "site.other_load_peak"
)

// The values of site.kind. A site with none stored is solar and battery.
const (
	_kindSolar = "solar_battery"
	_kindGrid  = "grid"
)

// _siteNameMax is the most characters of a site's name, as the inventory
// manager takes it.
const _siteNameMax = 60

// _reserveMaxPct is the highest battery reserve the pages take.
const _reserveMaxPct = 50

// siteSettings is what is stored of the site. A size of zero is not
// stored.
type siteSettings struct {
	Name                                    string
	PVPeakW, RatedACW, BatteryWh, Reserve   float64
	hasPV, hasRated, hasBattery, hasReserve bool
	// Kind is _kindSolar or _kindGrid. ConnectionLimitW is the limit of a
	// grid connection, zero when none is stored, and OtherLoadPeakW the
	// peak of everything else on it.
	Kind                             string
	ConnectionLimitW, OtherLoadPeakW float64
	// Place is where the GPUs are: the place stored, or with none the
	// place that matches the kind. Amps, Volts, SharePct and Supply are
	// what a room's or a venue's limit was worked out from; zero and
	// empty when not stored.
	Place                 place
	Amps, Volts, SharePct float64
	Supply                string
}

// Grid reports whether the site is on a grid connection.
func (st siteSettings) Grid() bool { return st.Kind == _kindGrid }

// siteOf reads the site's settings from every setting by its key.
func siteOf(settings map[string]*inventoryv1.Setting) siteSettings {
	st := siteSettings{Name: settings[_keySiteName].GetValue()}
	number := func(key string) (float64, bool) {
		v, err := strconv.ParseFloat(settings[key].GetValue(), 64)
		return v, err == nil
	}
	st.PVPeakW, st.hasPV = number(_keySitePVPeak)
	st.RatedACW, st.hasRated = number(_keySiteRatedAC)
	st.BatteryWh, st.hasBattery = number(_keySiteBattery)
	st.Reserve, st.hasReserve = number(_keySiteReserve)
	st.Kind = _kindSolar
	if settings[_keySiteKind].GetValue() == _kindGrid {
		st.Kind = _kindGrid
	}
	if w, ok := number(_keySiteLimit); ok && w > 0 {
		st.ConnectionLimitW = w
	}
	if w, ok := number(_keySitePeak); ok && w > 0 {
		st.OtherLoadPeakW = w
	}
	st.Place = placeOf(settings[_keySitePlace].GetValue(), st.Kind)
	st.Amps, _ = number(_keySiteAmps)
	st.Volts, _ = number(_keySiteVolts)
	st.SharePct, _ = number(_keySiteShare)
	st.Supply = settings[_keySiteSupply].GetValue()
	return st
}

// over puts the stored sizes in place of the simulator's own: what a
// replay and the calculated comparisons use.
func (st siteSettings) over(site simSite) simSite {
	if st.hasPV {
		site.PVPeakW = st.PVPeakW
	}
	if st.hasRated {
		site.RatedACW = st.RatedACW
	}
	if st.hasBattery {
		site.Battery.CapacityWh = st.BatteryWh
	}
	if st.hasReserve {
		site.Battery.ReservePct = st.Reserve
	}
	return site
}

// siteSizes returns the site a replay plays on: the simulator's site with
// the stored sizes in place of its own. The other values, such as the
// battery's charge and discharge power, stay as the simulator has them.
func (s *Server) siteSizes(ctx context.Context) (simSite, error) {
	site, err := s.sim.site(ctx)
	if err != nil {
		return simSite{}, err
	}
	settings, err := s.settings(ctx)
	if err != nil {
		return simSite{}, fmt.Errorf("list settings: %w", err)
	}
	return siteOf(settings).over(site), nil
}

// siteName is the name the pages show for the site.
func siteName(settings map[string]*inventoryv1.Setting) string {
	if name := settings[_keySiteName].GetValue(); name != "" {
		return name
	}
	return DefaultSiteName
}

// steps is how far the first visit has got.
type steps struct {
	// Named: the site has a name. Reporting: a server reports. Started:
	// a run has started. Finished: a run has reached its end, after which
	// the step bar is gone for good.
	Named, Reporting, Started, Finished bool
	// Running: a run is going now.
	Running bool
}

// steps reads how far the first visit has got.
func (s *Server) steps(ctx context.Context, settings map[string]*inventoryv1.Setting, f fleet) (steps, error) {
	st := steps{Named: settings[_keySiteName].GetValue() != "", Reporting: f.Reporting > 0}
	ask := func(outcomes ...inventoryv1.RunOutcome) (bool, error) {
		ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
		defer cancel()
		resp, err := s.inv.ListRuns(ctx, &inventoryv1.ListRunsRequest{Outcomes: outcomes, PageSize: 1})
		if err != nil {
			return false, fmt.Errorf("list runs: %w", err)
		}
		return len(resp.GetRuns()) > 0, nil
	}
	var err error
	if st.Finished, err = ask(inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED); err != nil {
		return st, err
	}
	if st.Started, err = ask(); err != nil {
		return st, err
	}
	if st.Running, err = ask(inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING); err != nil {
		return st, err
	}
	return st, nil
}

// next is the page sign-in opens: the step the first visit has reached,
// or Overview once a run has finished.
func (st steps) next() string {
	switch {
	case !st.Named:
		return "/create-site"
	case st.Finished:
		return "/"
	case !st.Reporting:
		return "/gpus/add"
	case st.Running:
		return "/replay/run"
	default:
		return "/replay"
	}
}

// stepBar is the bar of the four first steps at the top of their pages.
type stepBar struct {
	Steps []barStep
}

// barStep is one step of the bar.
type barStep struct {
	Number        int
	Name          string
	Done, Current bool
	// Last is true for the last step, which has no line after it.
	Last bool
}

// The steps of the bar, by number.
const (
	_stepCreateSite = 1 + iota
	_stepAddServers
	_stepChooseData
	_stepRun
)

// bar returns the step bar with step current as the page's own, or nil
// once a run has finished.
func (st steps) bar(current int) *stepBar {
	if st.Finished {
		return nil
	}
	done := []bool{st.Named, st.Reporting, st.Started, st.Finished}
	names := []string{"Create site", "Add servers", "Choose data", "Run"}
	b := &stepBar{}
	for i, name := range names {
		n := i + 1
		b.Steps = append(b.Steps, barStep{
			Number: n, Name: name, Current: n == current, Done: done[i] && n != current, Last: n == len(names),
		})
	}
	return b
}

// stepBarOf reads how far the first visit has got and returns the bar
// for a page of step current. Nil once a run has finished, or when the
// inventory manager does not answer: a page without the bar still works.
func (s *Server) stepBarOf(ctx context.Context, settings map[string]*inventoryv1.Setting, f fleet, current int) *stepBar {
	st, err := s.steps(ctx, settings, f)
	if err != nil {
		s.cfg.Logger.Printf("console: the first steps: %v", err)
		return nil
	}
	return st.bar(current)
}

// siteForm is the form of the site's name and sizes, on "Create your
// site" and on Settings. The values are as the person typed them or as
// stored, in kW, kWh and percent.
type siteForm struct {
	Name, PV, Inverter, Battery, Reserve string
	// Place is the answer to "Where are your GPUs?": a value of
	// site.place. Limit is the connection limit of a shared connection
	// and Rack the power for a rack, both in kW.
	Place, Limit, Rack string
	// Peak is the other load at its peak on a shared connection, in kW.
	// Empty for none: nothing else is then counted on the connection.
	Peak string
	// Amps, Volts, Supply and Share are what a room or a venue is asked
	// for: the breaker's amps, the voltage, _supplySingle or
	// _supplyThree, and the share of the breaker to use in percent.
	Amps, Volts, Supply, Share string
	// Errors holds a line for each field that is not right, by the
	// field's id: site-name, pv, inv, batt, reserve, limit, peak, rack,
	// amps, volts and share.
	Errors map[string]string
	// Problem is a line for the whole form, such as an inventory manager
	// that did not answer.
	Problem string
	// Saved says that Settings has just stored the values.
	Saved bool
	// NoHelp is set on Settings, whose fields have no hint under them.
	NoHelp bool
}

// siteInput is one field of the form as its template draws it.
type siteInput struct {
	// ID is the input's id, Name its form name, Value what it holds and
	// Error the line under it, empty when it is right. Help is the id of
	// the hint under it; empty when it has none.
	ID, Name, Value, Error, Help string
	// Decimal asks a phone for its number keys.
	Decimal bool
}

// Places are the five places the form offers.
func (f *siteForm) Places() []place { return _places }

// Breaker reports whether the place chosen is asked for a breaker.
func (f *siteForm) Breaker() bool {
	p, _ := placeNamed(f.Place)
	return p.Breaker()
}

// ThreePhase reports whether the supply chosen is three-phase.
func (f *siteForm) ThreePhase() bool { return f.Supply == _supplyThree }

// breaker reads the four inputs of a breaker. ok is false when one of
// them is not a number in its range.
func (f *siteForm) breaker() (amps, volts, share float64, ok bool) {
	amps, errA := strconv.ParseFloat(f.Amps, 64)
	volts, errV := strconv.ParseFloat(f.Volts, 64)
	share, errS := strconv.ParseFloat(f.Share, 64)
	ok = errA == nil && errV == nil && errS == nil && amps > 0 && amps <= 1e6 && volts > 0 && volts <= 1e6 && share >= 1 && share <= 100
	return amps, volts, share, ok
}

// Sum is the line under a breaker's fields: the sum that gives the
// limit, such as "16 A × 230 V × 80% = 2.9 kW for your GPUs and
// servers". Empty until the fields hold numbers that can be summed.
func (f *siteForm) Sum() string {
	amps, volts, share, ok := f.breaker()
	if !ok {
		return ""
	}
	return breakerSum(amps, volts, share, f.Supply)
}

// Input returns the field id: site-name, pv, inv, batt, reserve, limit,
// rack, amps, volts or share.
func (f *siteForm) Input(id string) siteInput {
	in := siteInput{ID: id, Error: f.Errors[id], Help: id + "-help", Decimal: id != "site-name"}
	switch id {
	case "site-name":
		in.Name, in.Value = "name", f.Name
	case "pv":
		in.Name, in.Value = "pv", f.PV
	case "inv":
		in.Name, in.Value = "inverter", f.Inverter
	case "batt":
		in.Name, in.Value = "battery", f.Battery
	case "reserve":
		in.Name, in.Value = "reserve", f.Reserve
	case "limit":
		in.Name, in.Value = "limit", f.Limit
	case "peak":
		in.Name, in.Value = "peak_kw", f.Peak
	case "rack":
		in.Name, in.Value = "rack_kw", f.Rack
	case "amps":
		in.Name, in.Value, in.Help = "amps", f.Amps, ""
	case "volts":
		in.Name, in.Value = "volts", f.Volts
	case "share":
		in.Name, in.Value = "share", f.Share
	}
	// A solar site's four sizes and the name have no hint on Settings.
	switch id {
	case "site-name", "pv", "inv", "batt", "reserve":
		if f.NoHelp {
			in.Help = ""
		}
	}
	return in
}

// newSiteForm fills the form from the stored values, and from the
// simulator's site where a size is not stored. site is the zero value
// when the simulator did not answer.
func newSiteForm(st siteSettings, site simSite) *siteForm {
	known := site.Battery.CapacityWh > 0
	site = st.over(site)
	f := &siteForm{Name: st.Name, Place: st.Place.Value, Supply: st.Supply, Share: number(_defaultSharePct)}
	if f.Place == "" {
		f.Place = _placeSolar
	}
	if f.Supply != _supplyThree {
		f.Supply = _supplySingle
	}
	// The limit stored fills both fields that are a limit in kW, so a
	// rack changed to a shared connection opens with its number.
	if st.ConnectionLimitW > 0 {
		f.Limit = number(st.ConnectionLimitW / 1000)
		f.Rack = f.Limit
	}
	if st.OtherLoadPeakW > 0 {
		f.Peak = number(st.OtherLoadPeakW / 1000)
	}
	if st.Amps > 0 {
		f.Amps = number(st.Amps)
	}
	if st.Volts > 0 {
		f.Volts = number(st.Volts)
	}
	if st.SharePct > 0 {
		f.Share = number(st.SharePct)
	}
	if site.PVPeakW > 0 {
		f.PV = number(site.PVPeakW / 1000)
	}
	if site.RatedACW > 0 {
		f.Inverter = number(site.RatedACW / 1000)
	}
	if site.Battery.CapacityWh > 0 {
		f.Battery = number(site.Battery.CapacityWh / 1000)
	}
	if st.hasReserve || known {
		f.Reserve = number(site.Battery.ReservePct)
	}
	return f
}

// number writes a value with at most three decimals and no zeros at the
// end, such as "10", "2.5" or "0.125".
func number(v float64) string {
	return strconv.FormatFloat(math.Round(v*1000)/1000, 'f', -1, 64)
}

// siteFormOf reads the form a person sent.
func siteFormOf(r *http.Request) *siteForm {
	// A form with no place, as one sent before places were asked for,
	// names the kind: a grid connection is then a shared one.
	p, ok := placeNamed(r.PostFormValue("place"))
	if !ok {
		p = placeOf("", r.PostFormValue("kind"))
	}
	supply := _supplySingle
	if r.PostFormValue("supply") == _supplyThree {
		supply = _supplyThree
	}
	return &siteForm{
		Place:    p.Value,
		Rack:     strings.TrimSpace(r.PostFormValue("rack_kw")),
		Amps:     strings.TrimSpace(r.PostFormValue("amps")),
		Volts:    strings.TrimSpace(r.PostFormValue("volts")),
		Supply:   supply,
		Share:    strings.TrimSpace(r.PostFormValue("share")),
		Limit:    strings.TrimSpace(r.PostFormValue("limit")),
		Peak:     strings.TrimSpace(r.PostFormValue("peak_kw")),
		Name:     strings.TrimSpace(r.PostFormValue("name")),
		PV:       strings.TrimSpace(r.PostFormValue("pv")),
		Inverter: strings.TrimSpace(r.PostFormValue("inverter")),
		Battery:  strings.TrimSpace(r.PostFormValue("battery")),
		Reserve:  strings.TrimSpace(r.PostFormValue("reserve")),
	}
}

// changes checks the form and returns the settings to store, or nil with
// a line under each field that is not right.
func (f *siteForm) changes() []*inventoryv1.SettingChange {
	f.Errors = map[string]string{}
	switch {
	case f.Name == "":
		f.Errors["site-name"] = "Give the site a name."
	case utf8.RuneCountInString(f.Name) > _siteNameMax:
		f.Errors["site-name"] = fmt.Sprintf("Keep the name to %d characters.", _siteNameMax)
	case strings.IndexFunc(f.Name, unicode.IsControl) >= 0:
		f.Errors["site-name"] = "Write the name on one line."
	}
	above := func(id, raw, unit string) float64 {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v <= 0 || v > 1e9 {
			f.Errors[id] = "Enter a number of " + unit + " above 0."
			return 0
		}
		return v
	}
	// The place is stored with its kind. What another place asked for
	// stays stored: the site may go back to it.
	p, _ := placeNamed(f.Place)
	site := []*inventoryv1.SettingChange{
		{Key: _keySiteName, Value: f.Name},
		{Key: _keySitePlace, Value: p.Value},
		{Key: _keySiteKind, Value: p.Kind},
	}
	switch {
	case p.Breaker():
		// The person gives what they know, and the limit is the sum.
		amps := above("amps", f.Amps, "amps")
		volts := above("volts", f.Volts, "volts")
		share, err := strconv.ParseFloat(f.Share, 64)
		if err != nil || math.IsNaN(share) || share < 1 || share > 100 {
			f.Errors["share"] = "Enter a percentage from 1 to 100."
		}
		if len(f.Errors) > 0 {
			return nil
		}
		limit := math.Round(breakerLimitW(amps, volts, share, f.Supply))
		if limit < 1 {
			f.Errors["amps"] = "These numbers leave less than 1 W for your GPUs and servers."
			return nil
		}
		return append(site,
			&inventoryv1.SettingChange{Key: _keySiteAmps, Value: number(amps)},
			&inventoryv1.SettingChange{Key: _keySiteVolts, Value: number(volts)},
			&inventoryv1.SettingChange{Key: _keySiteSupply, Value: f.Supply},
			&inventoryv1.SettingChange{Key: _keySiteShare, Value: number(share)},
			&inventoryv1.SettingChange{Key: _keySiteLimit, Value: number(limit)},
		)
	case p.Kind == _kindGrid:
		// One number: the power for a rack, or the limit of a shared
		// connection.
		id, raw := "limit", f.Limit
		if p.Value == _placeRack {
			id, raw = "rack", f.Rack
		}
		limit := above(id, raw, "kW")
		// Only a shared connection has another load. Left empty, none is
		// stored: a recorded day then has nothing to be scaled to.
		peak := &inventoryv1.SettingChange{Key: _keySitePeak}
		if p.Shared() && f.Peak != "" {
			peak.Value = number(above("peak", f.Peak, "kW") * 1000)
		}
		if len(f.Errors) > 0 {
			return nil
		}
		site = append(site, &inventoryv1.SettingChange{Key: _keySiteLimit, Value: number(limit * 1000)})
		if p.Shared() {
			site = append(site, peak)
		}
		return site
	}
	pv := above("pv", f.PV, "kW")
	inv := above("inv", f.Inverter, "kW")
	batt := above("batt", f.Battery, "kWh")
	reserve, err := strconv.ParseFloat(f.Reserve, 64)
	if err != nil || math.IsNaN(reserve) || reserve < 0 || reserve > _reserveMaxPct {
		f.Errors["reserve"] = fmt.Sprintf("Enter a percentage from 0 to %d.", _reserveMaxPct)
	}
	if len(f.Errors) > 0 {
		return nil
	}
	return append(site,
		&inventoryv1.SettingChange{Key: _keySitePVPeak, Value: number(pv * 1000)},
		&inventoryv1.SettingChange{Key: _keySiteRatedAC, Value: number(inv * 1000)},
		&inventoryv1.SettingChange{Key: _keySiteBattery, Value: number(batt * 1000)},
		&inventoryv1.SettingChange{Key: _keySiteReserve, Value: number(reserve)},
	)
}

// createSitePage is what the "Create your site" template shows. It has no
// sidebar.
type createSitePage struct {
	DocsURL string
	Token   string
	Steps   *stepBar
	Form    *siteForm
}

func (s *Server) handleCreateSite(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	settings, err := s.settings(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
		s.renderCreateSite(w, r, sess, http.StatusBadGateway, nil, &siteForm{
			Problem: "The inventory manager did not answer. Reload the page to try again.",
		})
		return
	}
	st := siteOf(settings)
	if st.Name != "" {
		// Created already: the values are on Settings.
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	site, err := s.sim.site(ctx)
	form := newSiteForm(st, site)
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
		form.Problem = "The simulator did not answer, so the sizes are not filled in."
	}
	s.renderCreateSite(w, r, sess, http.StatusOK, settings, form)
}

func (s *Server) handleCreateSitePost(w http.ResponseWriter, r *http.Request, sess session) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	form := siteFormOf(r)
	changes := form.changes()
	if changes == nil {
		s.renderCreateSite(w, r, sess, http.StatusBadRequest, nil, form)
		return
	}
	if err := s.storeSettings(r.Context(), changes); err != nil {
		s.cfg.Logger.Printf("console: store the site: %v", err)
		form.Problem = "The site could not be saved: the inventory manager did not take it. Try again."
		s.renderCreateSite(w, r, sess, http.StatusBadGateway, nil, form)
		return
	}
	// The site's token is made with the site. Should the inventory
	// manager not answer now, "Add your GPU servers" makes it.
	if _, err := s.siteToken(r.Context()); err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	http.Redirect(w, r, "/gpus/add", http.StatusSeeOther)
}

// renderCreateSite shows "Create your site". settings is nil when the
// caller has not read them.
func (s *Server) renderCreateSite(w http.ResponseWriter, r *http.Request, sess session, status int, settings map[string]*inventoryv1.Setting, form *siteForm) {
	view := createSitePage{DocsURL: s.cfg.DocsURL, Token: s.auth.token(sess), Form: form}
	if settings == nil {
		settings, _ = s.settings(r.Context())
	}
	if settings != nil {
		f, err := s.fleet(r.Context())
		if err != nil {
			s.cfg.Logger.Printf("console: list nodes: %v", err)
		}
		view.Steps = s.stepBarOf(r.Context(), settings, f, _stepCreateSite)
	}
	s.render(w, status, s.createSite, "create-site", view)
}

// serversView is the part of "Add your GPU servers" that reloads: the
// servers found and whether the next step can start.
type serversView struct {
	Rows []serverRow
	// Ready is the line beside "Continue to data", such as "8 GPUs on 2
	// servers"; empty while no server reports. ReadyVerb is "is" or
	// "are", to go with it.
	Ready, ReadyVerb string
	// Error says that the inventory manager did not answer.
	Error string
}

// serverRow is one server of the table.
type serverRow struct {
	Name      string
	GPUs      string
	Range     string
	Reporting bool
}

// newServersView builds the table from the fleet.
func newServersView(f fleet) serversView {
	var v serversView
	var gpus, servers int
	for _, sv := range f.Servers {
		row := serverRow{Name: sv.Name, Reporting: sv.Reporting}
		models := map[string]int{}
		var lo, hi int64
		for i, g := range sv.GPUs {
			models[g.Model]++
			if i == 0 || g.MinMW < lo {
				lo = g.MinMW
			}
			hi = max(hi, g.MaxMW)
		}
		var names []string
		for model := range models {
			names = append(names, model)
		}
		sort.Strings(names)
		var parts []string
		for _, model := range names {
			parts = append(parts, fmt.Sprintf("%d × %s", models[model], model))
		}
		row.GPUs = strings.Join(parts, ", ")
		if len(sv.GPUs) == 0 {
			row.GPUs = "No GPUs"
		} else {
			row.Range = fmt.Sprintf("%d to %d W", (lo+500)/1000, (hi+500)/1000)
		}
		if sv.Reporting {
			servers++
			gpus += len(sv.GPUs)
		}
		v.Rows = append(v.Rows, row)
	}
	if servers > 0 {
		v.Ready = plural(gpus, "GPU", "GPUs") + " on " + plural(servers, "server", "servers")
		v.ReadyVerb = "are"
		if gpus == 1 {
			v.ReadyVerb = "is"
		}
	}
	return v
}

func (s *Server) handleAddServers(w http.ResponseWriter, r *http.Request, sess session) {
	ctx := r.Context()
	f, err := s.fleet(ctx)
	view := newServersView(f)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		view.Error = "The inventory manager did not answer. Trying again."
	}
	p := s.newPage(r, sess, "gpus", "Add servers", &f)
	p.Parent, p.ParentURL = "GPUs", "/gpus"
	p.Servers = &view
	s.withInstall(ctx, &p)
	s.withSteps(ctx, &p, f, _stepAddServers)
	s.render(w, http.StatusOK, s.pages["add-servers"], "layout", p)
}

func (s *Server) handleAddServersLive(w http.ResponseWriter, r *http.Request, _ session) {
	f, err := s.fleet(r.Context())
	view := newServersView(f)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		view.Error = "The inventory manager did not answer. Trying again."
	}
	s.render(w, http.StatusOK, s.pages["add-servers"], "live", page{Servers: &view})
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, sess session) {
	f, fleetErr := s.fleet(r.Context())
	if fleetErr != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", fleetErr)
	}
	p := s.newPage(r, sess, "settings", "Settings", &f)
	settings, err := s.settings(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
		p.Site = &siteForm{NoHelp: true, Problem: "The inventory manager did not answer, so the settings cannot be shown. Reload the page to try again."}
		s.render(w, http.StatusBadGateway, s.pages["settings"], "layout", p)
		return
	}
	// A size not stored yet is shown as the simulator has it.
	site, err := s.sim.site(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	p.Site = newSiteForm(siteOf(settings), site)
	p.Site.NoHelp = true
	p.Site.Saved = r.URL.Query().Get("saved") == "1"
	p.All = s.allSettings(settings, f, fleetErr)
	s.withInstall(r.Context(), &p)
	s.render(w, http.StatusOK, s.pages["settings"], "layout", p)
}

func (s *Server) handleSettingsPost(w http.ResponseWriter, r *http.Request, sess session) {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<16)
	form := siteFormOf(r)
	changes := form.changes()
	status := http.StatusBadRequest
	if changes != nil {
		err := s.storeSettings(r.Context(), changes)
		if err == nil {
			http.Redirect(w, r, "/settings?saved=1", http.StatusSeeOther)
			return
		}
		s.cfg.Logger.Printf("console: store the settings: %v", err)
		form.Problem = "The changes could not be saved: the inventory manager did not take them. Try again."
		status = http.StatusBadGateway
	}
	f, fleetErr := s.fleet(r.Context())
	if fleetErr != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", fleetErr)
	}
	p := s.newPage(r, sess, "settings", "Settings", &f)
	form.NoHelp = true
	p.Site = form
	// newPage read the settings again: nil if it could not.
	if p.settings != nil {
		p.All = s.allSettings(p.settings, f, fleetErr)
	}
	s.withInstall(r.Context(), &p)
	s.render(w, status, s.pages["settings"], "layout", p)
}

// allSettings builds the read-only part of Settings from the settings and
// the fleet as they were just read. fleetErr is why the fleet could not be
// read, nil if it was.
func (s *Server) allSettings(settings map[string]*inventoryv1.Setting, f fleet, fleetErr error) *allSettings {
	all := newAllSettings(settings, s.live() != nil)
	switch {
	case fleetErr != nil:
		all.ModelsProblem = "The inventory manager did not answer, so the GPUs cannot be listed. Reload the page to try again."
	case f.GPUs == 0:
		all.ModelsProblem = "No GPU server has reported yet."
	default:
		all.Models = newModelLimits(f, siteSafeLimitMW(settings))
	}
	return &all
}
