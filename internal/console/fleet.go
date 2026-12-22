package console

import (
	"fmt"
	"math"
	"sort"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/report"
)

// fleet is what the pages show of the nodes and GPUs the inventory manager
// lists.
type fleet struct {
	Servers []server
	// GPUs counts every GPU, Firm and Flexible those of each class. A GPU
	// with no pod counts as flexible.
	GPUs, Firm, Flexible int
	// Reporting counts the servers whose agent is reporting.
	Reporting int
	// BelowFull counts the GPUs whose enforced limit is below their
	// highest.
	BelowFull int
	// Kind describes the GPUs when they are all of one model and range,
	// such as "NVIDIA L40S, 100 to 350 W". Empty when they differ.
	Kind string
	// BaseMW is every node's base power. GPUMinMW and GPUMaxMW are the
	// sums of the GPUs' lowest and highest limits, GPULimitMW that of the
	// limits they enforce and GPUDrawMW what they draw.
	BaseMW, GPUMinMW, GPUMaxMW, GPULimitMW, GPUDrawMW int64
	// HighestLimitMW is the highest limit any GPU takes.
	HighestLimitMW int64
}

// FullDrawMW is what the fleet draws with every GPU at its highest limit:
// every node's base power plus those limits.
func (f fleet) FullDrawMW() int64 { return f.BaseMW + f.GPUMaxMW }

// LowestDrawMW is what the fleet draws with every GPU at its lowest
// limit.
func (f fleet) LowestDrawMW() int64 { return f.BaseMW + f.GPUMinMW }

// AllAtFull reports whether every GPU enforces its highest limit.
func (f fleet) AllAtFull() bool { return f.GPUs > 0 && f.BelowFull == 0 }

// working counts the GPUs that have a pod and whose latest sample reports
// use at or above belowPct, the use below which a GPU is idle.
func (f fleet) working(belowPct float64) int {
	n := 0
	for _, g := range f.each() {
		if g.Work != "" && g.HasSample && g.UsePct >= belowPct {
			n++
		}
	}
	return n
}

// commonRange is the limits every GPU accepts, in whole watts: from the
// highest of the GPUs' lowest limits to the lowest of their highest. ok
// is false with no GPU, and when the GPUs share no limit.
func (f fleet) commonRange() (lowW, highW int, ok bool) {
	var low, high int64
	for i, g := range f.each() {
		if i == 0 || g.MinMW > low {
			low = g.MinMW
		}
		if i == 0 || g.MaxMW < high {
			high = g.MaxMW
		}
	}
	lowW, highW = int((low+999)/1000), int(high/1000)
	return lowW, highW, f.GPUs > 0 && highW > 0 && lowW <= highW
}

// each returns every GPU with the name of its server.
func (f fleet) each() []gpu {
	var out []gpu
	for _, s := range f.Servers {
		out = append(out, s.GPUs...)
	}
	return out
}

// server is one node with its GPUs.
type server struct {
	Name      string
	Reporting bool
	// Kind describes the server's GPUs, such as "4 × NVIDIA L40S, 100 to
	// 350 W each".
	Kind string
	GPUs []gpu
}

// gpu is one row of the GPUs table.
type gpu struct {
	Index int32
	// Work is the pod on the GPU as "namespace/name". Empty with no pod.
	Work string
	Firm bool
	// Limit is the enforced limit, such as "350 W". Empty before the
	// first sample.
	Limit string
	// LimitRefused is what the driver said when it refused the last limit
	// the agent tried to set on the GPU. Empty when the last set went
	// through.
	LimitRefused string
	// Server is the name of the GPU's node.
	Server string
	// UUID identifies the GPU in the inventory, and Model is its model.
	UUID, Model string
	// MinMW and MaxMW are the GPU's range of limits, LimitMW the limit it
	// enforces. HasSample is false before the first sample.
	MinMW, MaxMW, LimitMW int64
	HasSample             bool
	// SafeMW is the GPU's own safe limit, zero when it has none: its
	// lowest limit is then the safe one.
	SafeMW int64
	// Lowest is the lowest limit the GPU enforced in the last finished
	// replay, such as "100 W". Empty when no replay has finished, or the
	// GPU was not part of it.
	Lowest string
	// UsePct is how much of the GPU is in use, and Use the same as the
	// page shows it, such as "72%". Use is empty before the first sample.
	UsePct float64
	Use    string
	// Idle is true when the GPU does no work, and IdleFor is for how
	// long, such as "35 min". IdleFor is empty when the site controller
	// did not say.
	Idle    bool
	IdleFor string
	// Released is true when the site controller took the idle GPU's
	// limit down and gave the power it held to working GPUs.
	Released bool
}

// State is what the GPUs table says the GPU is doing: "Working", "Idle"
// or "Idle for 35 min". Empty before the first sample.
func (g gpu) State() string {
	switch {
	case !g.HasSample:
		return ""
	case !g.Idle:
		return "Working"
	case g.IdleFor == "":
		return "Idle"
	default:
		return "Idle for " + g.IdleFor
	}
}

