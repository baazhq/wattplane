// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The two sites a console with Config.SeedDemoSites makes when the
// inventory manager keeps none: the local demo's. The garage's two sizes
// are Config.DemoGarageLimitW and Config.DemoGaragePeakW, and these when
// the config names none.
const (
	_demoGarageName   = "Apartment garage"
	_demoGarageLimitW = 5000
	_demoGaragePeakW  = 3500
	_demoRooftopName  = "Rooftop"
)

// _runGoing is the one line a change to the sites is refused with while
// a replay runs.
const _runGoing = "A replay is running. Stop it first."

// _closedByReplay stands in place of "Open" on the card of every site but
// the one a replay is running on.
const _closedByReplay = "Closed while a replay runs"

// sites returns every site, oldest first, and the open one, nil with
// none.
func (s *Server) sites(ctx context.Context) (all []*inventoryv1.Site, open *inventoryv1.Site, err error) {
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListSites(cctx, &inventoryv1.ListSitesRequest{})
	if err != nil {
		return nil, nil, fmt.Errorf("list sites: %w", err)
	}
	all = resp.GetSites()
	if len(all) == 0 && s.cfg.SeedDemoSites {
		if err := s.seedSites(ctx); err != nil {
			s.cfg.Logger.Printf("console: the demo's sites: %v", err)
		} else if resp, err = s.inv.ListSites(cctx, &inventoryv1.ListSitesRequest{}); err != nil {
			return nil, nil, fmt.Errorf("list sites: %w", err)
		} else {
			all = resp.GetSites()
		}
	}
	for _, st := range all {
		if st.GetOpen() {
			open = st
		}
	}
	return all, open, nil
}

// openSiteID is the open site's id: zero with none, or when the
// inventory manager does not answer.
func (s *Server) openSiteID(ctx context.Context) int64 {
	_, open, err := s.sites(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: %v", err)
	}
	return open.GetId()
}

// seedSites makes the local demo's two sites: an EV charging site and a
// solar site with the simulator's own numbers. The first is left open.
func (s *Server) seedSites(ctx context.Context) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	garage, _ := placeNamed(_placeShared)
	limitW, peakW := s.cfg.DemoGarageLimitW, s.cfg.DemoGaragePeakW
	if limitW <= 0 {
		limitW = _demoGarageLimitW
	}
	if peakW <= 0 {
		peakW = _demoGaragePeakW
	}
	first, err := s.addSite(ctx, "", []*inventoryv1.SettingChange{
		{Key: _keySiteName, Value: _demoGarageName},
		{Key: _keySitePlace, Value: garage.Value},
		{Key: _keySiteKind, Value: garage.Kind},
		{Key: _keySiteLimit, Value: number(limitW)},
		{Key: _keySitePeak, Value: number(peakW)},
	})
	if err != nil {
		return err
	}
	sim, err := s.sim.site(ctx)
	if err != nil {
		return fmt.Errorf("the simulator's site: %w", err)
	}
	solar, _ := placeNamed(_placeSolar)
	if _, err := s.addSite(ctx, "", []*inventoryv1.SettingChange{
		{Key: _keySiteName, Value: _demoRooftopName},
		{Key: _keySitePlace, Value: solar.Value},
		{Key: _keySiteKind, Value: solar.Kind},
		{Key: _keySitePVPeak, Value: number(sim.PVPeakW)},
		{Key: _keySiteRatedAC, Value: number(sim.RatedACW)},
		{Key: _keySiteBattery, Value: number(sim.Battery.CapacityWh)},
		{Key: _keySiteReserve, Value: number(sim.Battery.ReservePct)},
	}); err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	_, err = s.inv.OpenSite(cctx, &inventoryv1.OpenSiteRequest{SiteId: first})
	return err
}

// addSite adds a site that follows source and stores its settings.
// source is _sourceSimulation, _sourceLive, or empty for a site that
// stores none, which is a simulated one. A simulated site is opened; a
// real site is not: it is chosen in the browser. A site whose settings
// are not taken is removed again. opMu is held. A simulated site is
// refused while a replay is going, with the code FAILED_PRECONDITION: it
// would become the open site.
func (s *Server) addSite(ctx context.Context, source string, changes []*inventoryv1.SettingChange) (int64, error) {
	if source != _sourceLive && s.live() != nil {
		return 0, status.Error(codes.FailedPrecondition, "a replay is going")
	}
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.CreateSite(cctx, &inventoryv1.CreateSiteRequest{Source: source})
	if err != nil {
		return 0, err
	}
	id := resp.GetSite().GetId()
	// A real site's settings are its own: the calls name it.
	sctx := ctx
	if source == _sourceLive {
		sctx = withSite(ctx, id)
	}
	if err := s.storeSettings(sctx, changes); err != nil {
		if _, derr := s.inv.DeleteSite(cctx, &inventoryv1.DeleteSiteRequest{SiteId: id}); derr != nil {
			s.cfg.Logger.Printf("console: remove the site that was not stored: %v", derr)
		}
		return 0, err
	}
	if source != _sourceLive {
		s.forgetResult()
	}
	return id, nil
}

