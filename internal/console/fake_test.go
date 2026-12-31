// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package console

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
)

// fakeInventory is the inventory manager as the console calls it, kept in
// memory.
type fakeInventory struct {
	*fakeNodes
	now func() time.Time

	mu        sync.Mutex
	nextID    int64
	readings  []*inventoryv1.SupplyReading
	samples   []*inventoryv1.GpuSampleRecord
	decisions []*inventoryv1.Decision
	power     []*inventoryv1.NodePowerRecord
	// stored is the settings with a stored value, defaults those of the
	// settings that have one.
	stored   map[string]string
	defaults map[string]string
	// described is settings listed with all a real inventory manager says
	// of them: kind, description, range, running value. A stored value
	// is put over each. Nil lists the bare keys only.
	described []*inventoryv1.Setting
	// settingsErr fails UpdateSettings and runsErr every call on runs.
	settingsErr error
	runsErr     error
	// holds is every value stored for controller.hold_limit, in order:
	// empty for a hold that was removed.
	holds []string
	runs  []*inventoryv1.Run
	// sites is the sites kept: the open one's settings are in stored,
	// the others' in their own map. sitesErr fails every call on them.
	sites    []*inventoryv1.Site
	sitesErr error
	// traces is the saved days, tracesErr fails every call on them, and
	// readingLists counts the ListSupplyReadings calls: one for each
	// time a run's rows are read.
	readingLists int
	// noRows fails the read of the rows of a time: nil reads every one.
	noRows func(from time.Time) error
	// gets counts the GetTrace calls.
	traces    []*inventoryv1.SavedTrace
	tracesErr error
	gets      int
	// siteToken is the site's token as stored, tokenErr fails every call
	// on it, and ensures counts the EnsureSiteToken calls.
	siteToken *inventoryv1.SiteToken
	tokenErr  error
	ensures   int
	// budgets is every budget from outside received, oldest first.
	budgets []*inventoryv1.OutsideBudget
	// dataSite is the site whose settings are in stored and whose
	// servers, readings, limits and budgets the fake holds: 0 is the
	// simulated side. far is what every other site has, by its id.
	dataSite int64
	far      map[int64]*farSite
	// calls is every call that changes something, as "Name=site".
	calls []string
}

// farSite is what the fake keeps of a site that is not the data site.
type farSite struct {
	stored  map[string]string
	nodes   []*inventoryv1.Node
	budgets []*inventoryv1.OutsideBudget
	tokens  map[inventoryv1.SiteTokenKind]*inventoryv1.SiteToken
}

// farLocked returns what is kept of a site that is not the data site,
// nil for the data site.
func (f *fakeInventory) farLocked(id int64) *farSite {
	if id == f.dataSite {
		return nil
	}
	if f.far == nil {
		f.far = map[int64]*farSite{}
	}
	if f.far[id] == nil {
		f.far[id] = &farSite{stored: map[string]string{}, tokens: map[inventoryv1.SiteTokenKind]*inventoryv1.SiteToken{}}
	}
	return f.far[id]
}

// follow makes a site the data site: what the fake held of it becomes
// the fake's own settings and servers, and the data site's go aside.
func (f *fakeInventory) follow(id int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	to := f.farLocked(id)
	if to == nil {
		return
	}
	f.fakeNodes.mu.Lock()
	from := &farSite{stored: f.stored, nodes: f.nodes, budgets: f.budgets, tokens: map[inventoryv1.SiteTokenKind]*inventoryv1.SiteToken{}}
	f.stored, f.nodes, f.budgets = to.stored, to.nodes, to.budgets
	f.fakeNodes.mu.Unlock()
	if f.siteToken != nil {
		from.tokens[inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_UNSPECIFIED] = f.siteToken
	}
	f.siteToken = to.tokens[inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_UNSPECIFIED]
	f.far[f.dataSite] = from
	delete(f.far, id)
	f.dataSite = id
}

// realSite makes a real site with settings and returns its id.
func (f *fakeInventory) realSite(settings map[string]string) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	st := &inventoryv1.Site{Id: f.id(), Real: true, CreatedAt: timestamppb.New(f.now())}
	f.sites = append(f.sites, st)
	far := f.farLocked(st.GetId())
	far.stored[_keySiteSource] = _sourceLive
	for key, value := range settings {
		far.stored[key] = value
	}
	return st.GetId()
}

// changed returns the calls that changed something since the last look.
func (f *fakeInventory) changed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeInventory) ListNodes(ctx context.Context, in *inventoryv1.ListNodesRequest, opts ...grpc.CallOption) (*inventoryv1.ListNodesResponse, error) {
	f.mu.Lock()
	far := f.farLocked(in.GetSiteId())
	f.mu.Unlock()
	if far != nil {
		return &inventoryv1.ListNodesResponse{Nodes: far.nodes}, nil
	}
	return f.fakeNodes.ListNodes(ctx, in, opts...)
}

func (f *fakeInventory) ListOutsideBudgets(_ context.Context, in *inventoryv1.ListOutsideBudgetsRequest, _ ...grpc.CallOption) (*inventoryv1.ListOutsideBudgetsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if far := f.farLocked(in.GetSiteId()); far != nil {
		return &inventoryv1.ListOutsideBudgetsResponse{Budgets: append([]*inventoryv1.OutsideBudget(nil), far.budgets...)}, nil
	}
	return &inventoryv1.ListOutsideBudgetsResponse{Budgets: append([]*inventoryv1.OutsideBudget(nil), f.budgets...)}, nil
}

