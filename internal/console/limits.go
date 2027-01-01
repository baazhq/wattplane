// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// Setting limits on real GPUs. The agents start in recommend mode and set
// nothing. The Set limits page is the one way in the console to change
// that, and Stop setting limits the way back.

// _keyLimitMode is the stored setting every agent takes its mode from,
// and the three values are its words.
const (
	_keyLimitMode    = "agent.limit_mode"
	_limitRecommend  = "recommend"
	_limitAutonomous = "autonomous"
	_limitRestore    = "restore"
)

// limitState is what the agents do with the limits WattPlane wants.
type limitState int

const (
	// _limitsRecommended: nothing is set.
	_limitsRecommended limitState = iota
	// _limitsSet: the agents set the limit wanted on every GPU.
	_limitsSet
	// _limitsRestoring: the agents put every GPU back to its default.
	_limitsRestoring
)

// limitStateOf is the state the installation is in: what the stored
// setting says, which is what the pages' buttons store, or with none
// stored what the servers that can set limits report.
func limitStateOf(f fleet, settings map[string]*inventoryv1.Setting) limitState {
	switch settings[_keyLimitMode].GetValue() {
	case _limitAutonomous:
		return _limitsSet
	case _limitRestore:
		return _limitsRestoring
	case _limitRecommend:
		return _limitsRecommended
	}
	able, setting := 0, 0
	for _, s := range f.Servers {
		if !s.CanSetLimits {
			continue
		}
		able++
		switch s.LimitMode {
		case inventoryv1.LimitMode_LIMIT_MODE_RESTORE:
			return _limitsRestoring
		case inventoryv1.LimitMode_LIMIT_MODE_AUTONOMOUS:
			setting++
		}
	}
	if able > 0 && setting == able {
		return _limitsSet
	}
	return _limitsRecommended
}

// able returns the servers that can set limits, and their GPUs.
func (f fleet) able() (servers []server, gpus []gpu) {
	for _, s := range f.Servers {
		if s.CanSetLimits {
			servers = append(servers, s)
			gpus = append(gpus, s.GPUs...)
		}
	}
	return servers, gpus
}

// notAtDefault counts the GPUs on servers that can set limits whose
// limit is not their default. A GPU that names no default counts as at
// it: there is nothing to put back.
func (f fleet) notAtDefault() int {
	_, gpus := f.able()
	n := 0
	for _, g := range gpus {
		if g.DefaultMW > 0 && (!g.HasSample || g.LimitMW != g.DefaultMW) {
			n++
		}
	}
	return n
}

// limitsBar is the bar under the four figures of the GPUs page on real
// GPUs.
type limitsBar struct {
	// Tag is "Recommend only" or "Setting limits", and Setting says
	// which, for its colour.
	Tag     string
	Setting bool
	Text    string
	// Button and URL are the bar's button. Empty while limits are put
	// back. Primary is the filled button.
	Button, URL string
	Primary     bool
}

// newLimitsBar is the bar for f in the state given. Nil in Simulation,
// with no server, and with servers of both kinds.
func newLimitsBar(f fleet, state limitState) *limitsBar {
	if f.Mode() != _modeReal {
		return nil
	}
	_, gpus := f.able()
	switch state {
	case _limitsSet:
		return &limitsBar{
			Tag: _wordSetting, Setting: true,
			Text:   fmt.Sprintf("WattPlane sets the limit of %s.", plural(len(gpus), "GPU", "GPUs")),
			Button: "Stop setting limits", URL: "/gpus/stop-limits",
		}
	case _limitsRestoring:
		text := "Every GPU is back at its default limit."
		if n := f.notAtDefault(); n == 1 {
			text = "Putting 1 GPU back to its default limit."
		} else if n > 1 {
			text = fmt.Sprintf("Putting %d GPUs back to their default limit.", n)
		}
		return &limitsBar{Tag: _wordRecommend, Text: text}
	default:
		return &limitsBar{
			Tag: _wordRecommend, Text: "Nothing is set on these GPUs.",
			Button: _wordSet, URL: "/gpus/set-limits", Primary: true,
		}
	}
}

// wantsText is the line above the GPUs table in Recommend only.
func (f fleet) wantsText() string {
	lower, higher := 0, 0
	for _, g := range f.each() {
		switch {
		case !g.WantsDiffers:
		case g.WantMW < g.LimitMW:
			lower++
		default:
			higher++
		}
	}
	switch {
	case lower > 0:
		return fmt.Sprintf("WattPlane wants a lower limit on %s.", plural(lower, "GPU", "GPUs"))
	case higher > 0:
		return fmt.Sprintf("WattPlane wants a higher limit on %s.", plural(higher, "GPU", "GPUs"))
	default:
		return "WattPlane wants no change."
	}
}

