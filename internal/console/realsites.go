// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// The states of a real site, as its card on Sites and its dot in the
// side menu's list have them.
const (
	_stateLive     = "live"
	_stateNoRead   = "no-reading"
	_stateWaiting  = "waiting"
	_stateStarting = "starting"
	_stateDown     = "down"
)

const (
	// _stateWaitingText is the state of a real site no GPU server has
	// reported to, and _noServersText the line beside it.
	_stateWaitingText = "Waiting for servers"
	_noServersText    = "No GPU servers yet"
	// _startingText stands where a page would say that the site
	// controller does not answer, until a new site's loop answers.
	_startingText = "Starting"
	// _controllerDownText is the state of a site while the site
	// controller does not answer at all: Live's own words for it.
	_controllerDownText = "The site controller is not responding."
)

const (
	// _realSitesMaxAge is how long the side menu goes on showing the
	// states it last read of the real sites.
	_realSitesMaxAge = 3 * time.Second
	// _realSitesAtOnce is how many real sites are read at once.
	_realSitesAtOnce = 8
	// _limitNowWindow is how far back the newest reading of a site is
	// looked for.
	_limitNowWindow = 2 * time.Minute
)

// realSite is a real site as Sites and the side menu's list show it now.
type realSite struct {
	ID         int64
	Name, Type string
	// Solar picks the card's mark: a sun, or a plug.
	Solar bool
	// State is one of the _state values and StateText its words: "Live",
	// "No reading for 3 min", "Waiting for servers", "Starting".
	State, StateText string
	// Limits is "Setting limits" or "Recommend only", and "No GPU
	// servers yet" on a site that waits for servers.
	Limits string
	// Figures are "Limit now", "GPU power" and "GPUs", each with its
	// small line.
	Figures []tile
	// URL is where the card's button leads and Button its word: "Open",
	// or "Add GPU servers" on a site that waits for servers.
	URL, Button string
	// gpus and drawW are the site's GPUs and what its servers draw now.
	gpus  int
	drawW float64
}

// Dot is the colour of the site's dot in the side menu's list: "good" for
// "Live", "bad" for "No reading", and empty for none.
func (r realSite) Dot() string {
	switch r.State {
	case _stateLive:
		return "good"
	case _stateNoRead:
		return "bad"
	}
	return ""
}

// realSitesCache is the real sites as last read.
type realSitesCache struct {
	mu    sync.Mutex
	at    time.Time
	sites []realSite
}

// realSites reads every real site among all as it is now, oldest first.
// fresh is false for the side menu, which shows what was read up to
// _realSitesMaxAge ago.
func (s *Server) realSites(ctx context.Context, all []*inventoryv1.Site, fresh bool) []realSite {
	var real []*inventoryv1.Site
	for _, st := range all {
		if st.GetReal() {
			real = append(real, st)
		}
	}
	if len(real) == 0 {
		return nil
	}
	s.real.mu.Lock()
	if !fresh && s.cfg.Now().Sub(s.real.at) < _realSitesMaxAge && len(s.real.sites) == len(real) {
		same := true
		for i, st := range real {
			same = same && s.real.sites[i].ID == st.GetId()
		}
		if same {
			out := s.real.sites
			s.real.mu.Unlock()
			return out
		}
	}
	s.real.mu.Unlock()

	up := s.controllerUp(ctx)
	out := make([]realSite, len(real))
	var wg sync.WaitGroup
	slots := make(chan struct{}, _realSitesAtOnce)
	for i, st := range real {
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			out[i] = s.realSiteNow(withSite(ctx, st.GetId()), st, up)
		}()
	}
	wg.Wait()
	s.real.mu.Lock()
	s.real.at, s.real.sites = s.cfg.Now(), out
	s.real.mu.Unlock()
	return out
}

// forgetRealSites makes the next page read the real sites again: one was
// made, changed or deleted.
func (s *Server) forgetRealSites() {
	s.real.mu.Lock()
	s.real.at = time.Time{}
	s.real.mu.Unlock()
}

