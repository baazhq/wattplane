package console

import (
	"fmt"
	"sort"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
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
		gpus := append([]*inventoryv1.Gpu(nil), n.GetGpus()...)
		sort.SliceStable(gpus, func(i, j int) bool { return gpus[i].GetInfo().GetIndex() < gpus[j].GetInfo().GetIndex() })
		serverKinds := map[string]bool{}
		for _, g := range gpus {
			if g.GetRemovedAt() != nil {
				continue
			}
			info, sample := g.GetInfo(), g.GetSample()
			row := gpu{Index: info.GetIndex()}
			if sample.GetPodName() != "" {
				row.Work = sample.GetPodNamespace() + "/" + sample.GetPodName()
				row.Firm = sample.GetWorkloadClass() == inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
			}
			if sample != nil {
				row.Limit = watts(sample.GetEnforcedLimitMw())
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
