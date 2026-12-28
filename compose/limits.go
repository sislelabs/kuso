package compose

import (
	"fmt"
	"regexp"
	"strconv"
)

// Limits on an uploaded file, whose request holds memory and a CPU of the
// server while it is converted. They count what the file expands to: YAML
// aliases, `extends` and port ranges make a small file large.
const (
	maxUploadServices = 300
	maxUploadValues   = 20_000
	maxUploadText     = 2 << 20
)

type size struct{ values, text int }

func (s size) plus(o size) size { return size{s.values + o.values, s.text + o.text} }

func (s size) check() error {
	switch {
	case s.values > maxUploadValues:
		return fmt.Errorf("the file is too large to import: it expands to more than %d values — split it, or run `kuso import compose` on your machine", maxUploadValues)
	case s.text > maxUploadText:
		return fmt.Errorf("the file is too large to import: it expands to more than %d MiB of text — split it, or run `kuso import compose` on your machine", maxUploadText>>20)
	}
	return nil
}

func sizeOf(v any) size {
	s := size{values: 1}
	switch t := v.(type) {
	case string:
		s.text = len(t)
	case []any:
		for _, e := range t {
			s = s.plus(sizeOf(e))
		}
	case map[string]any, map[any]any:
		for k, e := range stringKeys(t) {
			s.text += len(k)
			s = s.plus(sizeOf(e))
		}
	}
	return s
}

var portRangeRE = regexp.MustCompile(`(\d{1,5})-(\d{1,5})`)

// portsIn counts the ports a service's port ranges stand for.
func portsIn(svc map[string]any) int {
	n := 0
	ports, _ := svc["ports"].([]any)
	for _, p := range ports {
		s, ok := p.(string)
		if !ok {
			continue
		}
		for _, m := range portRangeRE.FindAllStringSubmatch(resolveDefaults(s), -1) {
			from, _ := strconv.Atoi(m[1])
			to, _ := strconv.Atoi(m[2])
			n += max(to-from, 0)
		}
	}
	return n
}

// checkUploadSize measures every document of a file together, as the loader
// merges them.
func checkUploadSize(docs []map[string]any) error {
	var total size
	own, extends, configs := map[string]size{}, map[string]string{}, map[string]size{}
	for _, doc := range docs {
		total = total.plus(sizeOf(doc))
		for name, c := range stringKeys(doc["configs"]) {
			configs[name] = configs[name].plus(sizeOf(c))
		}
	}
	for _, doc := range docs {
		for name, s := range stringKeys(doc["services"]) {
			svc := stringKeys(s)
			extra := size{values: portsIn(svc)}
			// Each reference reads the config's text again.
			refs, _ := svc["configs"].([]any)
			for _, r := range refs {
				source, ok := r.(string)
				if !ok {
					source, _ = stringKeys(r)["source"].(string)
				}
				extra.text += configs[source].text
			}
			total = total.plus(extra)
			own[name] = own[name].plus(sizeOf(s)).plus(extra)
			switch e := svc["extends"].(type) {
			case string:
				extends[name] = e
			default:
				if base, ok := stringKeys(e)["service"].(string); ok {
					extends[name] = base
				}
			}
		}
	}
	if len(own) > maxUploadServices {
		return fmt.Errorf("the file is too large to import: it has %d services, at most %d are converted", len(own), maxUploadServices)
	}
	for name := range own {
		// A cycle ends after as many steps as there are services.
		for at, steps := extends[name], 0; at != "" && steps <= len(own); at, steps = extends[at], steps+1 {
			total = total.plus(own[at])
		}
	}
	return total.check()
}