// chartZone is the time zone New site offers a real site: the one of the
// site controller's config file, which the controller names in its GET
// /status, and UTC when it names none.
func (s *Server) chartZone(ctx context.Context) string {
	var st struct {
		Settings struct {
			SiteTimeZone string `json:"site_time_zone"`
		} `json:"settings"`
	}
	code, body, err := s.get(ctx, s.cfg.ControllerURL+"/status")
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &st) != nil {
		return "UTC"
	}
	if zone := st.Settings.SiteTimeZone; zone != "" && zone != "Local" {
		return zone
	}
	return "UTC"
}

// forgetResult drops the result kept of the last finished run: the open
// site has changed.
func (s *Server) forgetResult() {
	s.resultMu.Lock()
	s.result = nil
	s.resultMu.Unlock()
}

// siteTile is one site on the Sites page.
type siteTile struct {
	ID         int64
	Name, Type string
	// Solar picks the card's mark: a sun, or a plug.
	Solar bool
	// Figures are the card's three numbers.
	Figures []tile
	// Last is the line about the last replay: "Last replay: Busiest
	// day, 8 Oct 2019" or "No replay yet". Tag is its result and TagKind
	// "good", "bad" or "" for neither; empty with no replay.
	Last, Tag, TagKind string
	// Live marks the real site's card: its foot says "Real site" and has
	// the tag "Live" with a dot. Closed is what a card says in place of
	// "Open" while a real site exists, such as "Closed while Rooftop is
	// live". Empty when the site can be opened.
	Live   bool
	Closed string
}

// sitesPage is what the Sites page shows.
type sitesPage struct {
	Cards []siteTile
	// Strip is the line under the title that says what the GPUs are.
	// Nil when the sites cannot be listed and on "Get started".
	Strip *sitesStrip
	// Empty shows the "No site yet." card: a GPU server is known and
	// there is no site.
	Empty bool
	// Problem is why a site was not opened, or why the sites cannot be
	// listed. Empty with none.
	Problem string
	// Start shows "Get started" in place of the sites: there is no site
	// and no GPU server is known.
	Start bool
	// Reals are the real sites, which come first, and RealTotals the
	// line beside their heading: their GPUs and what they draw now. With
	// a real site the simulated sites follow under a heading of their
	// own, and SimTag and SimText are the line under them: what their
	// GPUs are.
	Reals           []realSite
	RealTotals      string
	SimTag, SimText string
	// Replaying is the name of the site a replay is running on. The page
	// then says why the other sites stay closed, and they have no "Open".
	// Empty with no replay.
	Replaying string
}

// sitesStrip is the strip under the title of Sites: the installation's
// tag, what its GPUs are, and one action.
type sitesStrip struct {
	// Tag is "Simulation" or "Real GPUs", or "Live" while a real site
	// exists, which Live says: it is then drawn in the good colours with
	// a dot. Empty while simulated and real servers are connected at
	// once: Mixed is then all the strip says.
	Tag, Text, Mixed string
	Live             bool
	// Docs is the link "Install on real GPUs", in Simulation.
	Docs bool
	// Button and URL are the button of the GPUs page's bar, on real
	// GPUs. Empty when the bar has none. Primary is the filled button.
	Button, URL string
	Primary     bool
}

// newSitesStrip is the strip for f. The settings are read on real GPUs
// only, where the strip says what the bar on the GPUs page says.
func (s *Server) newSitesStrip(ctx context.Context, f fleet) *sitesStrip {
	switch f.Mode() {
	case _modeMixed:
		return &sitesStrip{Mixed: _mixedServers}
	case _modeSimulation:
		return &sitesStrip{
			Tag:  f.Tag(),
			Text: fmt.Sprintf("The %s here are simulated. Nothing real is touched. Sites share them, and one replay runs at a time.", plural(f.GPUs, "GPU", "GPUs")),
			Docs: true,
		}
	}
	settings, err := s.settings(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list settings: %v", err)
	}
	strip := &sitesStrip{Tag: f.Tag(), Text: "Sites share these GPUs, and one replay runs at a time."}
	if bar := newLimitsBar(f, limitStateOf(f, settings)); bar != nil {
		strip.Text = bar.Text + " " + strip.Text
		strip.Button, strip.URL, strip.Primary = bar.Button, bar.URL, bar.Primary
	}
	return strip
}

