package kube

import (
	"strings"
	"testing"
)

func TestCheckResources(t *testing.T) {
	t.Parallel()
	type m = map[string]any
	for name, tc := range map[string]struct {
		res  m
		want string // in the error, "" for accepted
	}{
		"none":                 {nil, ""},
		"plain":                {m{"requests": m{"cpu": "100m"}, "limits": m{"cpu": "1", "memory": "1Gi"}}, ""},
		"equal, other unit":    {m{"requests": m{"memory": "1024Mi"}, "limits": m{"memory": "1Gi"}}, ""},
		"request above limit":  {m{"requests": m{"cpu": "2"}, "limits": m{"cpu": "1"}}, "lower resources.requests.cpu or raise resources.limits.cpu"},
		"number above limit":   {m{"requests": m{"cpu": 2.0}, "limits": m{"cpu": "500m"}}, "above the cpu limit"},
		"negative":             {m{"limits": m{"memory": "-1Gi"}}, "must not be negative"},
		"unknown name":         {m{"requests": m{"gpu": "1"}}, "nvidia.com/gpu"},
		"kubernetes.io name":   {m{"limits": m{"kubernetes.io/x": "1"}}, "no such resource"},
		"device":               {m{"limits": m{"nvidia.com/gpu": "1"}}, ""},
		"device without limit": {m{"requests": m{"nvidia.com/gpu": "1"}}, "resources.limits.nvidia.com/gpu"},
		"half a device":        {m{"limits": m{"nvidia.com/gpu": "0.5"}}, "whole number"},
		"memory in milli":      {m{"limits": m{"memory": "512m"}}, "did you mean 512Mi?"},
		"memory request milli": {m{"requests": m{"memory": "1000m"}}, "did you mean 1000Mi?"},
		"half a byte":          {m{"limits": m{"memory": 0.5}}, "whole number of bytes"},
		"memory fraction":      {m{"requests": m{"memory": "0.5Gi"}, "limits": m{"memory": "1G"}}, ""},
		"cpu in milli":         {m{"limits": m{"cpu": "512m"}}, ""},
		"unknown section":      {m{"claims": m{}}, "only requests and limits"},
	} {
		err := CheckResources(tc.res)
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", name, err, tc.want)
		}
	}
}
