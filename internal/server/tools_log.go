package server

import (
	"fmt"
	"os"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/policy"
)

// --- analyze_jmeter_log ---

var logFatalPatterns = [][2]string{
	{"OutOfMemoryError",
		"JVM của JMeter hết heap. Sample sau thời điểm này bị mất hoặc sai. " +
			"Tăng heap qua tham số heap_mb của run_test, hoặc giảm số thread."},
	{"Java heap space",
		"Hết heap. Thường do bật listener ghi response data, hoặc số thread quá lớn " +
			"cho RAM hiện có."},
	{"Error in NonGUIDriver",
		"JMeter không khởi động được test plan — thường là sai đường dẫn file hoặc " +
			"JMX tham chiếu file/plugin không có."},
	{"Could not find the TestPlan class",
		"JMX không có phần tử TestPlan hợp lệ, hoặc file bị hỏng."},
	{"java.net.BindException",
		"Cổng đã bị chiếm (thường là cổng RMI 4445 khi chạy hai test cùng lúc)."},
	{"Address already in use",
		"Cổng đã bị chiếm — có một tiến trình JMeter khác đang chạy."},
	{"Too many open files",
		"Hết file descriptor. Đây là giới hạn của MÁY CHẠY JMETER, không phải của " +
			"server đích — số liệu sau thời điểm này không phản ánh hệ thống bị test."},
	{"CannotResolveClassException",
		"JMeter không deserialize được class trong JMX. Kiểm plugin và dependency trước khi chạy lại."},
	{"ClassNotFoundException",
		"Thiếu plugin/jar mà JMX tham chiếu. Phần tử đó bị bỏ qua âm thầm."},
	{"NoClassDefFoundError",
		"Plugin có thể tồn tại nhưng thiếu dependency hoặc không tương thích với JMeter/JVM."},
	{"An error occurred: ",
		"JMeter báo lỗi khởi tạo."},
}

func groupNameFromZeroThreadLine(ln string) string {
	marker := "for group "
	idx := strings.Index(ln, marker)
	if idx < 0 {
		return ""
	}
	rest := ln[idx+len(marker):]
	end := strings.LastIndex(rest, ".")
	if end >= 0 {
		return strings.TrimSpace(rest[:end])
	}
	return strings.TrimSpace(rest)
}

func lineBelongsToOpenModelGroup(lines []string, zeroThreadIndex int) bool {
	n := len(lines)
	windowEnd := zeroThreadIndex + 5
	if n < windowEnd {
		windowEnd = n
	}
	for j := zeroThreadIndex + 1; j < windowEnd; j++ {
		if strings.Contains(lines[j], "Starting OpenModelThreadGroup#") {
			for k := zeroThreadIndex + 1; k < j; k++ {
				if strings.Contains(lines[k], "Starting ThreadGroup:") {
					return false
				}
			}
			return true
		}
	}
	return false
}

func openModelScheduleAfter(lines []string, zeroThreadIndex int) *string {
	n := len(lines)
	windowEnd := zeroThreadIndex + 5
	if n < windowEnd {
		windowEnd = n
	}
	for j := zeroThreadIndex + 1; j < windowEnd; j++ {
		cand := lines[j]
		if !strings.Contains(cand, "Starting OpenModelThreadGroup#") {
			if strings.Contains(cand, "Starting ThreadGroup:") {
				return nil
			}
			continue
		}
		parts := strings.SplitN(cand, "with schedule", 2)
		if len(parts) == 2 {
			s := strings.TrimSpace(parts[1])
			return &s
		}
		s := ""
		return &s
	}
	return nil
}

func detectZeroThreadFailures(lines []string) []string {
	var failures []string
	for i, ln := range lines {
		if !strings.Contains(ln, "Starting 0 threads") {
			continue
		}
		isOpenModel := lineBelongsToOpenModelGroup(lines, i)
		if !isOpenModel {
			failures = append(failures, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(ln)))
			continue
		}
		schedule := openModelScheduleAfter(lines, i)
		if schedule == nil || *schedule == "" {
			failures = append(failures, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(ln)))
		}
	}
	return failures
}