// limitsRow is one row of the Set limits page.
type limitsRow struct{ Label, Value string }

// setLimitsPage is what the Set limits page shows.
type setLimitsPage struct {
	// Title is "Set limits on 8 GPUs".
	Title string
	Rows  []limitsRow
	// None is said in place of the rows and the button when no server
	// can set limits.
	None string
	// Problem is why the setting was not stored. Empty with none.
	Problem string
	// Intro is the line above the rows.
	Intro string
}

// _noServerCan is what Set limits says when no agent has a way to set a
// limit.
const _noServerCan = "No server can set limits. The agents run without NVML."

// newSetLimitsPage is the Set limits page for f. siteSafeMW is the site's
// safe limit, zero for each GPU's own.
func newSetLimitsPage(f fleet, siteSafeMW int64) *setLimitsPage {
	servers, gpus := f.able()
	if len(gpus) == 0 {
		return &setLimitsPage{Title: _wordSet, None: _noServerCan}
	}
	able := fleet{Servers: servers}
	var names, models, ranges, safe []string
	for _, s := range servers {
		names = append(names, s.Name)
	}
	limits := newModelLimits(able, siteSafeMW)
	for _, m := range limits {
		model := report.ShortModel(m.Model)
		models = append(models, fmt.Sprintf("%d × %s", m.GPUs, model))
		low, high := strings.TrimSuffix(m.Lowest, " W"), m.Highest
		if len(limits) == 1 {
			ranges = append(ranges, fmt.Sprintf("%s to %s each", low, high))
			safe = append(safe, "Every GPU falls to "+m.Safe)
		} else {
			ranges = append(ranges, fmt.Sprintf("%s: %s to %s each", model, low, high))
			safe = append(safe, fmt.Sprintf("%s falls to %s", model, m.Safe))
		}
	}
	return &setLimitsPage{
		Title: fmt.Sprintf("Set limits on %s", plural(len(gpus), "GPU", "GPUs")),
		Rows: []limitsRow{
			{"Servers", strings.Join(names, ", ")},
			{"GPUs", strings.Join(models, ", ")},
			{"Limit range", strings.Join(ranges, ", ")},
			{"If WattPlane stops", strings.Join(safe, ", ")},
			{"To undo", "Stop setting limits, then " + _wordRestore},
		},
	}
}

// named words the page for a real site: one of several, so every line
// that could be read as all of them names it.
func (p *setLimitsPage) named(name, kind string) {
	p.Intro = "WattPlane will change the power limit of these GPUs. It never stops or moves your work, and no other site changes."
	if p.None != "" {
		return
	}
	p.Title = strings.Replace(p.Title, "Set limits on ", "Set limits on "+name+"'s ", 1)
	for i, row := range p.Rows {
		if row.Label == "If WattPlane stops" {
			p.Rows[i].Value = strings.Replace(row.Value, "Every GPU falls to ", "Every GPU of "+name+" falls to ", 1)
		}
	}
	p.Rows = append([]limitsRow{{"Site", name + ", " + kind}}, p.Rows...)
}

// limitsPage reads what both pages need: the page with its shell, the
// servers and the settings. ok is false when the answer is written: the
// GPUs are not real ones, so there is nothing to set.
func (s *Server) limitsPage(w http.ResponseWriter, r *http.Request, sess session, title string) (p page, f fleet, settings map[string]*inventoryv1.Setting, ok bool) {
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	if f.Mode() != _modeReal {
		http.Redirect(w, r, sitePage(r, "/gpus"), http.StatusSeeOther)
		return page{}, f, nil, false
	}
	p = s.newPage(r, sess, "gpus", title, &f)
	p.Parent, p.ParentURL = "GPUs", "/gpus"
	return p, f, p.settings, true
}

func (s *Server) handleSetLimits(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderSetLimits(w, r, sess, http.StatusOK, "")
}

func (s *Server) renderSetLimits(w http.ResponseWriter, r *http.Request, sess session, code int, problem string) {
	p, f, settings, ok := s.limitsPage(w, r, sess, _wordSet)
	if !ok {
		return
	}
	p.SetLimits = newSetLimitsPage(f, siteSafeLimitMW(settings))
	p.SetLimits.Intro = "WattPlane will change the power limit of these GPUs. It never stops or moves your work."
	if siteIn(r.Context()) != 0 {
		p.SetLimits.named(p.Shell.Site, p.Shell.Type)
	}
	p.SetLimits.Problem = problem
	s.render(w, r, code, s.pages["set-limits"], "layout", p)
}