func newFakeInventory(nodes *fakeNodes, now func() time.Time) *fakeInventory {
	return &fakeInventory{
		fakeNodes: nodes, now: now, stored: map[string]string{},
		// A site is open, as after "Create site": the tests of a console
		// with no site empty this.
		sites:    []*inventoryv1.Site{{Id: 1000, Open: true}},
		defaults: map[string]string{_keyReserveMargin: "8"},
	}
}

func (f *fakeInventory) id() int64 {
	f.nextID++
	return f.nextID
}

func between(at time.Time, start, end *timestamppb.Timestamp) bool {
	return (start == nil || !at.Before(start.AsTime())) && (end == nil || at.Before(end.AsTime()))
}

func (f *fakeInventory) ListSupplyReadings(_ context.Context, in *inventoryv1.ListSupplyReadingsRequest, _ ...grpc.CallOption) (*inventoryv1.ListSupplyReadingsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.farLocked(in.GetSiteId()) != nil {
		return &inventoryv1.ListSupplyReadingsResponse{}, nil
	}
	f.readingLists++
	if f.noRows != nil {
		if err := f.noRows(in.GetStartTime().AsTime()); err != nil {
			return nil, err
		}
	}
	resp := &inventoryv1.ListSupplyReadingsResponse{}
	for i := len(f.readings) - 1; i >= 0; i-- {
		if between(f.readings[i].GetReadAt().AsTime(), in.GetStartTime(), in.GetEndTime()) {
			resp.Readings = append(resp.Readings, f.readings[i])
		}
	}
	return resp, nil
}

func (f *fakeInventory) ListDecisions(_ context.Context, in *inventoryv1.ListDecisionsRequest, _ ...grpc.CallOption) (*inventoryv1.ListDecisionsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.farLocked(in.GetSiteId()) != nil {
		return &inventoryv1.ListDecisionsResponse{}, nil
	}
	resp := &inventoryv1.ListDecisionsResponse{}
	for i := len(f.decisions) - 1; i >= 0; i-- {
		if between(f.decisions[i].GetDecidedAt().AsTime(), in.GetStartTime(), in.GetEndTime()) {
			resp.Decisions = append(resp.Decisions, f.decisions[i])
		}
	}
	return resp, nil
}

func (f *fakeInventory) ListSamples(_ context.Context, in *inventoryv1.ListSamplesRequest, _ ...grpc.CallOption) (*inventoryv1.ListSamplesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.farLocked(in.GetSiteId()) != nil {
		return &inventoryv1.ListSamplesResponse{}, nil
	}
	resp := &inventoryv1.ListSamplesResponse{}
	for i := len(f.samples) - 1; i >= 0; i-- {
		if between(f.samples[i].GetRecordedAt().AsTime(), in.GetStartTime(), in.GetEndTime()) {
			resp.Samples = append(resp.Samples, f.samples[i])
		}
	}
	return resp, nil
}

func (f *fakeInventory) ListNodePower(_ context.Context, in *inventoryv1.ListNodePowerRequest, _ ...grpc.CallOption) (*inventoryv1.ListNodePowerResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.farLocked(in.GetSiteId()) != nil {
		return &inventoryv1.ListNodePowerResponse{}, nil
	}
	resp := &inventoryv1.ListNodePowerResponse{}
	for i := len(f.power) - 1; i >= 0; i-- {
		if between(f.power[i].GetRecordedAt().AsTime(), in.GetStartTime(), in.GetEndTime()) {
			resp.Readings = append(resp.Readings, f.power[i])
		}
	}
	return resp, nil
}

func (f *fakeInventory) settingsLocked() []*inventoryv1.Setting {
	return f.settingsOfLocked(f.stored)
}

func (f *fakeInventory) settingsOfLocked(stored map[string]string) []*inventoryv1.Setting {
	keys := map[string]bool{}
	for key := range stored {
		keys[key] = true
	}
	for key := range f.defaults {
		keys[key] = true
	}
	for _, key := range _runSettings {
		keys[key] = true
	}
	described := map[string]*inventoryv1.Setting{}
	for _, st := range f.described {
		described[st.GetKey()] = st
		keys[st.GetKey()] = true
	}
	var out []*inventoryv1.Setting
	for key := range keys {
		st := &inventoryv1.Setting{Key: key, Value: f.defaults[key], DefaultValue: f.defaults[key]}
		if d := described[key]; d != nil {
			st = proto.Clone(d).(*inventoryv1.Setting)
		}
		if v, ok := stored[key]; ok {
			st.Value, st.UpdatedAt = v, timestamppb.New(f.now())
		}
		out = append(out, st)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetKey() < out[j].GetKey() })
	return out
}

func (f *fakeInventory) ListSettings(_ context.Context, in *inventoryv1.ListSettingsRequest, _ ...grpc.CallOption) (*inventoryv1.ListSettingsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if far := f.farLocked(in.GetSiteId()); far != nil {
		return &inventoryv1.ListSettingsResponse{Settings: f.settingsOfLocked(far.stored)}, nil
	}
	return &inventoryv1.ListSettingsResponse{Settings: f.settingsLocked()}, nil
}