// loopSays asks the site controller for the status of the loop of ctx's
// real site. up is false when the loop does not answer: none runs for the
// site yet, or the controller is down.
func (s *Server) loopSays(ctx context.Context) (says controllerSays, up bool) {
	code, body, err := s.get(ctx, s.controllerStatusURL(ctx))
	up = err == nil && code == http.StatusOK && json.Unmarshal(body, &says) == nil
	return says, up
}

// downText is what a page of ctx's site says when its loop does not
// answer: "Starting" until a new site's loop has answered once, and
// Live's words for a site controller that is down after that.
func (s *Server) downText(ctx context.Context) string {
	if s.started(siteIn(ctx)) {
		return _controllerDownText
	}
	return _startingText
}

// started reports whether the loop of the real site id has answered the
// console before. answered notes that it has.
func (s *Server) started(id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return id == 0 || s.answered[id]
}

func (s *Server) noteAnswer(id int64) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	s.answered[id] = true
	s.mu.Unlock()
}

// realSiteNow reads one real site: ctx is for it. controllerUp says
// whether the site controller answers at all.
func (s *Server) realSiteNow(ctx context.Context, st *inventoryv1.Site, controllerUp bool) realSite {
	card := newSiteCard(st, 0, nil)
	out := realSite{ID: st.GetId(), Name: card.Name, Type: card.Type, Solar: card.Solar}
	f, err := s.fleet(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list the nodes of site %d: %v", out.ID, err)
	}
	settings, err := s.settings(ctx)
	if err != nil {
		s.cfg.Logger.Printf("console: list the settings of site %d: %v", out.ID, err)
	}
	says, up := s.loopSays(ctx)
	if up {
		s.noteAnswer(out.ID)
	}
	now := s.cfg.Now()

	out.gpus, out.drawW = f.GPUs, float64(f.BaseMW+f.GPUDrawMW)/1000
	out.URL, out.Button = pageOf(out.ID, "/live"), "Open"
	out.Limits = "Recommend only"
	if limitStateOf(f, settings) == _limitsSet {
		out.Limits = "Setting limits"
	}
	switch {
	case len(f.Servers) == 0:
		out.State, out.StateText = _stateWaiting, _stateWaitingText
		out.Limits = _noServersText
		out.URL, out.Button = pageOf(out.ID, "/gpus/add"), "Add GPU servers"
	case !up && (!controllerUp && s.started(out.ID)):
		out.State, out.StateText = _stateDown, _controllerDownText
	case !up:
		out.State, out.StateText = _stateStarting, _startingText
	case says.Stale || says.LastReadError != "":
		out.State, out.StateText = _stateNoRead, "No reading"
		if !says.LastReadAt.IsZero() {
			out.StateText = "No reading for " + ageText(now.Sub(says.LastReadAt))
		}
	default:
		out.State, out.StateText = _stateLive, _tagLive
	}

	zone := time.UTC
	if loc, err := time.LoadLocation(says.Settings.SiteTimeZone); err == nil && says.Settings.SiteTimeZone != "" {
		zone = loc
	}
	limit := s.limitNow(ctx, f, settings, out.State, zone)
	power := tile{Label: "GPU power", Value: "–"}
	gpus := tile{Label: "GPUs", Value: fmt.Sprintf("%d", f.GPUs)}
	if len(f.Servers) > 0 {
		power.Value = kw(out.drawW)
		if full := float64(f.FullDrawMW()) / 1000; full > 0 {
			power.Note = fmt.Sprintf("%.0f%% of full power", out.drawW/full*100)
		}
		gpus.Note = plural(len(f.Servers), "server", "servers")
	}
	out.Figures = []tile{limit, power, gpus}
	return out
}

// The words of the small line under "Limit now": what sets the limit.
const (
	_limitFull  = "Full power"
	_limitSun   = "Sun and battery"
	_limitFixed = "Fixed"
	_limitSafe  = "Safe limit"
)

