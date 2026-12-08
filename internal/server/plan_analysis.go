package server

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
	"github.com/neko-labs-hq/mcp-jmeter/internal/throughput"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// codeExecClasses lists elements that allow arbitrary code execution.
var codeExecClasses = map[string]bool{
	"JSR223Sampler": true, "JSR223PreProcessor": true, "JSR223PostProcessor": true,
	"JSR223Assertion": true, "JSR223Listener": true, "JSR223Timer": true,
	"BeanShellSampler": true, "BeanShellPreProcessor": true, "BeanShellPostProcessor": true,
	"BeanShellAssertion": true, "BeanShellListener": true, "BeanShellTimer": true,
	"SystemSampler": true,
}

// listenerClasses lists listeners that log every sample to RAM/disk (the #1 OOM cause in non-GUI).
var listenerClasses = map[string]bool{
	"ViewResultsFullVisualizer": true, "ResultCollector": true, "TableVisualizer": true,
	"GraphVisualizer": true, "SummaryReport": true, "StatVisualizer": true,
	"AssertionVisualizer": true, "ViewResultsTree": true,
}

var assertionClasses = map[string]bool{
	"ResponseAssertion": true, "DurationAssertion": true, "SizeAssertion": true,
	"JSONPathAssertion": true, "XPathAssertion": true, "XPath2Assertion": true,
	"MD5HexAssertion": true, "HTMLAssertion": true, "SMIMEAssertion": true,
	"JSR223Assertion": true, "BeanShellAssertion": true, "CompareAssertion": true,
	"XMLAssertion": true, "XMLSchemaAssertion": true, "JSONPathAssertionGui": true,
}

var threadGroupClasses = map[string]bool{
	"ThreadGroup": true, "OpenModelThreadGroup": true,
	"SetupThreadGroup": true, "PostThreadGroup": true,
}

