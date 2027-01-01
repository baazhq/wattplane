// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) 2026 Adheip Singh Sadhrao and Sadhrao Software Consulting

package inventory

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/site"
)

var _ Store = (*Client)(nil)

// Client is the Store one loop of the site controller runs on: the
// inventory manager's ControlService, called over gRPC, for one site.
type Client struct {
	control   inventoryv1.ControlServiceClient
	inverters []string
	// site is the real site the calls name, zero for the simulated side.
	site int64
}

// NewClient returns a Store that calls control for the simulated side.
// inverters names the inverters of a supply reading, in the order the
// controller reads them; one with no name is named by its position.
func NewClient(control inventoryv1.ControlServiceClient, inverters []string) *Client {
	return &Client{control: control, inverters: append([]string(nil), inverters...)}
}

// ForSite returns a Store like c whose calls name the real site id, or
// the simulated side for zero.
func (c *Client) ForSite(id int64) *Client {
	return &Client{control: c.control, inverters: c.inverters, site: id}
}

// Site returns the id of the real site the calls are for, or zero for the
// simulated side.
func (c *Client) Site() int64 {
	return c.site
}

// RealSites returns the ids of the real sites, the one made first first.
func (c *Client) RealSites(ctx context.Context) ([]int64, error) {
	resp, err := c.control.ListControlledSites(ctx, &inventoryv1.ListControlledSitesRequest{})
	if err != nil {
		return nil, fmt.Errorf("list the real sites: %w", err)
	}
	return resp.GetSiteIds(), nil
}

// RecordSupply implements Store.
func (c *Client) RecordSupply(ctx context.Context, at time.Time, supply site.Supply, budget *Budget, outside *OutsideBudget, readErr error) (int64, error) {
	reading := &inventoryv1.SupplyReading{ReadAt: timestamppb.New(at)}
	if outside != nil {
		reading.OutsideBudgetId = &outside.ID
		reading.OutsideBudgetMw = &outside.BudgetMW
	}
	if readErr != nil {
		reading.Error = readErr.Error()
	} else {
		reading.AvailableNowMw = supply.AvailableNowMW
		reading.PvMw = supply.PVMW
		reading.BatteryMw = supply.BatteryMW
		reading.LoadMw = supply.LoadMW
		reading.RatedAcMw = supply.RatedACMW
		reading.MaxDischargeMw = supply.MaxDischargeMW
		reading.MinSocPct = finite(supply.MinSoCPct)
		reading.MaxReservePct = finite(supply.MaxReservePct)
		if !supply.SiteTime.IsZero() {
			reading.SiteTime = timestamppb.New(supply.SiteTime)
		}
		if budget != nil {
			reading.BudgetRule = budget.Rule
			switch {
			case budget.Rule == RuleHeld || budget.Rule == RuleOutsideMissing || budget.Rule == RuleConnectionLimitMissing:
			case budget.Rule == RuleOutside && budget.SiteRule == "", supply.Meter:
				// The battery is not paced, or there is none: only the
				// budget itself.
				reading.BudgetMw = &budget.BudgetMW
			default:
				reading.UsableWh = &budget.UsableWh
				reading.BatteryShareMw = &budget.BatteryShareMW
				reading.BudgetMw = &budget.BudgetMW
				reading.NightNeedWh = budget.NightNeedWh
			}
		}
		if supply.Meter {
			reading.OtherLoadMw = &supply.OtherLoadMW
			if supply.ConnectionLimitMW > 0 {
				reading.ConnectionLimitMw = &supply.ConnectionLimitMW
			}
		}
		for i, r := range supply.Inverters {
			if r.Meter {
				// A meter is no inverter: its number is the reading's
				// other_load_mw.
				continue
			}
			inv := &inventoryv1.InverterReading{
				Inverter:       c.inverterName(i, r.Name),
				BatteryState:   inventoryv1.BatteryState(r.BatteryState),
				PvMw:           wattsToMW(r.PVW),
				BatteryMw:      wattsToMW(r.BatteryW),
				LoadMw:         wattsToMW(r.LoadW),
				SocPct:         finite(r.SoCPct),
				ReservePct:     finite(r.ReservePct),
				RatedAcMw:      wattsToMW(r.RatedACW),
				CapacityWh:     finite(r.CapacityWh),
				MaxChargeMw:    wattsToMW(r.MaxChargeW),
				MaxDischargeMw: wattsToMW(r.MaxDischargeW),
			}
			if !r.Time.IsZero() {
				inv.ReadAt = timestamppb.New(r.Time)
			}
			if !r.SiteTime.IsZero() {
				inv.SiteTime = timestamppb.New(r.SiteTime)
			}
			reading.Inverters = append(reading.Inverters, inv)
		}
	}

	resp, err := c.control.RecordSupplyReading(ctx, &inventoryv1.RecordSupplyReadingRequest{Reading: reading, SiteId: c.Site()})
	if err != nil {
		return 0, err
	}
	return resp.GetSupplyReadingId(), nil
}