func (f *fakeInventory) UpdateSettings(_ context.Context, in *inventoryv1.UpdateSettingsRequest, _ ...grpc.CallOption) (*inventoryv1.UpdateSettingsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.settingsErr != nil {
		return nil, f.settingsErr
	}
	f.calls = append(f.calls, fmt.Sprintf("UpdateSettings=%d", in.GetSiteId()))
	if far := f.farLocked(in.GetSiteId()); far != nil {
		for _, c := range in.GetChanges() {
			if c.GetValue() == "" {
				delete(far.stored, c.GetKey())
			} else {
				far.stored[c.GetKey()] = c.GetValue()
			}
		}
		return &inventoryv1.UpdateSettingsResponse{Settings: f.settingsOfLocked(far.stored)}, nil
	}
	for _, c := range in.GetChanges() {
		if c.GetKey() == _keyHoldLimit {
			f.holds = append(f.holds, c.GetValue())
		}
		if c.GetValue() == "" {
			delete(f.stored, c.GetKey())
		} else {
			f.stored[c.GetKey()] = c.GetValue()
		}
	}
	return &inventoryv1.UpdateSettingsResponse{Settings: f.settingsLocked()}, nil
}

// storedSettings returns the stored settings as "key=value" words, in
// order.
func (f *fakeInventory) storedSettings() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for key, value := range f.stored {
		out = append(out, key+"="+value)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func (f *fakeInventory) CreateRun(_ context.Context, in *inventoryv1.CreateRunRequest, _ ...grpc.CallOption) (*inventoryv1.CreateRunResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "CreateRun")
	if f.runsErr != nil {
		return nil, f.runsErr
	}
	for _, r := range f.runs {
		if r.GetOutcome() == inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING {
			return nil, status.Error(codes.FailedPrecondition, "a run is going")
		}
	}
	run := proto.Clone(in.GetRun()).(*inventoryv1.Run)
	run.Id, run.StartedAt, run.Outcome = f.id(), timestamppb.New(f.now()), inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING
	run.SiteId = f.openLocked().GetId()
	f.runs = append(f.runs, run)
	return &inventoryv1.CreateRunResponse{Run: proto.Clone(run).(*inventoryv1.Run)}, nil
}

func (f *fakeInventory) UpdateRun(_ context.Context, in *inventoryv1.UpdateRunRequest, _ ...grpc.CallOption) (*inventoryv1.UpdateRunResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runsErr != nil {
		return nil, f.runsErr
	}
	for _, run := range f.runs {
		if run.GetId() != in.GetId() {
			continue
		}
		if in.GetFirstSiteTime() != nil {
			run.FirstSiteTime = in.GetFirstSiteTime()
		}
		if in.GetLastSiteTime() != nil {
			run.LastSiteTime = in.GetLastSiteTime()
		}
		if o := in.GetOutcome(); o != inventoryv1.RunOutcome_RUN_OUTCOME_UNSPECIFIED {
			if run.GetOutcome() == inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING && o != run.GetOutcome() {
				run.EndedAt = timestamppb.New(f.now())
			}
			run.Outcome, run.Failure = o, in.GetFailure()
		}
		if in.GetNumbers() != nil {
			run.Numbers = in.GetNumbers()
		}
		if in.GetFullPower() != nil {
			run.FullPower = in.GetFullPower()
		}
		if in.GetBestFixed() != nil {
			run.BestFixed = in.GetBestFixed()
		}
		return &inventoryv1.UpdateRunResponse{Run: proto.Clone(run).(*inventoryv1.Run)}, nil
	}
	return nil, status.Error(codes.NotFound, "no such run")
}

func (f *fakeInventory) ListRuns(_ context.Context, in *inventoryv1.ListRunsRequest, _ ...grpc.CallOption) (*inventoryv1.ListRunsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runsErr != nil {
		return nil, f.runsErr
	}
	resp := &inventoryv1.ListRunsResponse{}
	open := f.openLocked().GetId()
	for i := len(f.runs) - 1; i >= 0; i-- {
		ok := len(in.GetOutcomes()) == 0
		for _, o := range in.GetOutcomes() {
			ok = ok || o == f.runs[i].GetOutcome()
		}
		// A run of no site is the open site's.
		if id := f.runs[i].GetSiteId(); in.GetSiteId() != 0 && id != in.GetSiteId() && (id != 0 || in.GetSiteId() != open) {
			ok = false
		}
		if ok && (in.GetPageSize() == 0 || len(resp.GetRuns()) < int(in.GetPageSize())) {
			resp.Runs = append(resp.Runs, proto.Clone(f.runs[i]).(*inventoryv1.Run))
		}
	}
	return resp, nil
}

func (f *fakeInventory) SaveTrace(_ context.Context, in *inventoryv1.SaveTraceRequest, _ ...grpc.CallOption) (*inventoryv1.SaveTraceResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tracesErr != nil {
		return nil, f.tracesErr
	}
	t := proto.Clone(in.GetTrace()).(*inventoryv1.SavedTrace)
	t.Id, t.SavedAt, t.SizeBytes = f.id(), timestamppb.New(f.now()), int64(len(t.GetContent()))
	f.traces = append(f.traces, t)
	return &inventoryv1.SaveTraceResponse{Trace: &inventoryv1.SavedTrace{Id: t.Id, Name: t.Name, SavedAt: t.SavedAt, SizeBytes: t.SizeBytes}}, nil
}

