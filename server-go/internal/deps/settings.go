package deps

const defaultHourUTC = 3

// Settings is the instance master switch, the Kuso CR's
// spec.dependencyUpdates block.
type Settings struct {
	Enabled bool
	// Hour is the UTC hour of the daily full run.
	Hour int
}

// SettingsFrom reads spec.dependencyUpdates from the untyped Kuso CR spec.
// A missing or malformed block means off; a missing or invalid hourUTC
// means 3.
func SettingsFrom(spec map[string]any) Settings {
	out := Settings{Hour: defaultHourUTC}
	block, ok := spec["dependencyUpdates"].(map[string]any)
	if !ok {
		return out
	}
	out.Enabled, _ = block["enabled"].(bool)
	if h, ok := wholeNumber(block["hourUTC"]); ok && h >= 0 && h <= 23 {
		out.Hour = int(h)
	}
	return out
}

// wholeNumber accepts the numeric shapes the spec map holds: float64 from
// encoding/json, int64 from the unstructured decoder.
func wholeNumber(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	case float64:
		if n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	}
	return 0, false
}
