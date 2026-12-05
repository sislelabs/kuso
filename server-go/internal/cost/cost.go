// Package cost turns what services and addons reserve (CPU and memory
// requests, disk) into a monthly estimate at the instance's rates. With no
// rates set it reports the resource amounts instead of money.
//
// It is an estimate from requests, not a bill: a sleeping service costs
// less, and a node's price does not change with what is scheduled on it.
package cost

import (
	"fmt"
	"math"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/api/resource"

	"kuso/server/internal/kube"
)

// HoursPerMonth converts the legacy hourly rates (spec.cost.cpuPerHour,
// memGBPerHour) to monthly ones.
const HoursPerMonth = 730

const gib = 1 << 30

// Rates are the instance's prices. Zero everywhere means "not priced".
type Rates struct {
	CPUMonth     float64 `json:"cpuPerMonth"`
	MemGiBMonth  float64 `json:"memGBPerMonth"`
	DiskGiBMonth float64 `json:"diskGBPerMonth"`
	Currency     string  `json:"currency"`
}

// FromSettings reads spec.cost off the Kuso CR. A monthly rate wins; a
// legacy hourly one is scaled up when the monthly one is unset.
func FromSettings(settings map[string]any) Rates {
	r := Rates{Currency: "USD"}
	c, _ := settings["cost"].(map[string]any)
	if c == nil {
		return r
	}
	num := func(k string) float64 {
		switch v := c[k].(type) {
		case float64:
			return v
		case int64:
			return float64(v)
		case int:
			return float64(v)
		}
		return 0
	}
	r.CPUMonth = num("cpuPerMonth")
	if r.CPUMonth == 0 {
		r.CPUMonth = num("cpuPerHour") * HoursPerMonth
	}
	r.MemGiBMonth = num("memGBPerMonth")
	if r.MemGiBMonth == 0 {
		r.MemGiBMonth = num("memGBPerHour") * HoursPerMonth
	}
	r.DiskGiBMonth = num("diskGBPerMonth")
	if v, ok := c["currency"].(string); ok && v != "" {
		r.Currency = v
	}
	return r
}

// Priced reports whether any rate is set.
func (r Rates) Priced() bool { return r.CPUMonth > 0 || r.MemGiBMonth > 0 || r.DiskGiBMonth > 0 }

// Usage is what something reserves while it runs.
type Usage struct {
	CPUMilli  int64 `json:"cpuMilli"`
	MemBytes  int64 `json:"memBytes"`
	DiskBytes int64 `json:"diskBytes"`
}

func (u Usage) Add(o Usage) Usage {
	return Usage{u.CPUMilli + o.CPUMilli, u.MemBytes + o.MemBytes, u.DiskBytes + o.DiskBytes}
}

func (u Usage) Sub(o Usage) Usage {
	return Usage{u.CPUMilli - o.CPUMilli, u.MemBytes - o.MemBytes, u.DiskBytes - o.DiskBytes}
}

func (u Usage) IsZero() bool { return u == Usage{} }

// Monthly is u's price per month at r.
func (r Rates) Monthly(u Usage) float64 {
	return float64(u.CPUMilli)/1000*r.CPUMonth +
		float64(u.MemBytes)/gib*r.MemGiBMonth +
		float64(u.DiskBytes)/gib*r.DiskGiBMonth
}

// Estimate is one line of a cost answer: the amounts, the money when rates
// are set, and the text to show.
type Estimate struct {
	Usage
	Monthly  *float64 `json:"monthly,omitempty"`
	Currency string   `json:"currency,omitempty"`
	Text     string   `json:"text"`
}

// Estimate prices u, or describes it in resource units without rates.
func (r Rates) Estimate(u Usage) Estimate {
	e := Estimate{Usage: u}
	if r.Priced() {
		m := round2(r.Monthly(u))
		e.Monthly, e.Currency = &m, r.Currency
		e.Text = Money(m, r.Currency) + "/mo"
		return e
	}
	e.Text = Units(u, false)
	return e
}

// Delta is the change from before to after: "+€6.40/mo", or in units
// without rates ("+0.25 vCPU, +512 MiB memory"). "" when nothing changes.
func (r Rates) Delta(before, after Usage) string {
	d := after.Sub(before)
	if d.IsZero() {
		return ""
	}
	if r.Priced() {
		m := round2(r.Monthly(after) - r.Monthly(before))
		if m == 0 {
			return ""
		}
		sign := "+"
		if m < 0 {
			sign, m = "-", -m
		}
		return sign + Money(m, r.Currency) + "/mo"
	}
	return Units(d, true)
}

// Money renders an amount with the currency's symbol where it has a
// common one.
func Money(v float64, currency string) string {
	switch strings.ToUpper(currency) {
	case "EUR":
		return fmt.Sprintf("€%.2f", v)
	case "USD", "":
		return fmt.Sprintf("$%.2f", v)
	case "GBP":
		return fmt.Sprintf("£%.2f", v)
	}
	return fmt.Sprintf("%.2f %s", v, strings.ToUpper(currency))
}