// AnalyzeJmeterLog parses jmeter.log and reports errors that invalidate results.
func AnalyzeJmeterLog(args map[string]any) map[string]any {
	out, err := analyzeJmeterLogImpl(args)
	if err != nil {
		return errDict(err)
	}
	return out
}

func analyzeJmeterLogImpl(a map[string]any) (map[string]any, error) {
	path, err := policy.Safe(pyStr(mustKeyOr(a, "log_file")), true)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Size() > 64*1024*1024 {
		return nil, fmt.Errorf("File log %.1f MB quá lớn để đọc an toàn.",
			float64(st.Size())/1048576)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := string(data)
	lines := strings.Split(text, "\n")
	maxLines, err := strictInt(mget(a, "max_lines", int64(40)), "max_lines")
	if err != nil {
		return nil, err
	}

	var fatal []map[string]any
	for _, pa := range logFatalPatterns {
		var hits []int
		for i, ln := range lines {
			if strings.Contains(ln, pa[0]) {
				hits = append(hits, i+1)
			}
		}
		if len(hits) > 0 {
			fatal = append(fatal, map[string]any{
				"pattern":     pa[0],
				"occurrences": len(hits),
				"firstLine":   hits[0],
				"advice":      pa[1],
			})
		}
	}
	var errors_, warns []string
	for i, ln := range lines {
		if strings.Contains(ln, " ERROR ") {
			errors_ = append(errors_, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(ln)))
		}
		if strings.Contains(ln, " WARN ") {
			warns = append(warns, fmt.Sprintf("%d: %s", i+1, strings.TrimSpace(ln)))
		}
	}
	zeroThreads := detectZeroThreadFailures(lines)

	var pluginDiagnostics []map[string]any
	tstClass := plugins.JPGC_TST.ClassName
	if strings.Contains(text, tstClass) || strings.Contains(text, strings.ReplaceAll(tstClass, ".", "/")) {
		pluginDiagnostics = plugins.DiagnoseClassLoading(text, []plugins.Requirement{plugins.JPGC_TST})
	}

	var notes []string
	if len(zeroThreads) > 0 {
		notes = append(notes,
			"Có 'Starting 0 threads' thực sự (thread group chạy 0 thread, "+
				"không phải Open Model Thread Group khoẻ mạnh): JMeter không coi "+
				"này là lỗi và vẫn kết thúc thành công với 0 sample. Nguyên nhân "+
				"hay gặp: sai tên property của thread group, hoặc schedule của "+
				"Open Model Thread Group không parse được.")
	}
	if len(fatal) > 0 {
		notes = append(notes,
			"Có lỗi nghiêm trọng trong log. ĐỪNG báo cáo p95/throughput từ lần "+
				"chạy này trước khi xử lý — số liệu không đầy đủ.")
	}
	if len(fatal) == 0 && len(errors_) == 0 {
		notes = append(notes, "Không thấy lỗi nghiêm trọng nào trong log.")
	}
	if zeroThreads == nil {
		zeroThreads = []string{}
	}
	if errors_ == nil {
		errors_ = []string{}
	}
	if warns == nil {
		warns = []string{}
	}
	if pluginDiagnostics == nil {
		pluginDiagnostics = []map[string]any{}
	}
	clip := func(v []string) []string {
		if int64(len(v)) > maxLines {
			return v[:maxLines]
		}
		return v
	}
	return map[string]any{
		"ok":                true,
		"logPath":           path,
		"lineCount":         len(lines),
		"usableResults":     len(fatal) == 0 && len(zeroThreads) == 0,
		"fatalFindings":     fatal,
		"zeroThreadLines":   clip(zeroThreads),
		"errorCount":        len(errors_),
		"warnCount":         len(warns),
		"errorLines":        clip(errors_),
		"warnLines":         clip(warns),
		"pluginDiagnostics": pluginDiagnostics,
		"notes":             notes,
	}, nil
}
