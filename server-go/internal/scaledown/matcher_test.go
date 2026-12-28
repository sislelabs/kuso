package scaledown

import "testing"

func TestRequestsInWindow_CountsOnlyItsOwnEnv(t *testing.T) {
	t.Parallel()
	traffic := map[int]map[string]float64{30: {
		"kuso-shop-web-staging-http@kubernetes":         3,
		"kuso-shop-web-staging-activator-80@kubernetes": 4,
		"kuso-shop-web-staging-eu-http@kubernetes":      900,
		"kuso-shop-web-staging-2-http@kubernetes":       900,
	}}
	if n, err := requestsInWindow(traffic, "kuso", "shop-web-staging", 30); err != nil || n != 7 {
		t.Errorf("requests = %v, %v; want 7", n, err)
	}
}