// limitNow is the figure "Limit now" of ctx's real site: the power its
// GPU servers may draw now. It is what the plan could hand out at the
// site's newest reading, and never more than the servers' full power.
// The small line says what sets it. A site whose read fails is at its
// safe limit: the servers' own power and every GPU at its safe limit. A
// site with no GPU server has the limit a person typed for it, and a
// solar site none until a server reports.
func (s *Server) limitNow(ctx context.Context, f fleet, settings map[string]*inventoryv1.Setting, state string, zone *time.Location) tile {
	out := tile{Label: "Limit now", Value: "–"}
	site := siteOf(settings)
	fullW := float64(f.FullDrawMW()) / 1000
	if len(f.Servers) == 0 {
		if site.Grid() && site.ConnectionLimitW > 0 {
			out.Value, out.Note = kw(site.ConnectionLimitW), _limitFixed
		}
		return out
	}
	safe := func() tile {
		total := f.BaseMW
		siteMW := siteSafeLimitMW(settings)
		for _, g := range f.each() {
			mw := g.SafeMW
			if mw == 0 {
				mw = g.MinMW
			}
			if siteMW > 0 {
				mw = min(max(siteMW, g.MinMW), g.MaxMW)
			}
			total += mw
		}
		out.Value, out.Note = kw(float64(total)/1000), _limitSafe
		return out
	}
	if state != _stateLive {
		return safe()
	}
	now := s.cfg.Now()
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListSupplyReadings(cctx, &inventoryv1.ListSupplyReadingsRequest{
		StartTime: timestamppb.New(now.Add(-_limitNowWindow)), PageSize: 1000, OmitInverters: true,
	})
	if err != nil {
		s.cfg.Logger.Printf("console: the newest reading of site %d: %v", siteIn(ctx), err)
		return out
	}
	var last *inventoryv1.SupplyReading
	for _, r := range resp.GetReadings() {
		if last == nil || r.GetRecordedAt().AsTime().After(last.GetRecordedAt().AsTime()) {
			last = r
		}
	}
	switch {
	case last == nil:
		return out
	case last.GetError() != "":
		return safe()
	case last.BudgetMw == nil:
		// The plan handed nothing out and says why: no number to show.
		out.Note = "Not set"
		return out
	}
	budgetW := float64(last.GetBudgetMw()) / 1000
	switch {
	case budgetW >= fullW:
		out.Value, out.Note = kw(fullW), _limitFull
	case last.GetBudgetRule() == _ruleOutside:
		out.Value, out.Note = kw(budgetW), "External cap"
		if cap := s.capNow(ctx); cap != nil {
			out.Note = "External cap until " + cap.GetValidUntil().AsTime().In(zone).Format("15:04")
		}
	case site.Grid():
		out.Value, out.Note = kw(budgetW), _limitFixed
	default:
		out.Value, out.Note = kw(budgetW), _limitSun
	}
	return out
}

// capNow is the external cap in force on ctx's site, nil with none or
// when the inventory manager does not answer.
func (s *Server) capNow(ctx context.Context) *inventoryv1.OutsideBudget {
	now := s.cfg.Now()
	cctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	resp, err := s.inv.ListOutsideBudgets(cctx, &inventoryv1.ListOutsideBudgetsRequest{
		StartTime: timestamppb.New(now), EndTime: timestamppb.New(now.Add(time.Second)),
	})
	if err != nil {
		s.cfg.Logger.Printf("console: list the budgets from outside: %v", err)
		return nil
	}
	// Only the last one received can be in force.
	budgets := resp.GetBudgets()
	if len(budgets) == 0 {
		return nil
	}
	b := budgets[len(budgets)-1]
	if b.GetClearedAt() != nil || b.GetReplacedAt() != nil || !b.GetValidUntil().AsTime().After(now) {
		return nil
	}
	return b
}

// realTotals is the line beside "Real sites": their GPUs, and what their
// servers draw now.
func realTotals(sites []realSite) string {
	gpus, drawW := 0, 0.0
	for _, st := range sites {
		gpus += st.gpus
		drawW += st.drawW
	}
	return fmt.Sprintf("%s, drawing %s now", plural(gpus, "GPU", "GPUs"), kw(drawW))
}
