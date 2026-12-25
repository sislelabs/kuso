package kube

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/validation"
)

// CheckResources reports what the apiserver would refuse in a container's
// requests and limits ({"requests":{"cpu":"100m"},"limits":{...}}), or the
// charts would drop. A refused one fails the whole helm upgrade, and with it
// every later change to the same service or addon.
func CheckResources(res map[string]any) error {
	for section := range res {
		if section != "requests" && section != "limits" {
			return fmt.Errorf("resources.%s: only requests and limits are supported", section)
		}
	}
	limits, err := quantities(res, "limits")
	if err != nil {
		return err
	}
	requests, err := quantities(res, "requests")
	if err != nil {
		return err
	}
	for _, name := range sortedKeys(requests) {
		request := requests[name]
		limit, limited := limits[name]
		if limited && request.Cmp(limit) > 0 {
			return fmt.Errorf("resources: the %s request (%s) is above the %s limit (%s); lower resources.requests.%s or raise resources.limits.%s",
				name, request.String(), name, limit.String(), name, name)
		}
		if isStandardResource(name) {
			continue
		}
		if !limited || request.Cmp(limit) != 0 {
			return fmt.Errorf("resources: %s can't be shared, so set resources.limits.%s to the same amount as the request (%s)", name, name, request.String())
		}
	}
	return nil
}

func isStandardResource(name string) bool {
	return name == "cpu" || name == "memory" || name == "ephemeral-storage"
}

func quantities(res map[string]any, section string) (map[string]resource.Quantity, error) {
	raw := res[section]
	if raw == nil {
		return nil, nil
	}
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("resources.%s must be an object", section)
	}
	out := make(map[string]resource.Quantity, len(m))
	for _, name := range sortedKeys(m) {
		var s string
		switch t := m[name].(type) {
		case string:
			s = t
		case float64:
			s = strconv.FormatFloat(t, 'f', -1, 64)
		case int:
			s = strconv.Itoa(t)
		case int64:
			s = strconv.FormatInt(t, 10)
		default:
			return nil, fmt.Errorf("resources.%s.%s must be a quantity string", section, name)
		}
		q, err := resource.ParseQuantity(s)
		if err != nil {
			return nil, fmt.Errorf("resources.%s.%s %q is not a valid quantity (e.g. 250m, 512Mi)", section, name, s)
		}
		if q.Sign() < 0 {
			return nil, fmt.Errorf("resources.%s.%s %q must not be negative", section, name, s)
		}
		if !isStandardResource(name) {
			if err := checkExtendedResource(name, q); err != nil {
				return nil, fmt.Errorf("resources.%s.%s: %w", section, name, err)
			}
		}
		out[name] = q
	}
	return out, nil
}

// checkExtendedResource covers what a device plugin or the node offers
// besides cpu and memory: nvidia.com/gpu, hugepages-2Mi.
func checkExtendedResource(name string, q resource.Quantity) error {
	if size, ok := strings.CutPrefix(name, "hugepages-"); ok {
		if _, err := resource.ParseQuantity(size); err == nil {
			return nil
		}
	}
	domain, _, ok := strings.Cut(name, "/")
	if !ok || domain == "kubernetes.io" || strings.HasSuffix(domain, ".kubernetes.io") || strings.HasPrefix(name, "requests.") ||
		len(validation.IsQualifiedName(name)) > 0 {
		return fmt.Errorf("no such resource; use cpu, memory, ephemeral-storage or a device's full name such as nvidia.com/gpu")
	}
	if q.MilliValue()%1000 != 0 {
		return fmt.Errorf("%s must be a whole number", q.String())
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