func (f *fakeInventory) ListTraces(context.Context, *inventoryv1.ListTracesRequest, ...grpc.CallOption) (*inventoryv1.ListTracesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.tracesErr != nil {
		return nil, f.tracesErr
	}
	resp := &inventoryv1.ListTracesResponse{}
	for _, t := range f.traces {
		resp.Traces = append(resp.Traces, &inventoryv1.SavedTrace{Id: t.Id, Name: t.Name, SavedAt: t.SavedAt, SizeBytes: t.SizeBytes})
	}
	return resp, nil
}

func (f *fakeInventory) GetTrace(_ context.Context, in *inventoryv1.GetTraceRequest, _ ...grpc.CallOption) (*inventoryv1.GetTraceResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gets++
	if f.tracesErr != nil {
		return nil, f.tracesErr
	}
	for _, t := range f.traces {
		if t.GetId() == in.GetId() {
			return &inventoryv1.GetTraceResponse{Trace: proto.Clone(t).(*inventoryv1.SavedTrace)}, nil
		}
	}
	return nil, status.Error(codes.NotFound, "no such saved trace")
}

func (f *fakeInventory) EnsureSiteToken(_ context.Context, in *inventoryv1.EnsureSiteTokenRequest, _ ...grpc.CallOption) (*inventoryv1.EnsureSiteTokenResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensures++
	if f.tokenErr != nil {
		return nil, f.tokenErr
	}
	far := f.farLocked(in.GetSiteId())
	if far == nil && in.GetKind() == inventoryv1.SiteTokenKind_SITE_TOKEN_KIND_CAP {
		// The data site's cap token is kept beside its own.
		if f.far == nil {
			f.far = map[int64]*farSite{}
		}
		if f.far[-1] == nil {
			f.far[-1] = &farSite{tokens: map[inventoryv1.SiteTokenKind]*inventoryv1.SiteToken{}}
		}
		far = f.far[-1]
	}
	if far != nil {
		made := far.tokens[in.GetKind()] == nil
		if made {
			far.tokens[in.GetKind()] = &inventoryv1.SiteToken{Nonce: in.GetNonce(), TokenHash: in.GetTokenHash(), CreatedAt: timestamppb.New(f.now())}
		}
		return &inventoryv1.EnsureSiteTokenResponse{Token: proto.Clone(far.tokens[in.GetKind()]).(*inventoryv1.SiteToken), Created: made}, nil
	}
	created := f.siteToken == nil
	if created {
		f.siteToken = &inventoryv1.SiteToken{Nonce: in.GetNonce(), TokenHash: in.GetTokenHash(), CreatedAt: timestamppb.New(f.now())}
	}
	return &inventoryv1.EnsureSiteTokenResponse{Token: proto.Clone(f.siteToken).(*inventoryv1.SiteToken), Created: created}, nil
}

// goingLocked reports whether a run is going.
func (f *fakeInventory) goingLocked() bool {
	for _, run := range f.runs {
		if run.GetOutcome() == inventoryv1.RunOutcome_RUN_OUTCOME_RUNNING {
			return true
		}
	}
	return false
}

// siteStoredLocked returns the stored settings of the open site.
func (f *fakeInventory) siteStoredLocked() map[string]string {
	out := map[string]string{}
	for key, value := range f.stored {
		if strings.HasPrefix(key, "site.") {
			out[key] = value
		}
	}
	return out
}

// openLocked returns the open site, nil with none. Stored settings of a
// site that belong to no site become the first site, as a real inventory
// manager does; the runs of no site are the open site's.
func (f *fakeInventory) openLocked() *inventoryv1.Site {
	for _, st := range f.sites {
		if st.GetOpen() {
			return st
		}
	}
	if f.dataSite != 0 || len(f.siteStoredLocked()) == 0 {
		return nil
	}
	st := &inventoryv1.Site{Id: f.id(), Open: true, CreatedAt: timestamppb.New(f.now())}
	f.sites = append(f.sites, st)
	return st
}

// parkLocked keeps the open site's settings aside.
func (f *fakeInventory) parkLocked() {
	open := f.openLocked()
	if open == nil {
		return
	}
	open.Open, open.Settings = false, f.siteStoredLocked()
	for key := range open.Settings {
		delete(f.stored, key)
	}
}

// siteLocked is a copy of a site as ListSites returns it.
func (f *fakeInventory) siteLocked(st *inventoryv1.Site) *inventoryv1.Site {
	out := proto.Clone(st).(*inventoryv1.Site)
	switch {
	case st.GetReal() && st.GetId() == f.dataSite, out.GetOpen() && f.dataSite == 0:
		out.Settings = f.siteStoredLocked()
	case st.GetReal():
		out.Settings = map[string]string{}
		for key, value := range f.farLocked(st.GetId()).stored {
			if strings.HasPrefix(key, "site.") {
				out.Settings[key] = value
			}
		}
	case out.GetOpen():
		// The open simulated site while a real site is the data site.
		out.Settings = map[string]string{}
		for key, value := range f.farLocked(0).stored {
			if strings.HasPrefix(key, "site.") {
				out.Settings[key] = value
			}
		}
	}
	for i := len(f.runs) - 1; i >= 0 && out.LastRun == nil; i-- {
		if id := f.runs[i].GetSiteId(); id == st.GetId() || (id == 0 && st.GetOpen()) {
			out.LastRun = proto.Clone(f.runs[i]).(*inventoryv1.Run)
		}
	}
	return out
}

