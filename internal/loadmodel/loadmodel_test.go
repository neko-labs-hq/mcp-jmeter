package loadmodel

import (
	"math"
	"strings"
	"testing"
)

func row(start, end float64, dur int64, dist string) map[string]any {
	m := map[string]any{
		"start_rps": start, "end_rps": end, "duration_sec": float64(dur),
	}
	if dist != "" {
		m["distribution"] = dist
	}
	return m
}

func TestParseProfileBasic(t *testing.T) {
	steps, err := ParseProfile([]any{
		row(0, 50, 60, ""),
		row(50, 50, 120, "even"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 2 || steps[0].EndRps != 50 || steps[1].Distribution != "even" {
		t.Fatalf("steps sai: %+v", steps)
	}
}

func TestParseProfileGap(t *testing.T) {
	_, err := ParseProfile([]any{
		row(0, 50, 60, ""),
		row(40, 50, 60, ""), // start 40 != end 50 of previous phase
	})
	if err == nil {
		t.Fatal("phase không nối nhau phải báo lỗi")
	}
}

func TestParseProfileAllZero(t *testing.T) {
	_, err := ParseProfile([]any{row(0, 0, 60, "pause")})
	if err == nil {
		t.Fatal("toàn phase 0 RPS phải báo lỗi")
	}
}

func TestCompileProfile(t *testing.T) {
	steps, err := ParseProfile([]any{
		row(0, 50, 60, ""),
		row(50, 50, 120, "even"),
		row(50, 0, 30, ""),
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileProfile(steps)
	if err != nil {
		t.Fatal(err)
	}
	want := "rate(0/sec) random_arrivals(60 sec) rate(50/sec) even_arrivals(120 sec) rate(50/sec) random_arrivals(30 sec) rate(0/sec)"
	if s != want {
		t.Fatalf("schedule sai:\n got: %s\nwant: %s", s, want)
	}
}

func TestCompileProfilePause(t *testing.T) {
	steps, err := ParseProfile([]any{
		row(0, 10, 30, ""),
		row(10, 10, 60, ""),
		row(10, 0, 30, ""),
		row(0, 0, 20, "pause"),
		row(0, 5, 30, ""),
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileProfile(steps)
	if err != nil {
		t.Fatal(err)
	}
	if s != "rate(0/sec) random_arrivals(30 sec) rate(10/sec) random_arrivals(60 sec) rate(10/sec) random_arrivals(30 sec) rate(0/sec) pause(20 sec) rate(0/sec) random_arrivals(30 sec) rate(5/sec)" {
		t.Fatalf("schedule sai: %s", s)
	}
}

func TestValidateSchedule(t *testing.T) {
	phases, err := ValidateSchedule(
		"rate(0/sec) random_arrivals(60 sec) rate(50/sec) even_arrivals(120 sec) rate(0/sec)")
	if err != nil {
		t.Fatal(err)
	}
	if len(phases) == 0 {
		t.Fatal("phải có phases")
	}
}

func TestValidateScheduleBad(t *testing.T) {
	for _, bad := range []string{
		"",
		"random_arrivals(60 sec)",
		"rate(0/sec) evil(1 sec)",
		"rate(0/sec) ${__groovy(x)}",
		"rate(abc/sec) random_arrivals(60 sec)",
	} {
		if _, err := ValidateSchedule(bad); err == nil {
			t.Fatalf("schedule xấu phải bị từ chối: %q", bad)
		}
	}
}

// --- Port of tests/test_load_models.py ---------------------------------------

func TestTypedProfileCompilesDeterministically(t *testing.T) {
	steps, err := ParseProfile([]any{
		row(0, 10, 30, "random"),
		row(10, 10, 60, "even"),
		row(10, 0, 30, ""),
		row(0, 0, 5, "pause"),
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := CompileProfile(steps)
	if err != nil {
		t.Fatal(err)
	}
	want := "rate(0/sec) random_arrivals(30 sec) rate(10/sec) " +
		"even_arrivals(60 sec) rate(10/sec) " +
		"random_arrivals(30 sec) rate(0/sec) " +
		"pause(5 sec) rate(0/sec)"
	if s != want {
		t.Fatalf("schedule sai:\n got: %s\nwant: %s", s, want)
	}
	sum := ProfileSummary(steps)
	if sum["durationSec"] != int64(125) || sum["peakRps"] != 10.0 ||
		sum["phaseCount"] != 4 {
		t.Fatalf("summary = %v", sum)
	}
}

func TestProfileParserNormalizesDistributionCase(t *testing.T) {
	steps, err := ParseProfile([]any{
		map[string]any{
			"start_rps": 0, "end_rps": 1.5, "duration_sec": float64(2),
			"distribution": " EVEN ",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 1 || steps[0].EndRps != 1.5 || steps[0].Distribution != "even" {
		t.Fatalf("steps = %+v", steps)
	}
	s, err := CompileProfile(steps)
	if err != nil {
		t.Fatal(err)
	}
	want := "rate(0/sec) even_arrivals(2 sec) rate(1.5/sec)"
	if s != want {
		t.Fatalf("schedule = %q, muốn %q", s, want)
	}
}

func TestTypedProfileRejectsInvalidRows(t *testing.T) {
	cases := []struct {
		rows []any
		want string
	}{
		{nil, "không rỗng"},
		{[]any{"phase"}, "phải là object"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": 1}}, "thiếu field"},
		{[]any{map[string]any{"start_rps": true, "end_rps": 1, "duration_sec": 1}}, "start_rps"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": math.Inf(1), "duration_sec": 1}}, "end_rps"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": -1, "duration_sec": 1}}, "end_rps"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": 1, "duration_sec": 0}}, "duration_sec"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": 1, "duration_sec": 1.5}}, "duration_sec"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": 1, "duration_sec": 1,
			"distribution": "burst"}}, "distribution"},
		{[]any{map[string]any{"start_rps": 0, "end_rps": 1, "duration_sec": 1,
			"distribution": "pause"}}, "pause"},
		{[]any{row(0, 0, 1, "")}, "ít nhất một phase > 0 RPS"},
		{[]any{row(0, 1, 1, ""), row(2, 3, 1, "")}, "không nối"},
	}
	for i, tc := range cases {
		_, err := ParseProfile(tc.rows)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("case %d: err = %v, muốn chứa %q", i, err, tc.want)
		}
	}
}

func TestRawScheduleIsValidatedAndNormalized(t *testing.T) {
	phases, err := ValidateSchedule(
		"rate(60/min) even_arrivals(2 min) rate(2/sec) " +
			"random_arrivals(500 ms) rate(0/sec)")
	if err != nil {
		t.Fatal(err)
	}
	want := []Phase{
		{StartRps: 1.0, EndRps: 2.0, DurationSec: 120.0, Distribution: "even_arrivals"},
		{StartRps: 2.0, EndRps: 0.0, DurationSec: 0.5, Distribution: "random_arrivals"},
	}
	if len(phases) != len(want) {
		t.Fatalf("phases = %+v", phases)
	}
	for i := range want {
		if phases[i] != want[i] {
			t.Errorf("phase %d = %+v, muốn %+v", i, phases[i], want[i])
		}
	}
}

func TestRawScheduleRejectsMalformedOrUnsafeDSL(t *testing.T) {
	cases := []struct {
		schedule string
		want     string
	}{
		{"", "không được rỗng"},
		{"rate(1/sec)", "arrival action"},
		{"rate(1/sec) rate(2/sec)", "arrival action"},
		{"rate(1/sec) burst(1 sec) rate(2/sec)", "token không hợp lệ"},
		{"rate(-1/sec) even_arrivals(1 sec)", "token không hợp lệ"},
		{"rate(1/sec) even_arrivals(0 sec)", "duration"},
		{"rate(1/sec) even_arrivals(1 sec); rm -rf", "token không hợp lệ"},
	}
	for _, tc := range cases {
		_, err := ValidateSchedule(tc.schedule)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("schedule %q: err = %v, muốn chứa %q", tc.schedule, err, tc.want)
		}
	}
}

func TestRawScheduleAllowsActionWithoutTerminalRate(t *testing.T) {
	phases, err := ValidateSchedule("rate(1/sec) random_arrivals(1 sec)")
	if err != nil {
		t.Fatal(err)
	}
	if len(phases) != 1 || phases[0].StartRps != 1.0 || phases[0].EndRps != 1.0 ||
		phases[0].DurationSec != 1.0 || phases[0].Distribution != "random_arrivals" {
		t.Fatalf("phases = %+v", phases)
	}
}

func TestRawScheduleSupportsShorthandCommentsAndPause(t *testing.T) {
	phases, err := ValidateSchedule(`
		/* implicit 0 -> 2/sec ramp */
		random_arrivals(2 seconds) rate(2/sec)
		// Hold, pause, then resume at the prior rate.
		even_arrivals(1 sec) pause(500 ms) random_arrivals(1 sec) rate(0)
	`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Phase{
		{StartRps: 0.0, EndRps: 2.0, DurationSec: 2.0, Distribution: "random_arrivals"},
		{StartRps: 2.0, EndRps: 2.0, DurationSec: 1.0, Distribution: "even_arrivals"},
		{StartRps: 0.0, EndRps: 0.0, DurationSec: 0.5, Distribution: "pause"},
		{StartRps: 2.0, EndRps: 0.0, DurationSec: 1.0, Distribution: "random_arrivals"},
	}
	if len(phases) != len(want) {
		t.Fatalf("phases = %+v", phases)
	}
	for i := range want {
		if phases[i] != want[i] {
			t.Errorf("phase %d = %+v, muốn %+v", i, phases[i], want[i])
		}
	}
}