// newSiteCard builds the card of a site on a cluster of gpus GPUs.
func newSiteCard(st *inventoryv1.Site, gpus int, clocks map[string]*time.Location) siteTile {
	settings := map[string]*inventoryv1.Setting{}
	for key, value := range st.GetSettings() {
		settings[key] = &inventoryv1.Setting{Key: key, Value: value}
	}
	site := siteOf(settings)
	card := siteTile{ID: st.GetId(), Name: site.Name, Type: site.Place.Name, Solar: !site.Grid(), Last: "No replay yet"}
	if card.Name == "" {
		card.Name = DefaultSiteName
	}
	if isLive(settings) {
		card.Live, card.Last, card.Tag, card.TagKind = true, "Real site", _tagLive, "good"
	}
	blank := func(w float64, unit string) string {
		if w <= 0 {
			return "Not set"
		}
		return trim(w/1000, 1) + " " + unit
	}
	switch {
	case site.Grid() && site.Place.Shared():
		card.Figures = []tile{{Label: "Grid connection", Value: blank(site.ConnectionLimitW, "kW")}, {Label: "Charger peak", Value: blank(site.OtherLoadPeakW, "kW")}}
	case site.Grid():
		card.Figures = []tile{{Label: site.Place.LimitName, Value: blank(site.ConnectionLimitW, "kW")}}
	default:
		card.Figures = []tile{{Label: "Solar", Value: blank(site.PVPeakW, "kW")}, {Label: "Battery", Value: blank(site.BatteryWh, "kWh")}}
	}
	card.Figures = append(card.Figures, tile{Label: "GPUs", Value: strconv.Itoa(gpus)})
	if run := st.GetLastRun(); run != nil && !card.Live {
		card.Last = "Last replay: " + runName(run, clocks[run.GetTrace()])
		card.Tag, card.TagKind = runTag(run)
	}
	return card
}

// runName names a run by its day and date, such as "Busiest day, 8 Oct
// 2019". clock is the clock of the run's day, nil when it is not known:
// the date is then the one in UTC.
func runName(run *inventoryv1.Run, clock *time.Location) string {
	name := upperFirst(strings.TrimPrefix(strings.TrimPrefix(run.GetTitle(), "The "), "A "))
	at := run.GetFirstSiteTime()
	if at == nil {
		return name
	}
	if clock == nil {
		clock = time.UTC
	}
	return name + ", " + at.AsTime().In(clock).Format("2 Jan 2006")
}

// clocks returns the clock of each day the simulator lists, by its file
// name: a run's date is the one on its day's clock.
func (s *Server) clocks(ctx context.Context) map[string]*time.Location {
	out := map[string]*time.Location{}
	traces, err := s.sim.traces(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: the simulator's days: %v", err)
		return out
	}
	for _, t := range traces {
		if at, err := time.Parse("2006-01-02 -07:00", t.Fields["date"]+" "+t.Fields["clock"]); err == nil {
			out[t.Name] = at.Location()
		}
	}
	return out
}

// runTag is a run's result in two or three words, and "good" or "bad".
func runTag(run *inventoryv1.Run) (tag, kind string) {
	switch run.GetOutcome() {
	case inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING:
		return "Replaying", ""
	case inventoryv1.RunOutcome_RUN_OUTCOME_FINISHED:
	default:
		return "Stopped", ""
	}
	n := run.GetNumbers()
	if isGrid(run) {
		if n.GetGrid().GetOverLimitReadings() > 0 && !heldLimit(run) {
			return "Over the limit", "bad"
		}
		return runPlace(run).Tag, "good"
	}
	if hours := n.GetDarkSeconds() / 3600; hours >= 0.05 {
		return "Down for " + trim(hours, 1) + " h", "bad"
	}
	return "No downtime", "good"
}

// handleRoot is where the console opens after sign-in: Sites.
func (s *Server) handleRoot(w http.ResponseWriter, r *http.Request, _ session) {
	http.Redirect(w, r, "/sites", http.StatusSeeOther)
}

func (s *Server) handleSites(w http.ResponseWriter, r *http.Request, sess session) {
	s.renderSites(w, r, sess, http.StatusOK, "")
}