// handleSetLimitsPost is the "Set limits" button: the one place where the
// console makes the agents set limits.
func (s *Server) handleSetLimitsPost(w http.ResponseWriter, r *http.Request, sess session) {
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		s.renderSetLimits(w, r, sess, http.StatusBadGateway, "The inventory manager did not answer, so nothing was changed. Try again.")
		return
	}
	if f.Mode() != _modeReal {
		http.Redirect(w, r, sitePage(r, "/gpus"), http.StatusSeeOther)
		return
	}
	if _, gpus := f.able(); len(gpus) == 0 {
		s.renderSetLimits(w, r, sess, http.StatusConflict, "")
		return
	}
	if err := s.storeLimitMode(r.Context(), _limitAutonomous); err != nil {
		s.cfg.Logger.Printf("console: store %s: %v", _keyLimitMode, err)
		s.renderSetLimits(w, r, sess, http.StatusBadGateway, "The setting could not be stored, so nothing was changed. Try again.")
		return
	}
	http.Redirect(w, r, sitePage(r, "/gpus"), http.StatusSeeOther)
}

// storeLimitMode stores the mode every agent takes.
func (s *Server) storeLimitMode(ctx context.Context, mode string) error {
	s.restoring.Store(siteIn(ctx), mode == _limitRestore)
	return s.storeSettings(ctx, []*inventoryv1.SettingChange{{Key: _keyLimitMode, Value: mode}})
}

// stopChoice is one of the two choices of Stop setting limits.
type stopChoice struct {
	Value, Name, Line string
	Picked            bool
}

// stopLimitsPage is what Stop setting limits shows.
type stopLimitsPage struct {
	// Title is the heading: a real site's names the site.
	Title   string
	Choices []stopChoice
	// Picked is the value of the choice picked.
	Picked string
	// Warning is the amber line with "Back to default limits" when the
	// GPUs at their defaults can draw more than the site gives at its
	// tightest. Empty with none.
	Warning string
	// Running says that a replay is going: nothing is stored.
	Running string
	// Problem is why the setting was not stored. Empty with none.
	Problem string
}

// The two values of the choice.
const (
	_stopLeave   = "leave"
	_stopDefault = "default"
)

// defaultsLine is the line under "Back to default limits": the one
// default when every GPU has the same.
func (f fleet) defaultsLine() string {
	_, gpus := f.able()
	var one int64
	for i, g := range gpus {
		if g.DefaultMW <= 0 || (i > 0 && g.DefaultMW != one) {
			return "Each GPU returns to its default limit."
		}
		one = g.DefaultMW
	}
	if one == 0 {
		return "Each GPU returns to its default limit."
	}
	return fmt.Sprintf("Each GPU returns to %s.", watts(one))
}

// defaultDrawMW is what the servers can draw with every GPU at its
// default limit: every node's base power plus those limits. A GPU that
// names no default counts at its highest.
func (f fleet) defaultDrawMW() int64 {
	total := f.BaseMW
	for _, g := range f.each() {
		if g.DefaultMW > 0 {
			total += g.DefaultMW
		} else {
			total += g.MaxMW
		}
	}
	return total
}

// defaultsWarning is the amber line of "Back to default limits" on the
// open site: said when the servers at default limits can draw more than
// the site gives them at its tightest. A solar site has none.
func defaultsWarning(f fleet, site siteSettings) string {
	if !site.Grid() || site.ConnectionLimitW <= 0 {
		return ""
	}
	drawW := float64(f.defaultDrawMW()) / 1000
	can := fmt.Sprintf("At default limits the GPUs and servers can draw %s kW.", trim(drawW/1000, 1))
	if site.Place.Shared() {
		leftW := max(site.ConnectionLimitW-site.OtherLoadPeakW, 0)
		if drawW <= leftW {
			return ""
		}
		return fmt.Sprintf("%s At charger peak this site has %s kW for them.", can, trim(leftW/1000, 1))
	}
	if drawW <= site.ConnectionLimitW {
		return ""
	}
	return fmt.Sprintf("%s %s gives them %s kW.", can, upperFirst(site.Place.source), trim(site.ConnectionLimitW/1000, 1))
}