func (f *fakeInventory) ListSites(context.Context, *inventoryv1.ListSitesRequest, ...grpc.CallOption) (*inventoryv1.ListSitesResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sitesErr != nil {
		return nil, f.sitesErr
	}
	f.openLocked()
	resp := &inventoryv1.ListSitesResponse{}
	for _, st := range f.sites {
		resp.Sites = append(resp.Sites, f.siteLocked(st))
	}
	return resp, nil
}

// limitsSetLocked reports whether limits are being set on real GPUs.
func (f *fakeInventory) limitsSetLocked(site int64) bool {
	stored, nodes := f.stored, []*inventoryv1.Node(nil)
	if far := f.farLocked(site); far != nil {
		stored, nodes = far.stored, far.nodes
	} else {
		f.fakeNodes.mu.Lock()
		nodes = f.nodes
		f.fakeNodes.mu.Unlock()
	}
	if stored[_keyLimitMode] != _limitAutonomous {
		return false
	}
	for _, n := range nodes {
		if !n.GetInfo().GetSimulatedPower() {
			return true
		}
	}
	return false
}

func (f *fakeInventory) CreateSite(_ context.Context, in *inventoryv1.CreateSiteRequest, _ ...grpc.CallOption) (*inventoryv1.CreateSiteResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.sitesErr != nil:
		return nil, f.sitesErr
	case in.GetSource() == _sourceLive:
		// A real site: it is made beside every other and is never the
		// open one.
		st := &inventoryv1.Site{Id: f.id(), Real: true, CreatedAt: timestamppb.New(f.now())}
		f.sites = append(f.sites, st)
		f.farLocked(st.GetId()).stored[_keySiteSource] = _sourceLive
		f.calls = append(f.calls, fmt.Sprintf("CreateSite=%d", st.GetId()))
		return &inventoryv1.CreateSiteResponse{Site: f.siteLocked(st)}, nil
	case f.goingLocked():
		return nil, status.Error(codes.FailedPrecondition, "a replay run is going")
	}
	f.calls = append(f.calls, "CreateSite")
	if f.dataSite != 0 {
		// The simulated side's settings are kept aside.
		for _, st := range f.sites {
			if st.GetOpen() {
				st.Open, st.Settings = false, map[string]string{}
				for key, value := range f.farLocked(0).stored {
					if strings.HasPrefix(key, "site.") {
						st.Settings[key] = value
						delete(f.farLocked(0).stored, key)
					}
				}
			}
		}
		st := &inventoryv1.Site{Id: f.id(), Open: true, CreatedAt: timestamppb.New(f.now())}
		f.sites = append(f.sites, st)
		if in.GetSource() != "" {
			f.farLocked(0).stored[_keySiteSource] = in.GetSource()
		}
		return &inventoryv1.CreateSiteResponse{Site: f.siteLocked(st)}, nil
	}
	f.parkLocked()
	st := &inventoryv1.Site{Id: f.id(), Open: true, CreatedAt: timestamppb.New(f.now())}
	f.sites = append(f.sites, st)
	if in.GetSource() != "" {
		f.stored[_keySiteSource] = in.GetSource()
	}
	return &inventoryv1.CreateSiteResponse{Site: f.siteLocked(st)}, nil
}

func (f *fakeInventory) OpenSite(_ context.Context, in *inventoryv1.OpenSiteRequest, _ ...grpc.CallOption) (*inventoryv1.OpenSiteResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.sitesErr != nil:
		return nil, f.sitesErr
	case f.goingLocked():
		return nil, status.Error(codes.FailedPrecondition, "a replay run is going")
	}
	f.calls = append(f.calls, fmt.Sprintf("OpenSite=%d", in.GetSiteId()))
	f.openLocked()
	for _, st := range f.sites {
		if st.GetId() != in.GetSiteId() {
			continue
		}
		if !st.GetOpen() {
			f.parkLocked()
			for key, value := range st.GetSettings() {
				f.stored[key] = value
			}
			st.Open, st.Settings = true, nil
		}
		return &inventoryv1.OpenSiteResponse{Site: f.siteLocked(st)}, nil
	}
	return nil, status.Error(codes.NotFound, "no such site")
}

