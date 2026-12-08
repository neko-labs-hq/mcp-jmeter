package server

import (
	"fmt"
	"math"
	"os"
	"strings"
	"sync"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jmx"
	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/runner"
	"github.com/neko-labs-hq/mcp-jmeter/internal/throughput"
)

// errDict formats errors like Python's _err: {"ok": False, "error": "TypeName: message"}.
func errDict(err error) map[string]any {
	typeName := "Error"
	switch err.(type) {
	case *jmx.BuildError:
		typeName = "JmxBuildError"
	case *jtl.ParseError:
		typeName = "JtlParseError"
	case *runner.NotFoundError:
		typeName = "JMeterNotFound"
	case *runner.RunError:
		typeName = "JMeterRunError"
	case *throughput.ProfileError:
		typeName = "ThroughputProfileError"
	case *loadmodel.Error:
		typeName = "OpenModelError"
	default:
		typeName = "ValueError"
	}
	return map[string]any{"ok": false, "error": fmt.Sprintf("%s: %s", typeName, err.Error())}
}

// JmeterInfo checks the environment: JMeter binary, version, and workdir.
func JmeterInfo() map[string]any {
	allowed := policy.AllowedHosts()
	workdir, werr := policy.Workdir()
	out := map[string]any{
		"ok":           werr == nil,
		"workdir":      workdir,
		"runAllowed":   policy.RunAllowed(),
		"allowedHosts": allowed,
		"env": map[string]any{
			"JMETER_HOME": envOrNil("JMETER_HOME"),
			"JMETER_BIN":  envOrNil("JMETER_BIN"),
		},
	}
	if allowed == nil {
		out["hostGuard"] = "JMETER_MCP_ALLOWED_HOSTS chưa đặt: create_test_plan nhận MỌI host. " +
			"500 thread bắn vào một domain bạn không sở hữu là tấn công từ chối " +
			"dịch vụ, bất kể ý định. Nên đặt allow-list."
	} else {
		out["hostGuard"] = fmt.Sprintf("Chỉ cho phép %d host: %s", len(allowed), strings.Join(allowed, ", "))
	}

	exe, err := runner.FindJmeter("")
	if err != nil {
		out["ok"] = false
		out["error"] = fmt.Sprintf("JMeterNotFound: %s", err.Error())
		return out
	}
	out["jmeterLauncher"] = exe
	version, err := runner.JmeterVersion(exe, 60)
	if err != nil {
		out["ok"] = false
		out["error"] = fmt.Sprintf("%s: %s", errorTypeName(err), err.Error())
		return out
	}
	out["jmeterVersion"] = version
	tstStatus := plugins.ProbePlugin(exe, plugins.JPGC_TST, nil, "")
	out["plugins"] = map[string]any{
		plugins.JPGC_TST.PluginID: tstStatus.AsDict(),
	}
	return out
}

// ListPlugins probes every plugin in the registry and reports installed/missing/unknown
// with install hints, extending jmeter_info's jpgc-tst check to the full registry.
func ListPlugins() map[string]any {
	out := map[string]any{"ok": true}
	exe, err := runner.FindJmeter("")
	if err != nil {
		out["ok"] = false
		out["error"] = fmt.Sprintf("JMeterNotFound: %s", err.Error())
		return out
	}
	out["jmeterLauncher"] = exe
	list := []map[string]any{}
	for _, req := range plugins.Requirements() {
		list = append(list, plugins.ProbePlugin(exe, req, nil, "").AsDict())
	}
	out["plugins"] = list
	return out
}

func envOrNil(k string) any {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return nil
}

func errorTypeName(err error) string {
	switch err.(type) {
	case *jmx.BuildError:
		return "JmxBuildError"
	case *jtl.ParseError:
		return "JtlParseError"
	case *runner.NotFoundError:
		return "JMeterNotFound"
	case *runner.RunError:
		return "JMeterRunError"
	case *throughput.ProfileError:
		return "ThroughputProfileError"
	case *loadmodel.Error:
		return "OpenModelError"
	default:
		return "ValueError"
	}
}

// runAdmission is the MCP-side admission semaphore for JMETER_MCP_MAX_CONCURRENT_RUNS.
//
// This is an extra fast-fail layer, NOT the real JVM limit: the authoritative
// limit is runner.runSlots (channel semaphore in internal/runner, default 2,
// queuing up to JMETER_MCP_RUN_QUEUE_TIMEOUT_SEC before failing) — it applies
// to all runner.RunTest/GenerateReport calls including the worker executor.
// This layer only adds "reject immediately" behavior for MCP tools when an
// operator sets a cap, so clients do not wait in the runner queue. Unset or
// invalid env disables this layer (runner still enforces its default cap).
var runAdmission = struct {
	mu      sync.Mutex
	running int
}{}

// acquireRunAdmission acquires 1 admission slot and returns a release func (no-op
// when cap is disabled). Exceeding the cap fails immediately without queuing.
func acquireRunAdmission() (func(), error) {
	lim := policy.MaxConcurrentRuns()
	if lim <= 0 {
		return func() {}, nil
	}
	runAdmission.mu.Lock()
	defer runAdmission.mu.Unlock()
	if runAdmission.running >= lim {
		return nil, fmt.Errorf("JMETER_MCP_MAX_CONCURRENT_RUNS=%d: đã có %d JVM JMeter đang chạy. "+
			"Chờ run kết thúc hoặc tăng cap.", lim, runAdmission.running)
	}
	runAdmission.running++
	return func() {
		runAdmission.mu.Lock()
		runAdmission.running--
		runAdmission.mu.Unlock()
	}, nil
}

// round — Python round(v, digits): half-to-even.
func round(v float64, digits int) float64 {
	p := math.Pow(10, float64(digits))
	return math.RoundToEven(v*p) / p
}
