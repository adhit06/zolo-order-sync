package config

import "testing"

func TestLoadWorkerTimings(t *testing.T) {
	for name, tc := range map[string]struct {
		env map[string]string
		ok  bool
	}{
		"defaults":                  {nil, true},
		"call longer than drain":    {map[string]string{"ERP_TIMEOUT": "25s"}, false},
		"drain longer than lease":   {map[string]string{"LEASE": "15s"}, false},
		"drain too close to stop":   {map[string]string{"DRAIN_GRACE": "29s", "LEASE": "60s"}, false},
		"longer stop timeout helps": {map[string]string{"DRAIN_GRACE": "29s", "LEASE": "60s", "STOP_TIMEOUT": "40s"}, true},
		"no room to flush traces":   {map[string]string{"DRAIN_GRACE": "23s"}, false},
		"lease too close to call":   {map[string]string{"ERP_TIMEOUT": "17s", "DRAIN_GRACE": "20s", "LEASE": "21s"}, false},
		"no room for a slow claim":  {map[string]string{"DRAIN_GRACE": "11s", "LEASE": "16s"}, false},
		"not a duration":            {map[string]string{"LEASE": "30"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("ERP_BASE_URL", "http://erp")
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if _, err := LoadWorker(); (err == nil) != tc.ok {
				t.Errorf("err = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}
