package jmx

// Port of test_load_model_specs_reject_invalid_numeric_or_policy_values for
// invalid values representable in Go (bool/float into int fields are prevented
// at the type level and by strictInt in the server layer).

import (
	"strings"
	"testing"
)

func TestLoadModelSpecsRejectInvalidNumericOrPolicyValues(t *testing.T) {
	cases := []struct {
		name     string
		validate func() error
		want     string
	}{
		{"startup_delay_sec âm", func() error {
			return (&ThreadGroupSpec{NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue", StartupDelaySec: -1}).Validate()
		}, "startup_delay_sec"},
		{"random_seed âm", func() error {
			return (&OpenModelThreadGroupSpec{
				Schedule: "rate(1/sec) even_arrivals(1 sec)", RandomSeed: -1,
			}).Validate()
		}, "random_seed"},
		{"on_sample_error lạ", func() error {
			return (&OpenModelThreadGroupSpec{
				Schedule:      "rate(1/sec) even_arrivals(1 sec)",
				OnSampleError: "ignore forever",
			}).Validate()
		}, "on_sample_error"},
		{"throughput_period_sec = 0", func() error {
			return (&TimerSpec{
				Kind: "precise", ThroughputPerSec: 1, ThroughputPeriodSec: 0,
			}).Validate()
		}, "throughput_period_sec"},
		{"sync timeout_ms âm", func() error {
			return (&TimerSpec{
				Kind: "sync", GroupSize: 1, TimeoutMs: -1,
			}).Validate()
		}, "timeout_ms"},
	}
	for _, tc := range cases {
		err := tc.validate()
		if err == nil {
			t.Fatalf("%s: phải lỗi", tc.name)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: err = %v, muốn chứa %q", tc.name, err, tc.want)
		}
	}
}