func (c *Client) inverterName(i int, own string) string {
	if own != "" {
		// The reading names itself: it is of no device of the config file.
		return own
	}
	if i < len(c.inverters) && c.inverters[i] != "" {
		return c.inverters[i]
	}
	return "inverter-" + strconv.Itoa(i)
}

// Snapshot implements Store.
func (c *Client) Snapshot(ctx context.Context) (ClusterSnapshot, error) {
	resp, err := c.control.GetClusterSnapshot(ctx, &inventoryv1.GetClusterSnapshotRequest{SiteId: c.site})
	if err != nil {
		return ClusterSnapshot{}, err
	}

	snap := ClusterSnapshot{
		CapturedAt: resp.GetCapturedAt().AsTime(),
		Nodes:      make([]Node, len(resp.GetNodes())),
		Settings:   settingsOf(resp.GetSettings()),
	}
	if b := resp.GetOutsideBudget(); b != nil {
		snap.OutsideBudget = &OutsideBudget{
			ID:         b.GetId(),
			BudgetMW:   b.GetBudgetMw(),
			ReceivedAt: b.GetReceivedAt().AsTime(),
			ValidUntil: b.GetValidUntil().AsTime(),
			Source:     b.GetSource(),
		}
	}
	for i, n := range resp.GetNodes() {
		info := n.GetInfo()
		node := Node{
			Cluster:     info.GetCluster(),
			Name:        info.GetName(),
			Status:      NodeLive,
			LastSeen:    n.GetLastSeenAt().AsTime(),
			BasePowerMW: info.GetBasePowerMw(),
			GPUs:        make([]GPU, len(n.GetGpus())),
		}
		// A status this controller does not know is not "live": a node is
		// given power to spend only when the inventory says it reports.
		if n.GetStatus() != inventoryv1.NodeStatus_NODE_STATUS_LIVE {
			node.Status = NodeStale
		}
		for j, g := range n.GetGpus() {
			gi, sample := g.GetInfo(), g.GetSample()
			node.GPUs[j] = GPU{
				UUID:            gi.GetUuid(),
				Model:           gi.GetModel(),
				PCIBusID:        gi.GetPciBusId(),
				MinLimitMW:      gi.GetMinLimitMw(),
				MaxLimitMW:      gi.GetMaxLimitMw(),
				DefaultLimitMW:  gi.GetDefaultLimitMw(),
				SafeLimitMW:     gi.GetSafeLimitMw(),
				SlowdownTempC:   int(gi.GetSlowdownTempC()),
				EnforcedLimitMW: sample.GetEnforcedLimitMw(),
				DesiredLimitMW:  g.GetDesiredLimitMw(),
				PowerDrawMW:     sample.GetPowerDrawMw(),
				GPUTempC:        int(sample.GetGpuTempC()),
				MemTempC:        int(sample.GetMemTempC()),
				UtilizationPct:  sample.GetUtilizationPct(),
				EnergyMJ:        sample.GetEnergyMj(),
				Class:           classOf(sample.GetWorkloadClass()),
				Namespace:       sample.GetPodNamespace(),
				Pod:             sample.GetPodName(),
			}
		}
		snap.Nodes[i] = node
	}
	return snap, nil
}

// protoClass turns the controller's workload class into the API's.
func protoClass(c Class) inventoryv1.WorkloadClass {
	switch c {
	case ClassFirm:
		return inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
	case ClassFlexible:
		return inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
	}
	return inventoryv1.WorkloadClass_WORKLOAD_CLASS_UNSPECIFIED
}