// SharePct is the enforced limit as a share of the highest, in percent.
func (g gpu) SharePct() float64 {
	if g.MaxMW <= 0 {
		return 0
	}
	return math.Round(float64(g.LimitMW)/float64(g.MaxMW)*1000) / 10
}

// newFleet builds the pages' view of nodes, in the order ListNodes gives
// them. GPUs are ordered by their index.
func newFleet(nodes []*inventoryv1.Node) fleet {
	var f fleet
	kinds := map[string]bool{}
	for _, n := range nodes {
		s := server{
			Name:      n.GetInfo().GetName(),
			Reporting: n.GetStatus() == inventoryv1.NodeStatus_NODE_STATUS_LIVE,
		}
		if s.Reporting {
			f.Reporting++
		}
		f.BaseMW += n.GetInfo().GetBasePowerMw()
		gpus := append([]*inventoryv1.Gpu(nil), n.GetGpus()...)
		sort.SliceStable(gpus, func(i, j int) bool { return gpus[i].GetInfo().GetIndex() < gpus[j].GetInfo().GetIndex() })
		serverKinds := map[string]bool{}
		for _, g := range gpus {
			if g.GetRemovedAt() != nil {
				continue
			}
			info, sample := g.GetInfo(), g.GetSample()
			row := gpu{
				Index: info.GetIndex(), Server: s.Name, UUID: info.GetUuid(), Model: info.GetModel(),
				MinMW: info.GetMinLimitMw(), MaxMW: info.GetMaxLimitMw(), SafeMW: info.GetSafeLimitMw(),
			}
			f.GPUMinMW += row.MinMW
			f.GPUMaxMW += row.MaxMW
			f.HighestLimitMW = max(f.HighestLimitMW, row.MaxMW)
			if sample.GetPodName() != "" {
				row.Work = sample.GetPodNamespace() + "/" + sample.GetPodName()
				row.Firm = sample.GetWorkloadClass() == inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
			}
			if sample != nil {
				row.Limit = watts(sample.GetEnforcedLimitMw())
				row.LimitMW, row.HasSample = sample.GetEnforcedLimitMw(), true
				row.LimitRefused = sample.GetLimitError()
				row.UsePct = sample.GetUtilizationPct()
				row.Use = fmt.Sprintf("%.0f%%", row.UsePct)
				row.Idle = row.UsePct < report.DefaultIdleBelowPct
				f.GPULimitMW += row.LimitMW
				f.GPUDrawMW += sample.GetPowerDrawMw()
				if sample.GetEnforcedLimitMw() < info.GetMaxLimitMw() {
					f.BelowFull++
				}
			}
			f.GPUs++
			if row.Firm {
				f.Firm++
			} else {
				f.Flexible++
			}
			kind := gpuKind(info)
			kinds[kind], serverKinds[kind] = true, true
			s.GPUs = append(s.GPUs, row)
		}
		switch {
		case len(s.GPUs) == 0:
			s.Kind = "No GPUs"
		case len(serverKinds) == 1:
			for kind := range serverKinds {
				s.Kind = fmt.Sprintf("%d × %s each", len(s.GPUs), kind)
			}
		default:
			s.Kind = plural(len(s.GPUs), "GPU", "GPUs")
		}
		f.Servers = append(f.Servers, s)
	}
	if len(kinds) == 1 {
		for kind := range kinds {
			f.Kind = kind
		}
	}
	return f
}

// gpuKind is a GPU's model and range of limits, such as "NVIDIA L40S, 100
// to 350 W".
func gpuKind(info *inventoryv1.GpuInfo) string {
	return fmt.Sprintf("%s, %d to %d W", info.GetModel(), info.GetMinLimitMw()/1000, info.GetMaxLimitMw()/1000)
}

// Summary is the sidebar's line under the site's name, such as "8 GPUs on
// 2 servers".
func (f fleet) Summary() string {
	return plural(f.GPUs, "GPU", "GPUs") + " on " + plural(len(f.Servers), "server", "servers")
}

// ReportingText is the line under the number of servers.
func (f fleet) ReportingText() string {
	switch n := len(f.Servers); {
	case n == 0:
		return "None reporting"
	case f.Reporting < n:
		return fmt.Sprintf("%d of %d reporting", f.Reporting, n)
	case n == 1:
		return "Reporting"
	case n == 2:
		return "Both reporting"
	default:
		return "All reporting"
	}
}

// KindText is the line under the number of GPUs.
func (f fleet) KindText() string {
	switch {
	case f.GPUs == 0:
		return "None reporting"
	case f.Kind == "":
		return "Several models"
	default:
		return f.Kind
	}
}

// BelowFullText says how many GPUs are below full power.
func (f fleet) BelowFullText() string {
	if f.BelowFull == 1 {
		return fmt.Sprintf("1 of %s is below full power.", plural(f.GPUs, "GPU", "GPUs"))
	}
	return fmt.Sprintf("%d of %s are below full power.", f.BelowFull, plural(f.GPUs, "GPU", "GPUs"))
}

// watts writes milliwatts the way the pages show a GPU's power, such as
// "350 W".
func watts(mw int64) string {
	return fmt.Sprintf("%d W", (mw+500)/1000)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