func (f *fakeInventory) DeleteSite(_ context.Context, in *inventoryv1.DeleteSiteRequest, _ ...grpc.CallOption) (*inventoryv1.DeleteSiteResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.settingsErr != nil:
		return nil, f.settingsErr
	}
	f.calls = append(f.calls, fmt.Sprintf("DeleteSite=%d", in.GetSiteId()))
	for i, st := range f.sites {
		if !st.GetReal() || st.GetId() != in.GetSiteId() {
			continue
		}
		// A real site: a replay does not hold it, limits being set do.
		if f.limitsSetLocked(st.GetId()) {
			return nil, status.Error(codes.FailedPrecondition, "limits are being set on real GPUs")
		}
		if far := f.farLocked(st.GetId()); far != nil {
			delete(f.far, st.GetId())
		} else {
			f.stored = map[string]string{}
			f.set(nil, nil)
		}
		f.sites = append(f.sites[:i:i], f.sites[i+1:]...)
		return &inventoryv1.DeleteSiteResponse{}, nil
	}
	if f.goingLocked() {
		return nil, status.Error(codes.FailedPrecondition, "a replay run is going")
	}
	open := f.openLocked()
	resp := &inventoryv1.DeleteSiteResponse{}
	for i, st := range f.sites {
		if st.GetId() != in.GetSiteId() && (in.GetSiteId() != 0 || st != open) {
			continue
		}
		if st.GetOpen() {
			for key := range f.siteStoredLocked() {
				delete(f.stored, key)
				resp.SettingsRemoved++
			}
		}
		var kept []*inventoryv1.Run
		for _, run := range f.runs {
			if id := run.GetSiteId(); id == st.GetId() || (id == 0 && st.GetOpen()) {
				resp.RunsRemoved++
				continue
			}
			kept = append(kept, run)
		}
		f.runs = kept
		f.sites = append(f.sites[:i:i], f.sites[i+1:]...)
		return resp, nil
	}
	if in.GetSiteId() != 0 {
		return nil, status.Error(codes.NotFound, "no such site")
	}
	return resp, nil
}

// lastRun returns the newest run stored.
func (f *fakeInventory) lastRun() *inventoryv1.Run {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.runs) == 0 {
		return nil
	}
	return proto.Clone(f.runs[len(f.runs)-1]).(*inventoryv1.Run)
}

// tick is what one tick of the site controller and one report of each
// agent leave in the inventory.
type tick struct {
	site      time.Time
	pvW       float64
	loadW     float64
	chargePct float64
	rule      string
	nightNeed float64
	dark      bool
	// limitW is the limit of every GPU, or with firmW set that of the
	// flexible ones.
	limitW, firmW int64
	// meter makes the reading one of a meter on a grid connection, with
	// otherW the other load and ceilingW the connection limit: zero for
	// a site with none stored.
	meter            bool
	otherW, ceilingW float64
	// outsideID and outsideW are the budget from outside in force: zero
	// for none.
	outsideID int64
	outsideW  float64
	// err is why the read failed: the reading then has no numbers.
	err string
}

// record stores a tick: a supply reading, and a sample of every GPU that
// draws what its limit allows.
func (f *fakeInventory) record(tk tick) {
	nodes, _ := f.ListNodes(context.Background(), nil)
	f.mu.Lock()
	defer f.mu.Unlock()
	now := timestamppb.New(f.now())
	state := inventoryv1.BatteryState_BATTERY_STATE_DISCHARGING
	if tk.dark {
		state, tk.loadW = inventoryv1.BatteryState_BATTERY_STATE_EMPTY, 0
	}
	r := &inventoryv1.SupplyReading{
		Id: f.id(), ReadAt: now, RecordedAt: now, SiteTime: timestamppb.New(tk.site),
		PvMw: int64(tk.pvW * 1000), LoadMw: int64(tk.loadW * 1000), MinSocPct: tk.chargePct, BudgetRule: tk.rule,
		Inverters: []*inventoryv1.InverterReading{{Inverter: "inv-1", BatteryState: state}},
	}
	if tk.err != "" {
		r.Error, r.PvMw, r.LoadMw, r.MinSocPct, r.Inverters = tk.err, 0, 0, 0, nil
	}
	if tk.nightNeed > 0 {
		r.NightNeedWh = &tk.nightNeed
	}
	if tk.outsideID != 0 {
		mw := int64(tk.outsideW * 1000)
		r.OutsideBudgetId, r.OutsideBudgetMw = &tk.outsideID, &mw
	}
	if tk.meter {
		// A meter has no inverters, and its site no charge.
		other := int64(tk.otherW * 1000)
		r.Inverters, r.PvMw, r.LoadMw, r.MinSocPct, r.OtherLoadMw = nil, 0, 0, 0, &other
		if tk.ceilingW > 0 {
			ceiling := int64(tk.ceilingW * 1000)
			left := max(ceiling-other, 0)
			r.ConnectionLimitMw, r.AvailableNowMw, r.BudgetMw = &ceiling, left, &left
		}
	}
	f.readings = append(f.readings, r)
	for _, n := range nodes.GetNodes() {
		if tk.meter {
			f.power = append(f.power, &inventoryv1.NodePowerRecord{
				Id: f.id(), NodeName: n.GetInfo().GetName(), ReadAt: now, RecordedAt: now,
				BasePowerMw: n.GetInfo().GetBasePowerMw(),
			})
		}
		for _, g := range n.GetGpus() {
			limit := tk.limitW * 1000
			if tk.firmW > 0 && g.GetSample().GetWorkloadClass() == inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM {
				limit = tk.firmW * 1000
			}
			f.samples = append(f.samples, &inventoryv1.GpuSampleRecord{
				Id: f.id(), NodeName: n.GetInfo().GetName(), GpuUuid: g.GetInfo().GetUuid(), SampledAt: now, RecordedAt: now,
				PowerDrawMw: limit, EnforcedLimitMw: limit, WorkloadClass: g.GetSample().GetWorkloadClass(),
				UtilizationPct: g.GetSample().GetUtilizationPct(),
				PodNamespace:   g.GetSample().GetPodNamespace(), PodName: g.GetSample().GetPodName(),
			})
		}
	}
}