// AnalyzeTestPlan inspects an existing .jmx file and reports issues without running JMeter.
func AnalyzeTestPlan(args map[string]any) map[string]any {
	out, err := analyzeTestPlanImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func analyzeTestPlanImpl(a map[string]any) (map[string]any, error) {
	path, err := policy.Safe(pyStr(mustKeyOr(a, "jmx_file")), true)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		return nil, err
	}

	var problems []map[string]any
	info := map[string]any{}
	add := func(severity, message, element string) {
		problems = append(problems, map[string]any{
			"severity": severity, "element": element, "message": message,
		})
	}

	allEls := root.Iter()
	requiredPlugins := plugins.RequirementsFromRoot(root)
	if len(requiredPlugins) > 0 {
		var ids []string
		for _, r := range requiredPlugins {
			ids = append(ids, r.PluginID)
		}
		info["requiredPlugins"] = ids
	}

	parentOf := map[*xmlutil.Elem]*xmlutil.Elem{}
	for _, p := range allEls {
		for _, c := range p.Children {
			parentOf[c] = p
		}
	}

	// ownerOf resolves the logical parent element. Children of X live in the hashTree
	// immediately following X, not inside X — walk up past the hashTree and take the preceding element.
	ownerOf := func(el *xmlutil.Elem) *xmlutil.Elem {
		container := parentOf[el]
		if container == nil {
			return nil
		}
		if container.Tag != "hashTree" {
			return container
		}
		grand := parentOf[container]
		if grand == nil {
			return nil
		}
		idx := -1
		for i, kid := range grand.Children {
			if kid == container {
				idx = i
				break
			}
		}
		if idx < 0 {
			return nil
		}
		for i := idx - 1; i >= 0; i-- {
			if grand.Children[i].Tag != "hashTree" {
				return grand.Children[i]
			}
		}
		return nil
	}

	var enabledChainOk func(el *xmlutil.Elem) bool
	enabledChainOk = func(el *xmlutil.Elem) bool {
		if el.Get("enabled") == "false" {
			return false
		}
		cur := el
		for guard := 0; guard < 64; guard++ {
			owner := ownerOf(cur)
			if owner == nil {
				return true
			}
			if owner.Get("enabled") == "false" {
				return false
			}
			cur = owner
		}
		return true
	}

	for _, e := range allEls {
		if e.Get("enabled") == "false" && e.Get("testname") != "" {
			add("warning",
				fmt.Sprintf("Phần tử %q (%s) đang enabled=\"false\" — nằm "+
					"trong file nhưng KHÔNG chạy. Người đọc file dễ tưởng nó có tác dụng.",
					e.Get("testname"), e.Tag), e.Tag)
		}
	}

	var active []*xmlutil.Elem
	for _, e := range allEls {
		if enabledChainOk(e) {
			active = append(active, e)
		}
	}

	var threadGroups, samplers, assertions, listeners, codeExec []*xmlutil.Elem
	for _, e := range active {
		tc := e.Get("testclass")
		switch {
		case threadGroupClasses[tc]:
			threadGroups = append(threadGroups, e)
		case tc == "HTTPSamplerProxy":
			samplers = append(samplers, e)
		}
		if assertionClasses[tc] {
			assertions = append(assertions, e)
		}
		if listenerClasses[tc] {
			listeners = append(listeners, e)
		}
		if codeExecClasses[tc] {
			codeExec = append(codeExec, e)
		}
	}

	info["threadGroupCount"] = len(threadGroups)
	info["httpSamplerCount"] = len(samplers)
	info["assertionCount"] = len(assertions)
	info["listenerCount"] = len(listeners)

	if len(threadGroups) == 0 {
		add("error", "Không có thread group nào đang bật — test sẽ không chạy gì.", "")
	}
	if len(samplers) == 0 {
		add("error", "Không có HTTP sampler nào đang bật.", "")
	}
	if len(assertions) == 0 {
		add("error",
			"KHÔNG CÓ ASSERTION NÀO. Cột 'success' của JTL chỉ nhìn HTTP status, "+
				"nên API trả 200 kèm body lỗi vẫn được tính là thành công: errorPct "+
				"ra 0.00% trong khi 100% giao dịch nghiệp vụ thất bại, và p95 đo được "+
				"là p95 của response lỗi (thường nhanh hơn response thật).", "")
	}

	for _, coll := range active {
		if coll.Tag != "collectionProp" {
			continue
		}
		nm := coll.Get("name")
		if nm == "Assertion.test_strings" {
			add("error",
				"Có collectionProp tên 'Assertion.test_strings' (viết đúng chính "+
					"tả). JMeter đọc key 'Asserion.test_strings' — THIẾU một chữ 't' "+
					"— nên danh sách pattern sẽ RỖNG: assertion tồn tại, không báo "+
					"lỗi, và không kiểm tra gì cả. Mọi sample sẽ pass.",
				"collectionProp")
		} else if nm == "Asserion.test_strings" && len(coll.Children) == 0 {
			add("error",
				"ResponseAssertion có danh sách pattern rỗng — nó không kiểm "+
					"tra gì. Xoá nó đi hoặc thêm pattern.",
				"collectionProp")
		}
	}

	for _, el := range active {
		if el.Tag == "boolProp" && el.Get("name") == "Assertion.assume_success" {
			if strings.ToLower(strings.TrimSpace(el.Text)) == "true" {
				add("error",
					"Có assertion bật assume_success=true: JMeter ép sample thành "+
						"THÀNH CÔNG bất kể assertion fail. Nó vô hiệu hoá đúng thứ "+
						"assertion được thêm vào để phát hiện.",
					"boolProp")
			}
		}
	}

	if len(listeners) > 0 {
		names := map[string]bool{}
		for _, e := range listeners {
			n := e.Get("testname")
			if n == "" {
				n = e.Tag
			}
			names[n] = true
		}
		var list []string
		for n := range names {
			list = append(list, n)
		}
		sort.Strings(list)
		add("warning",
			fmt.Sprintf("Có %d listener đang bật (%s). Chạy non-GUI thì "+
				"listener chỉ làm chậm và ngốn RAM — đây là nguyên nhân "+
				"OutOfMemoryError phổ biến nhất. Số liệu nên lấy từ JTL, không cần "+
				"listener.", len(listeners), strings.Join(list, ", ")), "")
	}

	if len(codeExec) > 0 {
		names := map[string]bool{}
		for _, e := range codeExec {
			names[e.Get("testclass")] = true
		}
		var list []string
		for n := range names {
			list = append(list, n)
		}
		sort.Strings(list)
		add("error",
			fmt.Sprintf("Có phần tử thực thi mã tuỳ ý: %s. Chúng chạy code/lệnh hệ điều "+
				"hành với quyền của tiến trình JMeter. Chỉ chạy file JMX này nếu bạn "+
				"tự viết và đã đọc kỹ nội dung script bên trong.", strings.Join(list, ", ")), "")
	}

	// Thread group: ramp vs duration, infinite loops without scheduler.
	for _, tg := range threadGroups {
		if tg.Get("testclass") != "ThreadGroup" {
			continue
		}
		name := tg.Get("testname")
		if name == "" {
			name = "ThreadGroup"
		}
		props := map[string]string{}
		for _, p := range tg.Children {
			switch p.Tag {
			case "stringProp", "boolProp", "intProp", "longProp":
				props[p.Get("name")] = strings.TrimSpace(p.Text)
			}
		}
		num := func(key string) *float64 {
			raw, ok := props[key]
			if !ok || raw == "" {
				return nil
			}
			f, err := strconv.ParseFloat(raw, 64)
			if err != nil {
				return nil
			}
			return &f
		}
		n := num("ThreadGroup.num_threads")
		ramp := num("ThreadGroup.ramp_time")
		dur := num("ThreadGroup.duration")
		scheduler := strings.ToLower(props["ThreadGroup.scheduler"]) == "true"
		delay := num("ThreadGroup.delay")

		if n != nil && ramp != nil && *n >= 1 {
			lastStart := *ramp * (*n - 1) / *n
			if scheduler && dur != nil {
				if lastStart >= *dur {
					add("error",
						fmt.Sprintf("%s: thread cuối bắt đầu ở giây %.1f nhưng "+
							"duration=%.0fs. Test kết thúc trước khi đủ tải — "+
							"không bao giờ đạt số thread khai báo.", name, lastStart, *dur), "")
				} else if lastStart > *dur*0.5 {
					add("warning",
						fmt.Sprintf("%s: ramp chiếm %.0f%% thời "+
							"lượng, phần steady-state rất ngắn.", name, lastStart / *dur * 100), "")
				}
			}
			if *ramp == 0 && *n > 1 {
				add("warning",
					fmt.Sprintf("%s: ramp_time=0 với %.0f thread — tất cả khởi động "+
						"cùng lúc. Đây là spike test, không phải load test; kết nối "+
						"đồng loạt có thể làm chính JMeter thành điểm nghẽn.", name, *n), "")
			}
		}
		if scheduler && (dur == nil || *dur <= 0) {
			add("error",
				fmt.Sprintf("%s: scheduler=true nhưng duration trống/0. JMeter sẽ ném "+
					"JMeterStopTestException và test dừng ngay.", name), "")
		}
		if delay != nil && !scheduler {
			add("warning",
				fmt.Sprintf("%s: có ThreadGroup.delay=%.0f nhưng scheduler=false. "+
					"JMeter BỎ QUA delay hoàn toàn khi scheduler tắt — nhóm này sẽ "+
					"khởi động ngay, không hoãn.", name, *delay), "")
		}

		// Loop controller — elementProp with name=ThreadGroup.main_controller.
		var loopsEl *xmlutil.Elem
		for _, d := range tg.Iter() {
			if d.Get("name") == "ThreadGroup.main_controller" {
				loopsEl = d
				break
			}
		}
		if loopsEl != nil {
			var cont, lp *xmlutil.Elem
			for _, c := range loopsEl.Children {
				if c.Tag == "boolProp" && c.Get("name") == "LoopController.continue_forever" {
					cont = c
				}
				if c.Tag == "stringProp" && c.Get("name") == "LoopController.loops" {
					lp = c
				}
			}
			lpVal := ""
			if lp != nil {
				lpVal = strings.TrimSpace(lp.Text)
			}
			forever := cont != nil && strings.ToLower(strings.TrimSpace(cont.Text)) == "true"
			if (lpVal == "-1" || forever) && !scheduler {
				add("error",
					fmt.Sprintf("%s: vòng lặp vô hạn mà scheduler=false — test chạy mãi "+
						"không tự dừng.", name), "")
			}
		}
	}

	// CSV Data Set.
	for _, cs := range active {
		if cs.Get("testclass") != "CSVDataSet" {
			continue
		}
		props := map[string]string{}
		for _, p := range cs.Children {
			props[p.Get("name")] = strings.TrimSpace(p.Text)
		}
		recycle := strings.ToLower(props["recycle"]) == "true"
		stop := strings.ToLower(props["stopThread"]) == "true"
		fn := props["filename"]
		if !recycle && !stop {
			add("warning",
				fmt.Sprintf("CSV %q: recycle=false và stopThread=false. Hết dữ liệu thì "+
					"JMeter giữ giá trị dòng CUỐI và mọi thread bắn trùng nhau — cache "+
					"server sẽ cho p95 đẹp giả.", fn), "")
		}
		if !recycle && stop {
			add("warning",
				fmt.Sprintf("CSV %q: recycle=false + stopThread=true. Nếu số dòng ít hơn "+
					"tổng iteration thì thread sẽ CHẾT LẶNG giữa test, concurrency "+
					"thực tế thấp hơn khai báo mà không có cảnh báo.", fn), "")
		}
		if fn != "" && !filepath.IsAbs(fn) {
			add("info",
				fmt.Sprintf("CSV %q là đường dẫn tương đối — JMeter resolve theo thư mục "+
					"chứa file .jmx, không theo cwd.", fn), "")
		}
	}

	// Constant Throughput Timer: calcMode.
	for _, t := range active {
		if t.Get("testclass") != "ConstantThroughputTimer" {
			continue
		}
		var mode *int64
		for _, p := range t.Children {
			if p.Get("name") == "ConstantThroughputTimer.calcMode" {
				if v, err := strconv.ParseInt(strings.TrimSpace(p.Text), 10, 64); err == nil {
					mode = &v
				}
			}
		}
		if mode != nil && *mode == 0 {
			add("warning",
				"ConstantThroughputTimer dùng calcMode=0 ('this thread only'): "+
					"con số throughput được nhân với số thread. Với 10 thread thì "+
					"600/phút thành 6000/phút.", "")
		}
	}

	// Throughput Shaping Timer (jpgc-tst).
	var shapingProfiles []map[string]any
	var activeShaping []*xmlutil.Elem
	for _, timer := range active {
		if throughput.IsTstElement(timer) {
			activeShaping = append(activeShaping, timer)
		}
	}
	for _, timer := range activeShaping {
		profile, err := throughput.ParseTstElement(timer)
		if err != nil {
			add("error", err.Error(), timer.Tag)
			continue
		}
		peak := profile.PeakRps()
		var peakVal any
		if peak == float64(int64(peak)) {
			peakVal = int64(peak)
		} else {
			peakVal = peak
		}
		shapingProfiles = append(shapingProfiles, map[string]any{
			"name":             profile.Name,
			"schedule":         profile.ScheduleDicts(false),
			"totalDurationSec": profile.TotalDurationSec(),
			"peakRps":          peakVal,
		})
	}
	if len(shapingProfiles) > 0 {
		info["throughputShapingTimers"] = shapingProfiles
	}
	if len(activeShaping) > 0 {
		add("info",
			"Test plan dùng Throughput Shaping Timer (jpgc-tst). Timer chỉ "+
				"throttle sample starts và không tạo thêm thread; gọi "+
				"check_throughput_profile để xác nhận RPS thực tế sau khi chạy.",
			plugins.JPGC_TST.ClassName)
	}

	// Extractor match_number=0 means RANDOM, not 'first match'.
	for _, ex := range active {
		tc := ex.Get("testclass")
		if tc != "RegexExtractor" && tc != "BoundaryExtractor" && tc != "JSONPostProcessor" {
			continue
		}
		for _, p := range ex.Children {
			nm := p.Get("name")
			if strings.HasSuffix(nm, "match_number") || strings.HasSuffix(nm, "match_numbers") {
				if strings.TrimSpace(p.Text) == "0" {
					add("warning",
						fmt.Sprintf("%s (%s) có match_number=0. Giá trị 0 "+
							"nghĩa là CHỌN NGẪU NHIÊN trong các kết quả khớp, không "+
							"phải 'lấy cái đầu tiên' (đó là 1). Kết quả test sẽ không "+
							"tái lập được.", tc, ex.Get("testname")), "")
				}
			}
		}
	}

	errCount, warnCount := 0, 0
	for _, p := range problems {
		switch p["severity"] {
		case "error":
			errCount++
		case "warning":
			warnCount++
		}
	}
	verdict := "Không phát hiện vấn đề nào trong các phép kiểm hiện có."
	if errCount > 0 {
		verdict = "Có lỗi cần sửa trước khi tin số liệu."
	} else if warnCount > 0 {
		verdict = "Chạy được, nhưng có điểm nên xem lại."
	}
	if problems == nil {
		problems = []map[string]any{}
	}
	return map[string]any{
		"ok":           true,
		"path":         path,
		"summary":      info,
		"errorCount":   errCount,
		"warningCount": warnCount,
		"problems":     problems,
		"verdict":      verdict,
	}, nil
}
