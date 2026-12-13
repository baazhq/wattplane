package nodeagent

import (
	"context"
	"errors"
	"time"

	inventoryv1 "github.com/baazhq/wattplane/gen/wattplane/inventory/v1"
	"github.com/baazhq/wattplane/internal/gpu"
	"github.com/baazhq/wattplane/internal/kube"
)

// ClassLabel is the pod label that says how the pod's work takes a lower
// power limit. Its value is ClassFirm or ClassFlexible. It is all the agent
// knows about a workload: it knows none by name.
const ClassLabel = "wattplane.baaz.dev/class"

// The values of ClassLabel. A GPU with no pod, and a pod without the label
// or with another value, is flexible.
const (
	ClassFirm     = "firm"
	ClassFlexible = "flexible"
)

// PodReader reads a pod's labels from Kubernetes. *kube.Client is one.
type PodReader interface {
	PodLabels(ctx context.Context, namespace, name string) (map[string]string, error)
}

// podKey names a pod.
type podKey struct{ namespace, name string }

// podClass is what the agent remembers about one pod.
type podClass struct {
	class inventoryv1.WorkloadClass
	// readAt is when the pod's labels were last read, or asked for.
	readAt time.Time
}

// classes works out the workload class of each GPU from the labels of the
// pod using it, and remembers each pod's answer.
type classes struct {
	pods PodReader
	// every is how long a pod's answer is used before its labels are read
	// again, so that a changed label is seen.
	every time.Duration
	logf  func(format string, args ...any)
	byPod map[podKey]podClass
	// failing is true while pods cannot be read, so that an outage is
	// logged when it starts, not on every sample.
	failing bool
}

func newClasses(pods PodReader, logf func(format string, args ...any)) *classes {
	return &classes{pods: pods, logf: logf, byPod: make(map[podKey]podClass)}
}

// classOf returns the class of the work on each sampled GPU, in the order of
// samples. A pod that cannot be read keeps the class it had, and is flexible
// if it had none: the class that gives way.
func (c *classes) classOf(ctx context.Context, now time.Time, samples []gpu.Sample) []inventoryv1.WorkloadClass {
	out := make([]inventoryv1.WorkloadClass, len(samples))
	inUse := make(map[podKey]struct{}, len(samples))
	for i, s := range samples {
		out[i] = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
		if s.PodName == "" || c.pods == nil {
			continue
		}
		key := podKey{s.PodNamespace, s.PodName}
		inUse[key] = struct{}{}
		known, ok := c.byPod[key]
		if !ok || now.Sub(known.readAt) >= c.every {
			known = c.read(ctx, now, key, known, ok)
			c.byPod[key] = known
		}
		out[i] = known.class
	}
	// A pod that left its GPU is forgotten.
	for key := range c.byPod {
		if _, ok := inUse[key]; !ok {
			delete(c.byPod, key)
		}
	}
	return out
}

// read reads one pod's labels. old is what was known about the pod, if
// known says anything was.
func (c *classes) read(ctx context.Context, now time.Time, key podKey, old podClass, known bool) podClass {
	labels, err := c.pods.PodLabels(ctx, key.namespace, key.name)
	switch {
	case err == nil || errors.Is(err, kube.ErrNotFound):
		// A pod that is gone has no label.
		if c.failing {
			c.failing = false
			c.logf("reading pod labels again")
		}
	default:
		if !c.failing && ctx.Err() == nil {
			c.failing = true
			c.logf("read the labels of pod %s/%s: %v; a pod whose class is not known is taken as %s",
				key.namespace, key.name, err, ClassFlexible)
		}
		if !known {
			old.class = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
		}
		// Asked again after the same wait, not on every sample.
		old.readAt = now
		return old
	}

	class := inventoryv1.WorkloadClass_WORKLOAD_CLASS_FLEXIBLE
	if labels[ClassLabel] == ClassFirm {
		class = inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM
	}
	if !known || old.class != class {
		c.logf("pod %s/%s is %s", key.namespace, key.name, className(class))
	}
	return podClass{class: class, readAt: now}
}

func className(c inventoryv1.WorkloadClass) string {
	if c == inventoryv1.WorkloadClass_WORKLOAD_CLASS_FIRM {
		return ClassFirm
	}
	return ClassFlexible
}