// The fake simulator's traces: a clear day whose sun follows half a sine
// from 06:00 to 18:00, in 5-minute rows, and a run of two days of it.
const (
	_testDay    = "clear.csv"
	_testRun    = "clear-two-days.csv"
	_testStep   = 300
	_testDate   = "2001-06-10"
	_testClock  = "+03:00"
	_testSource = "Made for the tests"
	// _testSourceURL is the page the one-day test trace says it is from.
	_testSourceURL = "https://example.org/dataset"
	_testRunHalf   = 50
)

// testFraction is the test day's share of the solar peak at a time of
// day in seconds.
func testFraction(secs int) float64 {
	if secs <= 6*3600 || secs >= 18*3600 {
		return 0
	}
	return math.Sin(math.Pi * float64(secs-6*3600) / (12 * 3600))
}

// The fake simulator's recorded days of other load: hourly rows, a
// quarter of the peak at night, half of it from 08:00 and all of it from
// 18:00 to 20:00. The date is a Tuesday.
const (
	_testLoadDay    = "load-flats-day.csv"
	_testLoadWeek   = "load-flats-week.csv"
	_testLoadDate   = "2019-03-05"
	_testLoadSource = "A meter, made for the tests"
)

// testLoadFraction is the test load's share of its peak in an hour of the
// day.
func testLoadFraction(hour int) float64 {
	switch {
	case hour >= 18 && hour < 20:
		return 1
	case hour >= 8 && hour < 18:
		return 0.5
	}
	return 0.25
}

// testLoadHours is the test load's day as hours at its peak.
func testLoadHours() float64 {
	var sum float64
	for h := range 24 {
		sum += testLoadFraction(h)
	}
	return sum
}

// loadTime is a time of day on day n, from 1, of the test load's days.
func loadTime(n int, hhmm string) time.Time {
	at, err := time.Parse("2006-01-02 15:04 -07:00", _testLoadDate+" "+hhmm+" +01:00")
	if err != nil {
		panic(err)
	}
	return at.AddDate(0, 0, n-1)
}

// fakeSim is the simulator as the console calls it.
type fakeSim struct {
	mu sync.Mutex
	// down makes every call fail.
	down bool
	// refuseReplay makes POST /replay fail.
	refuseReplay bool
	// replay is the body of the last POST /replay while its replay runs,
	// nil while the scenarios are served.
	replay         *simReplay
	starts, stops  int
	siteTime       time.Time
	pvW, chargePct float64
	// pvPeakW is the site's solar peak.
	pvPeakW float64
	// holds is the bodies of the POST /hold calls. holdDown makes the
	// route fail, and noBest makes it find no best fixed limit.
	holds            []simHold
	holdDown, noBest bool
	// more is traces listed after the fake's own, and series the
	// fractions of traces by name, for a trace the fake does not make
	// up itself.
	more   []map[string]any
	series map[string][]float64
	// onlyMore leaves the fake's own traces out of the list.
	onlyMore bool
}

// The fake simulator's answers to POST /hold: what a given limit gives,
// and the best fixed limit.
const (
	_holdFullDarkHours = 6.5
	_holdFullWh        = 30000.0
	_holdBestW         = 150.0
	_holdBestWh        = 12000.0
)

func (f *fakeSim) set(change func(*fakeSim)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change(f)
}

func (f *fakeSim) get() fakeSim {
	f.mu.Lock()
	defer f.mu.Unlock()
	return fakeSim{replay: f.replay, starts: f.starts, stops: f.stops, holds: append([]simHold(nil), f.holds...)}
}

