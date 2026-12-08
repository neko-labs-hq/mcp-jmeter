// Package plugins detects JMeter plugins required by a test plan without auto-installing them.
//
// Plugins Manager installs plugins into lib/ext, but JAR filenames include versions
// and can vary. Preflight looks up the actual class entry on the classpath.
// Three statuses exist: available | missing | unknown (unknown never blocks execution).
package plugins

import (
	"archive/zip"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// Requirement describes a plugin via its characteristic class entry.
type Requirement struct {
	PluginID       string
	ClassName      string
	ExtraClasses   []string // other classes in the same plugin (e.g., ParallelHTTPSampler)
	InstallCommand string
}

// ClassEntry returns the class path inside a JAR.
func (r Requirement) ClassEntry() string {
	return strings.ReplaceAll(r.ClassName, ".", "/") + ".class"
}

// Status holds the preflight result for a requirement.
type Status struct {
	Requirement   Requirement
	Status        string // available | missing | unknown
	JmeterHome    *string
	ClassLocation *string
	Detail        string
}

// AsDict returns a map matching Python's as_dict().
func (s *Status) AsDict() map[string]any {
	var home, loc any
	if s.JmeterHome != nil {
		home = *s.JmeterHome
	}
	if s.ClassLocation != nil {
		loc = *s.ClassLocation
	}
	return map[string]any{
		"pluginId":       s.Requirement.PluginID,
		"className":      s.Requirement.ClassName,
		"status":         s.Status,
		"jmeterHome":     home,
		"classLocation":  loc,
		"installCommand": s.Requirement.InstallCommand,
		"detail":         s.Detail,
	}
}

// JPGC_TST is the Throughput Shaping Timer plugin.
var JPGC_TST = Requirement{
	PluginID:       "jpgc-tst",
	ClassName:      "kg.apc.jmeter.timers.VariableThroughputTimer",
	InstallCommand: "PluginsManagerCMD install jpgc-tst",
}

// JPGC_CASUTG is the Concurrency Thread Group plugin (staged closed-model ramp).
var JPGC_CASUTG = Requirement{
	PluginID:       "jpgc-casutg",
	ClassName:      "com.blazemeter.jmeter.threads.concurrency.ConcurrencyThreadGroup",
	InstallCommand: "PluginsManagerCMD install jpgc-casutg",
}

// BZM_PARALLEL is the Parallel Controller & Sampler plugin (Blazemeter, bzm-parallel).
// Its JMX element is ParallelSampler; ParallelHTTPSampler is in the same plugin.
var BZM_PARALLEL = Requirement{
	PluginID:       "bzm-parallel",
	ClassName:      "com.blazemeter.jmeter.controller.ParallelSampler",
	ExtraClasses:   []string{"com.blazemeter.jmeter.http.ParallelHTTPSampler"},
	InstallCommand: "PluginsManagerCMD install bzm-parallel",
}

// JPGC_DUMMY is the Dummy Sampler plugin (synthetic responses for CI/smoke tests).
var JPGC_DUMMY = Requirement{
	PluginID:       "jpgc-dummy",
	ClassName:      "kg.apc.jmeter.samplers.DummySampler",
	InstallCommand: "PluginsManagerCMD install jpgc-dummy",
}

var requirements = []Requirement{JPGC_TST, JPGC_CASUTG, BZM_PARALLEL, JPGC_DUMMY}

// Requirements returns a copy of the registry for probing (list_plugins)
// and detection in arbitrary JMX plans (RequirementsFromRoot).
func Requirements() []Requirement {
	return append([]Requirement(nil), requirements...)
}

var classLoadSignatures = []string{
	"CannotResolveClassException",
	"ClassNotFoundException",
	"NoClassDefFoundError",
}

// ElementMatchesRequirement matches the concrete XML type JMeter uses to
// deserialize a TestElement.
//
// JMeter prefers the "class" attribute and falls back to the node alias/tag.
// "testclass" is only restore metadata and must not match alone on generic tags
// such as <Timer>.
func ElementMatchesRequirement(element *xmlutil.Elem, requirement Requirement) bool {
	tag := element.Local()
	concrete := element.Get("class")
	if concrete == "" {
		concrete = tag
	}
	classNames := append([]string{requirement.ClassName}, requirement.ExtraClasses...)
	for _, className := range classNames {
		if concrete == className {
			return true
		}
	}
	_, hasClass := element.GetOk("class")
	if hasClass {
		return false
	}
	for _, className := range classNames {
		short := className
		if i := strings.LastIndex(short, "."); i >= 0 {
			short = short[i+1:]
		}
		if tag == short && element.Get("testclass") == className {
			return true
		}
	}
	return false
}

// RequirementsFromRoot returns plugins needed to deserialize JMX, including disabled elements.
func RequirementsFromRoot(root *xmlutil.Elem) []Requirement {
	found := map[string]bool{}
	for _, element := range root.Iter() {
		for _, req := range requirements {
			if !found[req.PluginID] && ElementMatchesRequirement(element, req) {
				found[req.PluginID] = true
			}
		}
	}
	var out []Requirement
	for _, req := range requirements {
		if found[req.PluginID] {
			out = append(out, req)
		}
	}
	return out
}

// RequirementsFromJmx parses a JMX file and runs RequirementsFromRoot.
func RequirementsFromJmx(path string) ([]Requirement, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		return nil, err
	}
	return RequirementsFromRoot(root), nil
}