// classOf turns the API's workload class into the controller's. A class
// this controller does not know counts as none reported.
func classOf(c inventoryv1.WorkloadClass) Class {
	switch c {
	case inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM:
		return ClassFirm
	case inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE:
		return ClassFlexible
	default:
		return ""
	}
}

func settingsOf(s *inventoryv1.ControllerSettings) Settings {
	out := Settings{SafeLimitMW: s.GetSafeLimitMw()}
	if d := s.GetPollInterval(); d != nil {
		out.PollInterval = d.AsDuration()
	}
	if d := s.GetSupplyStaleAfter(); d != nil {
		out.SupplyStaleAfter = d.AsDuration()
	}
	if d := s.GetInverterTimeout(); d != nil {
		out.InverterTimeout = d.AsDuration()
	}
	if d := s.GetRaiseCooldown(); d != nil {
		v := d.AsDuration()
		out.RaiseCooldown = &v
	}
	if s != nil {
		out.MarginMW = s.MarginMw
		out.MinRaiseMW = s.MinRaiseMw
		out.BatteryUntil = s.GetBatteryUntil()
		out.HoldLimitMW = s.HoldLimitMw
		out.ReserveMarginPct = s.ReserveMarginPct
		out.ReadyBy = s.GetReadyBy()
		out.NightAllowancePct = s.NightAllowancePct
		out.IdleRelease = s.IdleRelease
		out.IdleBelowPct = s.IdleBelowPct
		out.OutsideBudgetRequired = s.OutsideBudgetRequired
		out.ConnectionLimitMW = s.ConnectionLimitMw
		out.SiteSource = s.GetSiteSource()
		out.SitePlace = s.GetSitePlace()
		out.SiteRatedACMW = s.SiteRatedAcMw
		out.SiteBatteryReservePct = s.SiteBatteryReservePct
		out.SiteBatteryCapacityWh = s.SiteBatteryCapacityWh
		out.SiteBatteryMaxDischargeMW = s.SiteBatteryMaxDischargeMw
		out.SiteEvccURL = s.GetSiteEvccUrl()
		out.SiteTimeZone = s.GetSiteTimeZone()
	}
	if d := s.GetIdleAfter(); d != nil {
		v := d.AsDuration()
		out.IdleAfter = &v
	}
	return out
}

// RecordDecisions implements Store.
func (c *Client) RecordDecisions(ctx context.Context, readingID int64, decisions []Decision) error {
	if len(decisions) == 0 {
		return nil
	}
	req := &inventoryv1.RecordDecisionsRequest{Decisions: make([]*inventoryv1.Decision, len(decisions)), SiteId: c.Site()}
	for i, d := range decisions {
		req.Decisions[i] = &inventoryv1.Decision{
			DecidedAt:       timestamppb.New(d.Time),
			Cluster:         d.Cluster,
			NodeName:        d.Node,
			GpuUuid:         d.GPUUUID,
			OldLimitMw:      d.OldLimitMW,
			NewLimitMw:      d.NewLimitMW,
			Reason:          d.Reason,
			AvailableSiteMw: d.AvailableSiteMW,
			Stale:           d.Stale,
			SupplyReadingId: readingID,
			WorkloadClass:   protoClass(d.Class),
		}
	}
	_, err := c.control.RecordDecisions(ctx, req)
	return err
}

func wattsToMW(w float64) int64 {
	if math.IsNaN(w) || math.IsInf(w, 0) {
		return 0
	}
	return int64(math.Round(w * 1000))
}

// finite returns v, or zero for a value an inverter reported as not a
// number: the inventory manager turns such a reading down, and a reading
// that is turned down renews no limits.
func finite(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// ReportRunningSettings implements RunningSettingsReporter.
func (c *Client) ReportRunningSettings(ctx context.Context, values map[string]string) error {
	req := &inventoryv1.ReportRunningSettingsRequest{SiteId: c.Site()}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		req.Settings = append(req.Settings, &inventoryv1.RunningSetting{Key: key, Value: values[key]})
	}
	_, err := c.control.ReportRunningSettings(ctx, req)
	return err
}