// Units describes u in plain resource amounts; signed prefixes each
// amount with + or -.
func Units(u Usage, signed bool) string {
	var parts []string
	add := func(n int64, s string) {
		if n == 0 && signed {
			return
		}
		if signed && n > 0 {
			s = "+" + s
		}
		parts = append(parts, s)
	}
	add(u.CPUMilli, trimFloat(float64(u.CPUMilli)/1000)+" vCPU")
	add(u.MemBytes, bytesText(u.MemBytes)+" memory")
	if u.DiskBytes != 0 {
		add(u.DiskBytes, bytesText(u.DiskBytes)+" disk")
	}
	if len(parts) == 0 {
		return "nothing reserved"
	}
	return strings.Join(parts, ", ")
}

func bytesText(b int64) string {
	if math.Abs(float64(b)) >= gib {
		return trimFloat(float64(b)/gib) + " GiB"
	}
	return trimFloat(float64(b)/(1<<20)) + " MiB"
}

func trimFloat(v float64) string {
	s := fmt.Sprintf("%.2f", v)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" {
		return "0"
	}
	return s
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

// Requests is what a resources map (requests/limits, as the charts take
// it) reserves for one pod. A missing request falls back to the limit,
// the way Kubernetes fills it in.
func Requests(resources map[string]any) (cpuMilli, memBytes int64) {
	pick := func(key string) (resource.Quantity, bool) {
		for _, section := range []string{"requests", "limits"} {
			m, _ := resources[section].(map[string]any)
			if m == nil {
				continue
			}
			s := fmt.Sprint(m[key])
			if m[key] == nil || s == "" {
				continue
			}
			if q, err := resource.ParseQuantity(s); err == nil {
				return q, true
			}
		}
		return resource.Quantity{}, false
	}
	if q, ok := pick("cpu"); ok {
		cpuMilli = q.MilliValue()
	}
	if q, ok := pick("memory"); ok {
		memBytes = q.Value()
	}
	return cpuMilli, memBytes
}

// Replicas is the pod count an env runs at rest: none while stopped, the
// autoscaler's floor when it scales, else its replica count.
func Replicas(s *kube.KusoEnvironmentSpec) int {
	if s == nil || s.Stopped {
		return 0
	}
	if a := s.Autoscaling; a != nil && a.Enabled {
		return max(a.MinReplicas, 1)
	}
	return s.ReplicaCountValue()
}

// Env is what one environment reserves: its pods' requests times its
// replicas, plus its disks.
func Env(s *kube.KusoEnvironmentSpec) Usage {
	if s == nil {
		return Usage{}
	}
	return Pods(s.Resources, Replicas(s), s.Volumes)
}

// Pods is n pods with resources, plus the volumes (one disk each).
func Pods(resources map[string]any, n int, volumes []kube.KusoVolume) Usage {
	cpu, mem := Requests(resources)
	u := Usage{CPUMilli: cpu * int64(n), MemBytes: mem * int64(n)}
	for _, v := range volumes {
		u.DiskBytes += int64(max(v.SizeGi, 1)) * gib
	}
	return u
}

// addonSizes mirrors kusoaddon.resources (requests) and
// kusoaddon.storageSize in the kusoaddon chart.
var addonSizes = map[string]struct {
	cpuMilli, memBytes, diskBytes int64
}{
	"tiny":   {50, 96 << 20, 5 * gib},
	"small":  {100, 256 << 20, 5 * gib},
	"medium": {250, 512 << 20, 20 * gib},
	"large":  {500, 1 << 30, 100 * gib},
}

// tinyKinds take the tiny size; the chart gives every other kind small
// (addons.tinyKinds).
var tinyKinds = []string{"postgres", "redis", "valkey", "nats", "mailpit", "meilisearch"}

// haReplicas is the pod count kind runs with ha: true (docs/ADDON_HA.md).
var haReplicas = map[string]int{"postgres": 3, "redis": 3, "nats": 3}

// Addon is what an addon reserves. External and instance-shared addons
// run nothing of their own.
func Addon(s *kube.KusoAddonSpec) Usage {
	if s == nil || s.External != nil || s.UseInstanceAddon != "" {
		return Usage{}
	}
	return AddonShape(s.Kind, s.Size, s.HA, s.StorageSize, s.Resources)
}

// AddonShape is Addon from the individual fields, for a planned addon.
func AddonShape(kind, size string, ha bool, storageSize string, resources map[string]any) Usage {
	sz, ok := addonSizes[size]
	if !ok || (size == "tiny" && !slices.Contains(tinyKinds, kind)) {
		sz = addonSizes["small"]
	}
	cpu, mem := sz.cpuMilli, sz.memBytes
	if resources != nil {
		if c, m := Requests(resources); c > 0 || m > 0 {
			cpu, mem = c, m
		}
	}
	disk := sz.diskBytes
	if storageSize != "" {
		if q, err := resource.ParseQuantity(storageSize); err == nil {
			disk = q.Value()
		}
	}
	n := 1
	if ha {
		if r, ok := haReplicas[kind]; ok {
			n = r
		}
	}
	return Usage{CPUMilli: cpu * int64(n), MemBytes: mem * int64(n), DiskBytes: disk * int64(n)}
}