// JmeterHomeFromLauncher infers JMETER_HOME when the launcher resides under <home>/bin.
func JmeterHomeFromLauncher(launcher string) *string {
	p, err := filepath.Abs(launcher)
	if err != nil {
		return nil
	}
	if !strings.EqualFold(filepath.Base(filepath.Dir(p)), "bin") {
		return nil
	}
	home := filepath.Dir(filepath.Dir(p))
	if st, err := os.Stat(filepath.Join(home, "lib")); err != nil || !st.IsDir() {
		return nil
	}
	return &home
}

func activeProperty(path string, names []string) bool {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false
		}
		return true // if unreadable, do not conclude missing
	}
	wanted := map[string]bool{}
	for _, n := range names {
		wanted[n] = true
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "!") {
			continue
		}
		kv := strings.SplitN(line, "=", 2)
		if len(kv) != 2 {
			continue
		}
		if wanted[strings.TrimSpace(kv[0])] && strings.TrimSpace(kv[1]) != "" {
			return true
		}
	}
	return false
}

func hasExternalClasspath(home string) bool {
	names := []string{"user.classpath", "search_paths", "plugin_dependency_paths"}
	for _, filename := range []string{"jmeter.properties", "user.properties"} {
		if activeProperty(filepath.Join(home, "bin", filename), names) {
			return true
		}
	}
	return false
}

// runtimeClasspathPaths extracts per-invocation -J classpath entries.
func runtimeClasspathPaths(properties map[string]string, workingDir string) ([]string, bool) {
	if len(properties) == 0 {
		return nil, false
	}
	var base string
	if workingDir != "" {
		if abs, err := filepath.Abs(workingDir); err == nil {
			base = abs
		}
	}
	var paths []string
	configured := false
	for _, name := range []string{"search_paths", "user.classpath", "plugin_dependency_paths"} {
		value := strings.TrimSpace(properties[name])
		if value == "" {
			continue
		}
		configured = true
		sep := ";"
		if name == "user.classpath" {
			sep = string(os.PathListSeparator)
		}
		for _, raw := range strings.Split(value, sep) {
			raw = strings.TrimSpace(raw)
			if raw == "" {
				continue
			}
			p := raw
			if !filepath.IsAbs(p) && base != "" {
				p = filepath.Join(base, p)
			}
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			paths = append(paths, p)
		}
	}
	return paths, configured
}