func (s *Server) handleStopLimits(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderStopLimits(w, r, sess, http.StatusOK, r.URL.Query().Get("choice"), "")
}

func (s *Server) renderStopLimits(w http.ResponseWriter, r *http.Request, sess session, code int, picked, problem string) {
	p, f, settings, ok := s.limitsPage(w, r, sess, "Stop setting limits")
	if !ok {
		return
	}
	if picked != _stopDefault {
		picked = _stopLeave
	}
	view := &stopLimitsPage{
		Title:  "Stop setting limits",
		Picked: picked, Problem: problem,
		Choices: []stopChoice{
			{Value: _stopLeave, Name: "Leave limits as they are", Line: "Each GPU keeps the limit it has now.", Picked: picked == _stopLeave},
			{Value: _stopDefault, Name: _wordRestore, Line: f.defaultsLine(), Picked: picked == _stopDefault},
		},
	}
	if picked == _stopDefault {
		view.Warning = defaultsWarning(f, siteOf(settings))
	}
	if siteIn(r.Context()) != 0 {
		view.Title = "Stop setting limits on " + p.Shell.Site + "'s GPUs"
	} else if s.live() != nil || s.replayRunning(r.Context()) {
		// A replay is the simulated side's: a real site's limits are
		// not its business.
		view.Running = _runGoing
	}
	p.StopLimits = view
	s.render(w, r, code, s.pages["stop-limits"], "layout", p)
}

func (s *Server) handleStopLimitsPost(w http.ResponseWriter, r *http.Request, sess session) {
	picked := r.PostFormValue("choice")
	if siteIn(r.Context()) == 0 && (s.live() != nil || s.replayRunning(r.Context())) {
		// A replay needs its limits: nothing is stored.
		s.renderStopLimits(w, r, sess, http.StatusConflict, picked, "")
		return
	}
	mode := _limitRecommend
	if picked == _stopDefault {
		mode = _limitRestore
	}
	if err := s.storeLimitMode(r.Context(), mode); err != nil {
		s.cfg.Logger.Printf("console: store %s: %v", _keyLimitMode, err)
		s.renderStopLimits(w, r, sess, http.StatusBadGateway, picked, "The setting could not be stored, so nothing was changed. Try again.")
		return
	}
	http.Redirect(w, r, sitePage(r, "/gpus"), http.StatusSeeOther)
}

// restoreWatch is whether the console is waiting for the GPUs to come
// back to their defaults. It starts true: the console may have been
// restarted while they were.
// Each site has its own, by its id.
type restoreWatch struct {
	mu  sync.Mutex
	off map[int64]bool
}

func (w *restoreWatch) Store(site int64, on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.off == nil {
		w.off = map[int64]bool{}
	}
	w.off[site] = !on
}

func (w *restoreWatch) Load(site int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.off[site]
}

// finishRestores is finishRestore for the simulated side and for every
// real site.
func (s *Server) finishRestores(ctx context.Context) {
	s.finishRestore(ctx)
	lctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	resp, err := s.inv.ListSites(lctx, &inventoryv1.ListSitesRequest{})
	cancel()
	if err != nil {
		return
	}
	for _, st := range resp.GetSites() {
		if st.GetReal() {
			s.finishRestore(withSite(ctx, st.GetId()))
		}
	}
}

// finishRestore ends "Back to default limits": once every GPU on a
// server that can set limits is at its default, it stores recommend, so
// that the agents are left setting nothing. The console itself does it,
// so a closed browser changes nothing.
func (s *Server) finishRestore(ctx context.Context) {
	site := siteIn(ctx)
	if !s.restoring.Load(site) {
		return
	}
	settings, err := s.settings(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
		return
	}
	if settings[_keyLimitMode].GetValue() != _limitRestore {
		s.restoring.Store(site, false)
		return
	}
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
		return
	}
	if f.Mode() != _modeReal {
		// Simulated GPUs are the demo's and the checks' own business:
		// their mode is not the console's to change.
		return
	}
	servers, _ := f.able()
	for _, sv := range servers {
		// An agent that has not taken the mode yet has put nothing back.
		if sv.LimitMode != inventoryv1.LimitMode_LIMIT_MODE_RESTORE {
			return
		}
	}
	if f.notAtDefault() > 0 {
		return
	}
	if err := s.storeLimitMode(ctx, _limitRecommend); err != nil {
		s.cfg.Logger.Printf("console: store %s: %v", _keyLimitMode, err)
		s.restoring.Store(site, true)
	}
}