// renderSites shows the Sites page, or New site when there is no site.
func (s *Server) renderSites(w http.ResponseWriter, r *http.Request, sess session, code int, problem string) {
	f, err := s.fleet(r.Context())
	if err != nil {
		s.cfg.Logger.Printf("console: list nodes: %v", err)
	}
	p := s.newPage(r, sess, "sites", "Sites", &f)
	p.Shell.InSite = false
	view := &sitesPage{Problem: problem}
	all, open, err := s.sites(r.Context())
	// A replay keeps the other sites closed: the page says why in place
	// of the one line a refused "Open" has elsewhere.
	replaying := open != nil && (problem == _runGoing || s.live() != nil)
	if problem == _runGoing {
		view.Problem = ""
	}
	switch {
	case err != nil:
		s.cfg.Logger.Printf("console: %v", err)
		view.Problem, code = "The inventory manager did not answer, so the sites cannot be listed. Reload the page to try again.", http.StatusBadGateway
	case len(all) == 0 && len(f.Servers) == 0:
		// Nothing yet: the two ways to start.
		p.Title = "Get started"
		view.Start = true
		p.Sites = view
		s.render(w, r, code, s.pages["sites"], "layout", p)
		return
	case len(all) == 0:
		// A server and no site: the page says so and offers New site.
		view.Empty = true
	}
	if err == nil {
		clocks := s.clocks(r.Context())
		view.Reals = s.realSites(r.Context(), all, true)
		for _, st := range all {
			if st.GetReal() {
				continue
			}
			card := newSiteCard(st, f.GPUs, clocks)
			if replaying && !st.GetOpen() {
				card.Closed = _closedByReplay
			}
			view.Cards = append(view.Cards, card)
		}
		if replaying {
			view.Replaying = newSiteCard(open, 0, nil).Name
		}
		if len(view.Reals) == 0 {
			view.Strip = s.newSitesStrip(r.Context(), f)
		} else {
			// The real sites have their own GPU servers. The line under
			// the simulated sites says what theirs are.
			view.RealTotals = realTotals(view.Reals)
			view.SimTag = f.Tag()
			view.SimText = fmt.Sprintf("These sites share %s of their own. One replay runs at a time.", plural(f.GPUs, "GPU", "GPUs"))
			if f.Mode() == _modeMixed {
				view.SimTag, view.SimText = "", _mixedServers
			}
		}
	}
	p.Sites = view
	s.render(w, r, code, s.pages["sites"], "layout", p)
}

func (s *Server) handleSiteOpen(w http.ResponseWriter, r *http.Request, sess session) {
	id, err := strconv.ParseInt(r.PostFormValue("site"), 10, 64)
	if err != nil {
		http.Error(w, "No such site.", http.StatusBadRequest)
		return
	}
	// A real site is not opened: it is chosen, and its pages carry it
	// in their address.
	if all, _, err := s.sites(r.Context()); err == nil {
		for _, st := range all {
			if st.GetId() == id && st.GetReal() {
				http.Redirect(w, r, pageOf(id, "/live"), http.StatusSeeOther)
				return
			}
		}
	}
	switch err := s.openSite(r.Context(), id); {
	case err == nil:
		http.Redirect(w, r, "/replay", http.StatusSeeOther)
	case status.Code(err) == codes.FailedPrecondition:
		s.renderSites(w, r, sess, http.StatusConflict, _runGoing)
	case status.Code(err) == codes.NotFound:
		s.renderSites(w, r, sess, http.StatusNotFound, "That site is no longer there.")
	default:
		s.cfg.Logger.Printf("console: open site %d: %v", id, err)
		s.renderSites(w, r, sess, http.StatusBadGateway, "The site could not be opened: the inventory manager did not answer. Try again.")
	}
}

// openSite makes a site the open one. No replay starts while it does.
// While a replay is going another site is not opened: the error then has
// the code FAILED_PRECONDITION. Opening the open site is always allowed.
func (s *Server) openSite(ctx context.Context, id int64) error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	_, open, err := s.sites(ctx)
	if err != nil {
		return err
	}
	if open.GetId() == id {
		return nil
	}
	if s.live() != nil {
		return status.Error(codes.FailedPrecondition, "a replay is going")
	}
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	if _, err := s.inv.OpenSite(cctx, &inventoryv1.OpenSiteRequest{SiteId: id}); err != nil {
		return err
	}
	s.forgetResult()
	return nil
}

// inSite wraps the handler of a page that belongs to the open site. With
// no site open it leads to the Sites page.
func (s *Server) inSite(next func(http.ResponseWriter, *http.Request, session)) http.Handler {
	return s.signedIn(func(w http.ResponseWriter, r *http.Request, sess session) {
		if _, open, err := s.sites(r.Context()); err == nil && open == nil {
			http.Redirect(w, r, "/sites", http.StatusSeeOther)
			return
		}
		next(w, r, sess)
	})
}

// heldLimit reports whether a run that went over its limit came back
// under it fast enough every time to count as held.
func heldLimit(run *inventoryv1.Run) bool {
	g := run.GetNumbers().GetGrid()
	return g.GetOvershoots() > 0 && g.GetLongestOverWallSeconds() <= _heldWithin.Seconds()
}