// ProbePlugin searches for a plugin along the classpath JMeter 5.6.3 uses.
//
// Standard layout only auto-loads lowercase *.jar files in lib, lib/ext, and
// lib/junit order. Per-invocation -J classpaths are also checked; any ambiguity
// yields unknown.
func ProbePlugin(launcher string, requirement Requirement, properties map[string]string, workingDir string) *Status {
	home := JmeterHomeFromLauncher(launcher)
	if home == nil {
		return &Status{
			Requirement: requirement,
			Status:      "unknown",
			Detail:      "Launcher không nằm trong cây <JMETER_HOME>/bin chuẩn.",
		}
	}

	entry := requirement.ClassEntry()
	var matches []string
	var unreadable []string

	scanArchive := func(archive string) {
		zf, err := zip.OpenReader(archive)
		if err != nil {
			unreadable = append(unreadable, archive)
			return
		}
		defer zf.Close()
		for _, f := range zf.File {
			if f.Name == entry {
				matches = append(matches, archive+"!/"+entry)
				return
			}
		}
	}

	var scanDirectory func(root string, allowLoose bool)
	scanDirectory = func(root string, allowLoose bool) {
		st, err := os.Stat(root)
		if err != nil || !st.IsDir() {
			return
		}
		if allowLoose {
			loose := filepath.Join(root, filepath.FromSlash(entry))
			if st, err := os.Stat(loose); err == nil && st.Mode().IsRegular() {
				matches = append(matches, loose)
			}
		}
		entries, err := os.ReadDir(root)
		if err != nil {
			unreadable = append(unreadable, root)
			return
		}
		var archives []string
		for _, e := range entries {
			if e.Type().IsRegular() && strings.HasSuffix(e.Name(), ".jar") {
				archives = append(archives, filepath.Join(root, e.Name()))
			}
		}
		sort.Strings(archives)
		for _, a := range archives {
			scanArchive(a)
		}
	}

	// Order matches JMeter 5.6.3 NewDriver.
	for _, root := range []string{
		filepath.Join(*home, "lib"),
		filepath.Join(*home, "lib", "ext"),
		filepath.Join(*home, "lib", "junit"),
	} {
		scanDirectory(root, false)
	}

	runtimePaths, runtimeClasspath := runtimeClasspathPaths(properties, workingDir)
	for _, p := range runtimePaths {
		if st, err := os.Stat(p); err == nil && st.IsDir() {
			scanDirectory(p, true)
		} else if err == nil && strings.HasSuffix(filepath.Base(p), ".jar") {
			scanArchive(p)
		} else {
			unreadable = append(unreadable, p)
		}
	}

	homeStr := *home
	if len(unreadable) > 0 {
		detail := "không đọc/đối chiếu được: " + strings.Join(unreadable[:min(5, len(unreadable))], ", ")
		var loc *string
		if len(matches) > 0 {
			detail += "; đồng thời tìm thấy class ở " + matches[0]
			loc = &matches[0]
		}
		return &Status{Requirement: requirement, Status: "unknown", JmeterHome: &homeStr, ClassLocation: loc, Detail: detail}
	}

	if len(matches) > 1 {
		loc := matches[0]
		return &Status{
			Requirement:   requirement,
			Status:        "unknown",
			JmeterHome:    &homeStr,
			ClassLocation: &loc,
			Detail: "Class xuất hiện nhiều lần trong classpath; JMeter sẽ chọn theo thứ " +
				"tự load và có thể gặp xung đột: " + strings.Join(matches[:min(5, len(matches))], ", "),
		}
	}

	if len(matches) == 1 {
		loc := matches[0]
		return &Status{
			Requirement:   requirement,
			Status:        "available",
			JmeterHome:    &homeStr,
			ClassLocation: &loc,
			Detail:        "Tìm thấy class entry trong classpath JMeter.",
		}
	}

	if runtimeClasspath || hasExternalClasspath(homeStr) {
		var reasons []string
		if runtimeClasspath {
			reasons = append(reasons, "có classpath -J của lần chạy")
		}
		if hasExternalClasspath(homeStr) {
			reasons = append(reasons, "có external classpath trong properties")
		}
		return &Status{
			Requirement: requirement,
			Status:      "unknown",
			JmeterHome:  &homeStr,
			Detail:      strings.Join(reasons, "; ") + "; không thể kết luận missing an toàn",
		}
	}

	return &Status{
		Requirement: requirement,
		Status:      "missing",
		JmeterHome:  &homeStr,
		Detail:      fmt.Sprintf("Không tìm thấy %s trong lib, lib/ext hoặc lib/junit.", entry),
	}
}

// MissingPluginMessage builds the error message when a required plugin is missing.
func MissingPluginMessage(status *Status) string {
	req := status.Requirement
	home := ""
	if status.JmeterHome != nil {
		home = *status.JmeterHome
	}
	return fmt.Sprintf(
		"Test plan cần plugin %s nhưng không tìm thấy class %s trong JMeter %s. "+
			"Cài thủ công bằng: %s. "+
			"MCP không tự cài plugin hoặc thay đổi bản JMeter của bạn.",
		req.PluginID, req.ClassName, home, req.InstallCommand)
}

// DiagnoseClassLoading turns Java class-loading errors into structured plugin guidance.
func DiagnoseClassLoading(output string, reqs []Requirement) []map[string]any {
	if output == "" {
		return nil
	}
	has := false
	for _, sig := range classLoadSignatures {
		if strings.Contains(output, sig) {
			has = true
			break
		}
	}
	if !has {
		return nil
	}
	var diagnostics []map[string]any
	for _, req := range reqs {
		dotted := req.ClassName
		slashed := strings.ReplaceAll(dotted, ".", "/")
		directlyNamed := strings.Contains(output, dotted) || strings.Contains(output, slashed)
		var message string
		if directlyNamed {
			message = fmt.Sprintf("JMeter không load được class của %s. ", req.PluginID)
		} else {
			message = fmt.Sprintf("JMeter lỗi liên kết class khi test plan cần %s. ", req.PluginID)
		}
		message += fmt.Sprintf("Xác nhận plugin/dependency rồi cài thủ công bằng: %s. MCP không tự cài plugin.", req.InstallCommand)
		diagnostics = append(diagnostics, map[string]any{
			"kind":           "plugin-class-loading",
			"pluginId":       req.PluginID,
			"className":      req.ClassName,
			"installCommand": req.InstallCommand,
			"message":        message,
		})
	}
	return diagnostics
}