func (f *fakeSim) traces() []map[string]any {
	if f.onlyMore {
		return f.more
	}
	fields := func(extra map[string]string) map[string]string {
		out := map[string]string{
			"source": _testSource, "date": _testDate, "clock": _testClock, "step_seconds": strconv.Itoa(_testStep),
			"peak_mw": "50", "region": "North", "place": "the north", "kind": "recorded",
		}
		for k, v := range extra {
			out[k] = v
		}
		return out
	}
	var hours float64
	for secs := 0; secs < _daySeconds; secs += _testStep {
		hours += testFraction(secs) * _testStep / 3600
	}
	facts := map[string]any{
		"full_output_hours": hours, "first_output_seconds": 6*3600 + _testStep, "last_output_seconds": 18 * 3600,
		"highest_fraction": 1.0,
	}
	// Recorded days of other load: hourly, of two uses, and a week.
	load := func(name, title, use string, days int, url string) map[string]any {
		lf := map[string]any{"full_output_hours": testLoadHours(), "first_output_seconds": 0, "last_output_seconds": _daySeconds, "highest_fraction": 1.0}
		each := make([]map[string]any, days)
		for i := range each {
			each[i] = lf
		}
		fl := map[string]string{
			"source": _testLoadSource, "name": title, "use": use, "place": "a town", "kind": "recorded",
			"date": _testLoadDate, "clock": "+01:00", "step_seconds": "3600", "peak_w": "21000",
			"caption": "Meter of " + use + ", a town", "licence": "CC0",
		}
		if url != "" {
			fl["source_url"] = url
		}
		if days > 1 {
			fl["days"] = strconv.Itoa(days)
		}
		return map[string]any{"name": name, "load": true, "facts": lf, "days": each, "fields": fl}
	}
	return append([]map[string]any{
		load(_testLoadDay, "A typical weekday", "apartment charging", 1, _testSourceURL),
		load(_testLoadWeek, "A typical week", "apartment charging", 7, ""),
		load("load-office.csv", "The busiest day", "office building", 1, ""),
		{"name": "broken.csv", "error": "no header line"},
		{"name": _testRun, "facts": facts, "fields": fields(map[string]string{
			"name": "Clear day, then a dull day", "days": "2", "day_scale_pct": fmt.Sprintf("100, %d, 100", _testRunHalf), "kind": "scaled",
		})},
		{"name": _testDay, "facts": facts, "fields": fields(map[string]string{"name": "Clear day", "source_url": _testSourceURL})},
		// No "# region" line: a test file, which the pages do not list.
		{"name": "unlisted.csv", "facts": facts, "fields": map[string]string{
			"source": _testSource, "date": _testDate, "clock": _testClock, "step_seconds": strconv.Itoa(_testStep), "peak_mw": "50",
		}},
	}, f.more...)
}

// handler serves the simulator's routes the console calls.
func (f *fakeSim) handler() http.Handler {
	mux := http.NewServeMux()
	write := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		if f.replay == nil {
			write(w, map[string]any{"running": false, "scenario": "midday_surplus"})
			return
		}
		kind := f.replay.Kind
		if kind == "" {
			kind = _kindSolar
		}
		write(w, map[string]any{
			"running": true, "site_time": f.siteTime, "pv_available_w": f.pvW, "charge_pct": f.chargePct,
			"speed": f.replay.Speed, "trace": map[string]string{"name": f.replay.name()}, "kind": kind,
		})
	})
	mux.HandleFunc("GET /traces", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{"traces": f.traces()})
	})
	mux.HandleFunc("GET /traces/{name}/series", func(w http.ResponseWriter, r *http.Request) {
		points, _ := strconv.Atoi(r.URL.Query().Get("points"))
		if fractions, ok := f.series[r.PathValue("name")]; ok {
			write(w, map[string]any{"name": r.PathValue("name"), "points": len(fractions), "fractions": fractions})
			return
		}
		if name := r.PathValue("name"); strings.HasPrefix(name, "load-") {
			// A day of other load at its hourly rows.
			fractions := make([]float64, points)
			for i := range fractions {
				fractions[i] = testLoadFraction(i % 24)
			}
			write(w, map[string]any{"name": name, "points": points, "fractions": fractions})
			return
		}
		if points != _daySeconds/_testStep {
			http.Error(w, `{"error": "the fake gives a day at its rows only"}`, http.StatusBadRequest)
			return
		}
		fractions := make([]float64, points)
		for i := range fractions {
			fractions[i] = testFraction(i * _testStep)
		}
		write(w, map[string]any{"name": r.PathValue("name"), "points": points, "fractions": fractions})
	})
	mux.HandleFunc("GET /site", func(w http.ResponseWriter, _ *http.Request) {
		write(w, map[string]any{
			"rated_ac_w": 5000, "pv_peak_w": f.pvPeakW,
			"battery": map[string]any{"capacity_wh": 20000, "reserve_pct": 15, "start_soc_pct": 100, "restart_margin_pct": 5},
		})
	})
	mux.HandleFunc("POST /replay", func(w http.ResponseWriter, r *http.Request) {
		if f.refuseReplay {
			http.Error(w, `{"error": "the trace could not be read"}`, http.StatusBadRequest)
			return
		}
		var body simReplay
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.replay, f.starts = &body, f.starts+1
		write(w, map[string]any{"running": true})
	})
	mux.HandleFunc("POST /hold", func(w http.ResponseWriter, r *http.Request) {
		if f.holdDown {
			http.Error(w, `{"error": "busy"}`, http.StatusServiceUnavailable)
			return
		}
		var body simHold
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		f.holds = append(f.holds, body)
		hours := 24 * body.Days
		switch {
		case body.LimitW != nil:
			write(w, map[string]any{
				"found": true, "limit_w": *body.LimitW, "best": false, "hours": hours,
				"dark_hours": _holdFullDarkHours, "gpu_energy_wh": _holdFullWh, "lowest_charge_pct": 15,
			})
		case f.noBest:
			write(w, map[string]any{"found": false, "best": true, "reason": "no fixed limit keeps the site up"})
		default:
			write(w, map[string]any{
				"found": true, "limit_w": _holdBestW, "best": true, "hours": hours,
				"dark_hours": 0, "gpu_energy_wh": _holdBestWh, "lowest_charge_pct": 24,
			})
		}
	})
	mux.HandleFunc("POST /replay/stop", func(w http.ResponseWriter, _ *http.Request) {
		f.replay, f.stops = nil, f.stops+1
		write(w, map[string]any{"running": false})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.down {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
