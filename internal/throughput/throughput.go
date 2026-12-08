// Package throughput compares target RPS from a Throughput Shaping Timer (or
// Open Model Thread Group arrival rates) against sample starts in a JTL.
package throughput

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/jtl"
	"github.com/neko-labs-hq/mcp-jmeter/internal/loadmodel"
	"github.com/neko-labs-hq/mcp-jmeter/internal/plugins"
	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// MaxProfileBuckets caps the maximum number of returned buckets.
const MaxProfileBuckets = 10000

// ProfileError represents a throughput profile validation or evaluation error.
type ProfileError struct{ Msg string }

func (e *ProfileError) Error() string { return e.Msg }

func perr(format string, args ...any) *ProfileError {
	return &ProfileError{Msg: fmt.Sprintf(format, args...)}
}

// IsTstElement reports whether element is a Throughput Shaping Timer.
func IsTstElement(e *xmlutil.Elem) bool {
	return plugins.ElementMatchesRequirement(e, plugins.JPGC_TST)
}

func jsonNumber(v float64) any {
	if v == math.Trunc(v) {
		return int64(v)
	}
	return v
}

// Step represents a linear profile segment (TST or Open Model).
type Step struct {
	StartRps     float64
	EndRps       float64
	DurationSec  float64
	Distribution string // "" for TST; random|even|pause for Open Model
}

// Profile holds a parsed RPS schedule.
type Profile struct {
	Name  string
	Steps []Step
}

// TotalDurationSec returns the total profile duration in seconds.
func (p *Profile) TotalDurationSec() float64 {
	var t float64
	for _, s := range p.Steps {
		t += s.DurationSec
	}
	return t
}

// PeakRps returns the peak RPS across all profile steps.
func (p *Profile) PeakRps() float64 {
	peak := 0.0
	for _, s := range p.Steps {
		if s.StartRps > peak {
			peak = s.StartRps
		}
		if s.EndRps > peak {
			peak = s.EndRps
		}
	}
	return peak
}

// ScheduleDicts returns the schedule as a slice of JSON-ready maps.
func (p *Profile) ScheduleDicts(includeDistribution bool) []map[string]any {
	out := make([]map[string]any, len(p.Steps))
	for i, s := range p.Steps {
		row := map[string]any{
			"startRps":    jsonNumber(s.StartRps),
			"endRps":      jsonNumber(s.EndRps),
			"durationSec": jsonNumber(s.DurationSec),
		}
		if includeDistribution {
			row["distribution"] = s.Distribution
		}
		out[i] = row
	}
	return out
}

// Context holds the parsed test plan context for profile evaluation.
type Context struct {
	Profile            *Profile
	SamplerLabels      []string
	TransactionLabels  []string
	Model              string // "tst" | "open"
	ArrivalMarkerLabel *string
	TargetUnit         string
	OriginSource       string
	Notes              []string
}

// ParseTstElement parses and validates a Throughput Shaping Timer element.
func ParseTstElement(element *xmlutil.Elem) (*Profile, error) {
	profileProp := element.Find("collectionProp[@name='load_profile']")
	if profileProp == nil {
		return nil, perr("Throughput Shaping Timer thiếu collectionProp name='load_profile'.")
	}
	rows := profileProp.FindAll("collectionProp")
	if len(rows) == 0 {
		return nil, perr("Throughput Shaping Timer có load_profile rỗng.")
	}
	var steps []Step
	for i, row := range rows {
		index := i + 1
		var cells []string
		for _, cell := range row.FindAll("stringProp") {
			cells = append(cells, cell.TextOf())
		}
		if len(cells) != 3 {
			return nil, perr("Dòng load_profile #%d có %d cột; cần đúng 3 cột "+
				"start RPS, end RPS, duration seconds.", index, len(cells))
		}
		startRps, err1 := strconv.ParseFloat(cells[0], 64)
		endRps, err2 := strconv.ParseFloat(cells[1], 64)
		durSec, err3 := strconv.ParseInt(cells[2], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil {
			return nil, perr("Dòng load_profile #%d có giá trị không phải số hợp lệ: %v.", index, cells)
		}
		if math.IsNaN(startRps) || math.IsInf(startRps, 0) || startRps < 0 ||
			math.IsNaN(endRps) || math.IsInf(endRps, 0) || endRps < 0 {
			return nil, perr("Dòng load_profile #%d không hợp lệ: start_rps/end_rps phải hữu hạn và >= 0.", index)
		}
		if durSec <= 0 {
			return nil, perr("Dòng load_profile #%d không hợp lệ: duration_sec phải là số nguyên > 0.", index)
		}
		steps = append(steps, Step{StartRps: startRps, EndRps: endRps, DurationSec: float64(durSec)})
	}
	positive := false
	for _, s := range steps {
		if s.StartRps > 0 || s.EndRps > 0 {
			positive = true
		}
	}
	if !positive {
		return nil, perr("load_profile không hợp lệ: Throughput Shaping Timer phải có ít nhất một target RPS > 0.")
	}
	name := element.Get("testname")
	if name == "" {
		name = "jp@gc - Throughput Shaping Timer"
	}
	return &Profile{Name: name, Steps: steps}, nil
}

// LogicalOwner returns the logical parent element following JMX element/hashTree pairing.
func LogicalOwner(element *xmlutil.Elem) *xmlutil.Elem {
	container := element.Parent
	if container == nil || container.Local() != "hashTree" {
		return nil
	}
	grand := container.Parent
	if grand == nil {
		return nil
	}
	kids := grand.Children
	idx := -1
	for i, k := range kids {
		if k == container {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil
	}
	for i := idx - 1; i >= 0; i-- {
		if kids[i].Local() != "hashTree" {
			return kids[i]
		}
	}
	return nil
}

// EnabledChainOk reports whether element and all of its logical ancestors are enabled.
func EnabledChainOk(element *xmlutil.Elem) bool {
	if element.Get("enabled") == "false" {
		return false
	}
	current := element
	for i := 0; i < 64; i++ {
		owner := LogicalOwner(current)
		if owner == nil {
			return true
		}
		if owner.Get("enabled") == "false" {
			return false
		}
		current = owner
	}
	return false
}

// ActiveElements returns all elements whose enabled ancestor chain is active.
func ActiveElements(root *xmlutil.Elem) []*xmlutil.Elem {
	var out []*xmlutil.Elem
	for _, e := range root.Iter() {
		if EnabledChainOk(e) {
			out = append(out, e)
		}
	}
	return out
}

func classNames(element *xmlutil.Elem) []string {
	var out []string
	for _, v := range []string{element.Local(), element.Get("class"), element.Get("testclass"), element.Get("guiclass")} {
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

func shortName(name string) string {
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

func isHTTPSampler(element *xmlutil.Elem) bool {
	for _, n := range classNames(element) {
		if shortName(n) == "HTTPSamplerProxy" {
			return true
		}
	}
	return false
}

func looksLikeNonHTTPSampler(element *xmlutil.Elem) bool {
	var shortNames []string
	for _, n := range classNames(element) {
		shortNames = append(shortNames, shortName(n))
	}
	for _, n := range shortNames {
		if n == "HTTPSamplerProxy" {
			return false
		}
	}
	for _, n := range shortNames {
		if n == "TestAction" || strings.Contains(strings.ToLower(n), "sampler") {
			return true
		}
	}
	return false
}

// ProfileContextFromRoot builds an evaluation Context for a TestPlan-scoped TST plan.
func ProfileContextFromRoot(root *xmlutil.Elem) (*Context, error) {
	active := ActiveElements(root)
	var timers []*xmlutil.Elem
	for _, e := range active {
		if IsTstElement(e) {
			timers = append(timers, e)
		}
	}
	if len(timers) == 0 {
		return nil, perr("Test plan không có Throughput Shaping Timer đang bật.")
	}
	if len(timers) != 1 {
		return nil, perr("Test plan có %d Throughput Shaping Timer đang bật; "+
			"cần đúng một timer để đối chiếu profile.", len(timers))
	}
	timer := timers[0]
	owner := LogicalOwner(timer)
	if owner == nil || (owner.Local() != "TestPlan" && owner.Get("testclass") != "TestPlan") {
		return nil, perr("check_throughput_profile hiện chỉ hỗ trợ Throughput Shaping Timer " +
			"ở mức TestPlan (đúng cấu trúc do create_test_plan sinh ra).")
	}
	profile, err := ParseTstElement(timer)
	if err != nil {
		return nil, err
	}
	first := profile.Steps[0]
	if first.StartRps == 0 && first.EndRps == 0 {
		return nil, perr("Profile bắt đầu bằng phase 0 RPS nên JTL không có sample để xác định " +
			"mốc testStarted; không thể căn chỉnh profile một cách đáng tin cậy.")
	}

	labelSet := map[string]bool{}
	for _, e := range active {
		if isHTTPSampler(e) && e.Get("testname") != "" {
			labelSet[e.Get("testname")] = true
		}
	}
	var samplerLabels []string
	for l := range labelSet {
		samplerLabels = append(samplerLabels, l)
	}
	sort.Strings(samplerLabels)
	if len(samplerLabels) == 0 {
		return nil, perr("Test plan không có HTTP sampler đang bật.")
	}

	var nonHTTP []string
	seenNH := map[string]bool{}
	for _, e := range active {
		if looksLikeNonHTTPSampler(e) {
			n := e.Get("testname")
			if n == "" {
				n = e.Local()
			}
			seenNH[n] = true
		}
	}
	for n := range seenNH {
		nonHTTP = append(nonHTTP, n)
	}
	sort.Strings(nonHTTP)
	if len(nonHTTP) > 0 {
		return nil, perr("Throughput Shaping Timer ở mức TestPlan điều tiết cả non-HTTP sampler; "+
			"check_throughput_profile chỉ có thể đối chiếu chính xác plan HTTP-only. "+
			"Non-HTTP sampler đang bật: %v.", nonHTTP)
	}

	var transactions []*xmlutil.Elem
	for _, e := range active {
		if e.Get("testclass") == "TransactionController" {
			transactions = append(transactions, e)
		}
	}
	for _, tx := range transactions {
		pp := tx.Find("boolProp[@name='TransactionController.parent']")
		if pp != nil && strings.EqualFold(pp.TextOf(), "true") {
			return nil, perr("TransactionController.parent=true có thể ẩn leaf sample trong JTL; " +
				"không thể kiểm chứng sample-start RPS chính xác.")
		}
	}
	txSet := map[string]bool{}
	for _, tx := range transactions {
		if n := tx.Get("testname"); n != "" {
			txSet[n] = true
		}
	}
	var transactionLabels []string
	for l := range txSet {
		transactionLabels = append(transactionLabels, l)
	}
	sort.Strings(transactionLabels)
	var collisions []string
	for _, l := range samplerLabels {
		if txSet[l] {
			collisions = append(collisions, l)
		}
	}
	if len(collisions) > 0 {
		return nil, perr("Tên HTTP sampler trùng tên Transaction Controller nên JTL không phân "+
			"biệt được sample thật và sample tổng hợp: %v.", collisions)
	}

	return &Context{
		Profile:           profile,
		SamplerLabels:     samplerLabels,
		TransactionLabels: transactionLabels,
		Model:             "tst",
		TargetUnit:        "sample starts per second",
		OriginSource:      "first matched HTTP sampler start",
	}, nil
}

func isOpenModelGroup(element *xmlutil.Elem) bool {
	return element.Local() == "OpenModelThreadGroup" || element.Get("testclass") == "OpenModelThreadGroup"
}

func groupHashTree(group *xmlutil.Elem) *xmlutil.Elem {
	parent := group.Parent
	if parent == nil {
		return nil
	}
	kids := parent.Children
	idx := -1
	for i, k := range kids {
		if k == group {
			idx = i
			break
		}
	}
	if idx >= 0 && idx+1 < len(kids) && kids[idx+1].Local() == "hashTree" {
		return kids[idx+1]
	}
	return nil
}

func openGroupOwner(element, group *xmlutil.Elem) bool {
	current := element
	for current != group {
		owner := LogicalOwner(current)
		if owner == nil {
			return false
		}
		current = owner
	}
	return true
}

func validateOpenMarkerChain(marker, group *xmlutil.Elem) error {
	current := marker
	for current != group {
		owner := LogicalOwner(current)
		if owner == nil {
			return perr("Arrival marker không nằm trong Open Model Thread Group đã chọn.")
		}
		if owner != group {
			var names []string
			for _, n := range classNames(owner) {
				names = append(names, shortName(n))
			}
			isTx := false
			for _, n := range names {
				if n == "TransactionController" {
					isTx = true
				}
			}
			if !isTx {
				return perr("Arrival marker phải là sampler đầu tiên trực tiếp hoặc nằm " +
					"trong Transaction Controller; không đặt trong controller động.")
			}
			pp := owner.Find("boolProp[@name='TransactionController.parent']")
			if pp != nil && strings.EqualFold(pp.TextOf(), "true") {
				return perr("TransactionController.parent=true có thể ẩn arrival marker trong JTL.")
			}
		}
		current = owner
	}
	return nil
}

// OpenModelContextFromRoot builds an evaluation Context for an Open Model Thread Group plan.
func OpenModelContextFromRoot(root *xmlutil.Elem, arrivalMarkerLabel *string) (*Context, error) {
	active := ActiveElements(root)
	var groups []*xmlutil.Elem
	for _, e := range active {
		if isOpenModelGroup(e) {
			groups = append(groups, e)
		}
	}
	if len(groups) == 0 {
		return nil, perr("Test plan không có Open Model Thread Group đang bật.")
	}
	if len(groups) != 1 {
		return nil, perr("Test plan có %d Open Model Thread Group đang bật; "+
			"cần đúng một group để đối chiếu arrival profile.", len(groups))
	}
	if arrivalMarkerLabel == nil || *arrivalMarkerLabel == "" {
		return nil, perr("Open Model cần arrival_marker_label chính xác " +
			"(phân biệt hoa thường và whitespace).")
	}
	group := groups[0]
	var schedule string
	if sp := group.Find("stringProp[@name='OpenModelThreadGroup.schedule']"); sp != nil {
		schedule = sp.Text
	}
	if strings.TrimSpace(schedule) == "" {
		return nil, perr("Open Model Thread Group thiếu schedule.")
	}
	rows, err := loadmodel.ValidateSchedule(schedule)
	if err != nil {
		return nil, perr("Open Model schedule không hợp lệ: %s", err.Error())
	}
	var steps []Step
	for _, r := range rows {
		steps = append(steps, Step{
			StartRps: r.StartRps, EndRps: r.EndRps,
			DurationSec: r.DurationSec, Distribution: r.Distribution,
		})
	}
	if len(steps) == 0 {
		return nil, perr("Open Model schedule không có phase.")
	}
	if steps[0].StartRps == 0 && steps[0].EndRps == 0 {
		return nil, perr("Profile bắt đầu bằng phase 0 RPS nên JTL không có sample để xác định " +
			"mốc testStarted; không thể căn chỉnh profile một cách đáng tin cậy.")
	}

	groupTree := groupHashTree(group)
	if groupTree == nil {
		return nil, perr("Open Model Thread Group thiếu hashTree sampler.")
	}
	var groupHTTP []*xmlutil.Elem
	for _, e := range groupTree.Iter() {
		if EnabledChainOk(e) && isHTTPSampler(e) {
			groupHTTP = append(groupHTTP, e)
		}
	}
	if len(groupHTTP) == 0 {
		return nil, perr("Open Model group không có HTTP sampler đang bật.")
	}
	var matching []*xmlutil.Elem
	for _, e := range active {
		if isHTTPSampler(e) && e.Get("testname") == *arrivalMarkerLabel {
			matching = append(matching, e)
		}
	}
	if len(matching) != 1 {
		return nil, perr("arrival_marker_label=%q phải khớp đúng một HTTP sampler đang bật; khớp %d.",
			*arrivalMarkerLabel, len(matching))
	}
	marker := matching[0]
	if !openGroupOwner(marker, group) {
		return nil, perr("arrival_marker_label phải thuộc Open Model Thread Group đang kiểm tra.")
	}
	if groupHTTP[0] != marker {
		return nil, perr("Arrival marker phải là HTTP sampler đầu tiên trong mỗi Open Model iteration.")
	}
	if err := validateOpenMarkerChain(marker, group); err != nil {
		return nil, err
	}

	loop := group.Find("elementProp[@name='ThreadGroup.main_controller']")
	var loopProp *xmlutil.Elem
	if loop != nil {
		loopProp = loop.Find("intProp[@name='LoopController.loops']")
	}
	if loopProp == nil || loopProp.TextOf() != "1" {
		return nil, perr("Open Model arrival marker cần LoopController.loops=1 để mỗi arrival " +
			"chỉ sinh đúng một marker sample.")
	}
	for _, e := range active {
		if looksLikeNonHTTPSampler(e) {
			return nil, perr("Open Model arrival check chỉ hỗ trợ plan HTTP-only.")
		}
	}

	var transactionLabels []string
	txSet := map[string]bool{}
	for _, e := range groupTree.Iter() {
		if EnabledChainOk(e) && e.Get("testclass") == "TransactionController" {
			if n := e.Get("testname"); n != "" {
				txSet[n] = true
			}
		}
	}
	for n := range txSet {
		transactionLabels = append(transactionLabels, n)
	}
	sort.Strings(transactionLabels)
	if txSet[*arrivalMarkerLabel] {
		return nil, perr("Tên arrival marker trùng tên Transaction Controller nên JTL không " +
			"phân biệt được marker thật và sample tổng hợp.")
	}

	groupName := group.Get("testname")
	if groupName == "" {
		groupName = "Open Model Thread Group"
	}
	return &Context{
		Profile:            &Profile{Name: groupName, Steps: steps},
		SamplerLabels:      []string{*arrivalMarkerLabel},
		TransactionLabels:  transactionLabels,
		Model:              "open",
		ArrivalMarkerLabel: arrivalMarkerLabel,
		TargetUnit:         "iteration arrivals per second",
		OriginSource:       "first matched arrival marker sample start",
		Notes: []string{
			"Chỉ sample có arrival_marker_label được tính; các HTTP bước sau không phải iteration arrivals.",
			"Failed marker samples vẫn được tính vì arrival đã xảy ra.",
		},
	}, nil
}

// integral computes the exact integral of the linear RPS curve over [startSec, endSec).
func integral(profile *Profile, startSec, endSec float64) (float64, error) {
	total := 0.0
	phaseStart := 0.0
	for _, step := range profile.Steps {
		phaseEnd := phaseStart + step.DurationSec
		overlapStart := math.Max(startSec, phaseStart)
		overlapEnd := math.Min(endSec, phaseEnd)
		if overlapEnd > overlapStart {
			localA := overlapStart - phaseStart
			localB := overlapEnd - phaseStart
			slope := (step.EndRps - step.StartRps) / step.DurationSec
			total += step.StartRps*(localB-localA) +
				0.5*slope*(localB*localB-localA*localA)
		}
		if phaseEnd >= endSec {
			break
		}
		phaseStart = phaseEnd
	}
	if math.IsInf(total, 0) || math.IsNaN(total) {
		return 0, perr("Profile tạo requested count không hữu hạn; giảm RPS hoặc duration.")
	}
	return total, nil
}

func validateOptions(bucketSec int64, tolerancePct float64) error {
	if bucketSec < 1 || bucketSec > 3600 {
		return perr("bucket_sec phải trong khoảng 1..3600.")
	}
	if math.IsNaN(tolerancePct) || math.IsInf(tolerancePct, 0) {
		return perr("tolerance_pct phải là số hữu hạn.")
	}
	if tolerancePct < 0 || tolerancePct > 100 {
		return perr("tolerance_pct phải trong khoảng 0..100.")
	}
	return nil
}

func round4(v float64) float64 {
	return math.RoundToEven(v*10000) / 10000
}

// pyListStr formats a string slice as a Python-style list literal: ['a', 'b'].
func pyListStr(ss []string) string {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range ss {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteByte('\'')
		b.WriteString(s)
		b.WriteByte('\'')
	}
	b.WriteByte(']')
	return b.String()
}

// EvaluateProfile compares the expected throughput profile against JTL samples.
func EvaluateProfile(ctx *Context, samples []*jtl.Sample, bucketSec int64, tolerancePct float64) (map[string]any, error) {
	if err := validateOptions(bucketSec, tolerancePct); err != nil {
		return nil, err
	}
	labels := map[string]bool{}
	for _, l := range ctx.SamplerLabels {
		labels[l] = true
	}
	var matched []*jtl.Sample
	for _, s := range samples {
		if labels[s.Label] {
			matched = append(matched, s)
		}
	}
	if len(matched) == 0 {
		var sl []string
		for l := range labels {
			sl = append(sl, l)
		}
		sort.Strings(sl)
		return nil, perr("JTL không có sample nào khớp HTTP sampler đang bật trong JMX: %s.", pyListStr(sl))
	}

	originMs := matched[0].TimestampMs
	for _, s := range matched[1:] {
		if s.TimestampMs < originMs {
			originMs = s.TimestampMs
		}
	}
	totalSec := ctx.Profile.TotalDurationSec()

	phaseBoundaries := []float64{0}
	elapsed := 0.0
	for _, step := range ctx.Profile.Steps {
		elapsed += step.DurationSec
		phaseBoundaries = append(phaseBoundaries, elapsed)
	}

	fixedBucketCount := int64(math.Ceil(totalSec / float64(bucketSec)))
	extraPhaseBoundaries := 0
	for _, b := range phaseBoundaries[1 : len(phaseBoundaries)-1] {
		if math.Abs(math.Mod(b, float64(bucketSec))) > 1e-9 {
			extraPhaseBoundaries++
		}
	}
	if fixedBucketCount+int64(extraPhaseBoundaries) > MaxProfileBuckets {
		return nil, perr("Profile tạo %d bucket, vượt giới hạn %d. Tăng bucket_sec.",
			fixedBucketCount+int64(extraPhaseBoundaries), MaxProfileBuckets)
	}

	boundarySet := map[float64]bool{}
	for _, b := range phaseBoundaries {
		boundarySet[b] = true
	}
	for i := int64(0); i <= fixedBucketCount; i++ {
		boundarySet[math.Min(float64(i*bucketSec), totalSec)] = true
	}
	boundarySet[totalSec] = true
	var ordered []float64
	for b := range boundarySet {
		ordered = append(ordered, b)
	}
	sort.Float64s(ordered)
	bucketCount := len(ordered) - 1

	observed := make([]int64, bucketCount)
	observedFailures := make([]int64, bucketCount)
	afterProfile := 0
	for _, s := range matched {
		offsetSec := float64(s.TimestampMs-originMs) / 1000.0
		if offsetSec < 0 {
			continue
		}
		if offsetSec >= totalSec {
			afterProfile++
			continue
		}
		index := sort.SearchFloat64s(ordered, offsetSec)
		// bisectRight returns the index of the first element > offsetSec, so
		// subtracting 1 selects the bucket containing offsetSec.
		index = bisectRight(ordered, offsetSec) - 1
		if index >= 0 && index < bucketCount {
			observed[index]++
			if !s.Success {
				observedFailures[index]++
			}
		}
	}

	var buckets []map[string]any
	failedBuckets := 0
	for index := 0; index < bucketCount; index++ {
		start, end := ordered[index], ordered[index+1]
		duration := end - start
		requested, err := integral(ctx.Profile, start, end)
		if err != nil {
			return nil, err
		}
		achieved := observed[index]
		allowed := math.Max(1.0, requested*tolerancePct/100.0)
		delta := float64(achieved) - requested
		passed := math.Abs(delta) <= allowed+1e-9
		if !passed {
			failedBuckets++
		}
		phaseIndex := bisectRight(phaseBoundaries, start) - 1
		if phaseIndex > len(ctx.Profile.Steps)-1 {
			phaseIndex = len(ctx.Profile.Steps) - 1
		}
		var deviationPct any
		if requested > 0 {
			deviationPct = round4(delta / requested * 100.0)
		}
		buckets = append(buckets, map[string]any{
			"index":              index,
			"phaseIndex":         phaseIndex,
			"startSec":           start,
			"endSec":             end,
			"durationSec":        duration,
			"requestedCount":     round4(requested),
			"achievedCount":      achieved,
			"requestedRps":       round4(requested / duration),
			"achievedRps":        round4(float64(achieved) / duration),
			"countDelta":         round4(delta),
			"deviationPct":       deviationPct,
			"allowedCountError":  round4(allowed),
			"failedSampleStarts": observedFailures[index],
			"passed":             passed,
		})
	}

	var phases []map[string]any
	for index, step := range ctx.Profile.Steps {
		start, end := phaseBoundaries[index], phaseBoundaries[index+1]
		var achieved int64
		for _, row := range buckets {
			if row["phaseIndex"].(int) == index {
				achieved += row["achievedCount"].(int64)
			}
		}
		requested, err := integral(ctx.Profile, start, end)
		if err != nil {
			return nil, err
		}
		allowed := math.Max(1.0, requested*tolerancePct/100.0)
		var deviationPct any
		if requested > 0 {
			deviationPct = round4((float64(achieved) - requested) / requested * 100.0)
		}
		phases = append(phases, map[string]any{
			"index":          index,
			"startSec":       start,
			"endSec":         end,
			"startRps":       jsonNumber(step.StartRps),
			"endRps":         jsonNumber(step.EndRps),
			"requestedCount": round4(requested),
			"achievedCount":  achieved,
			"deviationPct":   deviationPct,
			"passed":         math.Abs(float64(achieved)-requested) <= allowed+1e-9,
		})
	}

	requestedTotal, err := integral(ctx.Profile, 0, totalSec)
	if err != nil {
		return nil, err
	}
	var achievedTotal int64
	for _, v := range observed {
		achievedTotal += v
	}
	overallAllowed := math.Max(1.0, requestedTotal*tolerancePct/100.0)
	overallPassed := math.Abs(float64(achievedTotal)-requestedTotal) <= overallAllowed+1e-9
	failedPhaseCount := 0
	for _, p := range phases {
		if !p["passed"].(bool) {
			failedPhaseCount++
		}
	}
	profilePassed := failedBuckets == 0 && failedPhaseCount == 0 && overallPassed && afterProfile == 0

	var unmatchedPlanLabels []string
	for l := range labels {
		found := false
		for _, s := range matched {
			if s.Label == l {
				found = true
				break
			}
		}
		if !found {
			unmatchedPlanLabels = append(unmatchedPlanLabels, l)
		}
	}
	sort.Strings(unmatchedPlanLabels)

	commonNotes := []string{
		"Mốc 0 lấy từ sample khớp đầu tiên vì JTL không lưu chính xác lúc " +
			"JMeter testStarted; under-delivery trước sample đầu tiên không đo được.",
		"Phép tính giả định JTL dùng sampleresult.timestamp.start=true; timestamp " +
			"kết thúc sample sẽ làm sai vị trí bucket.",
		"Synthetic Transaction Controller samples bị loại bằng danh sách label " +
			"trong JMX.",
	}
	var modelNotes []string
	if ctx.Model == "open" {
		modelNotes = []string{
			"Requested count là tích phân arrival-rate schedule lý tưởng; random " +
				"arrivals có thể dao động nhẹ trong bucket ngắn.",
		}
	} else {
		modelNotes = []string{
			"Failed HTTP samples vẫn được tính là sample starts vì chúng đã tiêu " +
				"thụ một lượt throughput.",
			"Requested count là tích phân đường profile lý tưởng; plugin jpgc-tst " +
				"cập nhật tốc độ theo tick giây nên có thể lệch nhẹ quanh điểm chuyển phase.",
		}
	}
	notes := append(append(append([]string{}, ctx.Notes...), commonNotes...), modelNotes...)

	var matchedLabels []string
	for l := range labels {
		matchedLabels = append(matchedLabels, l)
	}
	sort.Strings(matchedLabels)

	var deviationPct any
	if requestedTotal > 0 {
		deviationPct = round4((float64(achievedTotal) - requestedTotal) / requestedTotal * 100.0)
	}
	var failedSampleStarts int64
	for _, v := range observedFailures {
		failedSampleStarts += v
	}

	return map[string]any{
		"ok":                  true,
		"passed":              profilePassed,
		"targetUnit":          ctx.TargetUnit,
		"profileName":         ctx.Profile.Name,
		"schedule":            ctx.Profile.ScheduleDicts(ctx.Model == "open"),
		"totalDurationSec":    totalSec,
		"peakRps":             jsonNumber(ctx.Profile.PeakRps()),
		"bucketSec":           bucketSec,
		"tolerancePct":        tolerancePct,
		"bucketCount":         bucketCount,
		"failedBucketCount":   failedBuckets,
		"failedPhaseCount":    failedPhaseCount,
		"overallPassed":       overallPassed,
		"postProfilePassed":   afterProfile == 0,
		"originTimestampMs":   originMs,
		"originSource":        ctx.OriginSource,
		"matchedLabels":       matchedLabels,
		"arrivalMarkerLabel":  ctx.ArrivalMarkerLabel,
		"unmatchedPlanLabels": unmatchedPlanLabels,
		"requestedCount":      round4(requestedTotal),
		"achievedCount":       achievedTotal,
		"deviationPct":        deviationPct,
		"failedSampleStarts":  failedSampleStarts,
		"samplesAfterProfile": afterProfile,
		"ignoredJtlSamples":   len(samples) - len(matched),
		"phases":              phases,
		"buckets":             buckets,
		"notes":               notes,
	}, nil
}

// bisectRight returns the insertion index after any elements equal to x.
func bisectRight(sorted []float64, x float64) int {
	lo, hi := 0, len(sorted)
	for lo < hi {
		mid := (lo + hi) / 2
		if x < sorted[mid] {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// ProfileKind classifies the workload profile declared by a JMX file:
//
//	"open"  — exactly one Open Model Thread Group, no TST, and no other thread group.
//	"tst"   — one TestPlan-scoped Throughput Shaping Timer and no Open Model group.
//	"mixed" — Open Model combined with TST or other groups, non-plan-level TST, or
//	          multiple TSTs; per-profile attainment is unsupported.
//	"none"  — no measurable rate profile (standard closed scheduler or concurrency hold).
func ProfileKind(jmxPath string) (string, error) {
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		return "", err
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		return "", err
	}
	active := ActiveElements(root)
	openGroups, tstCount, threadGroups := 0, 0, 0
	var tstElem *xmlutil.Elem
	for _, e := range active {
		if isOpenModelGroup(e) {
			openGroups++
		}
		if IsTstElement(e) {
			tstCount++
			tstElem = e
		}
		if isThreadGroupElement(e) {
			threadGroups++
		}
	}
	if openGroups > 0 {
		if tstCount == 0 && threadGroups == 1 {
			return "open", nil
		}
		return "mixed", nil
	}
	// Classify as "tst" only for a single TestPlan-level TST; multiple or
	// scenario-scoped timers are rejected by the evaluator (NOT_EVALUATED).
	if tstCount == 1 && tstElem != nil {
		owner := LogicalOwner(tstElem)
		if owner != nil && (owner.Local() == "TestPlan" ||
			owner.Get("testclass") == "TestPlan") {
			return "tst", nil
		}
		return "mixed", nil
	}
	if tstCount > 1 {
		return "mixed", nil
	}
	return "none", nil
}

var threadGroupClassNames = map[string]bool{
	"ThreadGroup":            true,
	"OpenModelThreadGroup":   true,
	"ConcurrencyThreadGroup": true,
}

func isThreadGroupElement(e *xmlutil.Elem) bool {
	for _, n := range classNames(e) {
		if threadGroupClassNames[shortName(n)] {
			return true
		}
	}
	return false
}

// OpenArrivalMarker returns the testname of the first enabled HTTP sampler
// in document order within the Open Model group (used as the arrival marker).
// Returns an error unless there is exactly one active Open Model group with
// at least one enabled HTTP sampler.
func OpenArrivalMarker(jmxPath string) (*string, error) {
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		return nil, err
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		return nil, err
	}
	active := ActiveElements(root)
	var groups []*xmlutil.Elem
	for _, e := range active {
		if isOpenModelGroup(e) {
			groups = append(groups, e)
		}
	}
	if len(groups) != 1 {
		return nil, perr("OpenArrivalMarker cần đúng một Open Model Thread "+
			"Group đang bật; khớp %d.", len(groups))
	}
	groupTree := groupHashTree(groups[0])
	if groupTree == nil {
		return nil, perr("Open Model Thread Group thiếu hashTree sampler.")
	}
	for _, e := range groupTree.Iter() {
		if EnabledChainOk(e) && isHTTPSampler(e) {
			name := e.Get("testname")
			if name == "" {
				return nil, perr("Arrival marker sampler thiếu testname.")
			}
			return &name, nil
		}
	}
	return nil, perr("Open Model group không có HTTP sampler đang bật.")
}

// CheckFiles is the entry point for check_throughput_profile.
func CheckFiles(jmxPath, jtlPath string, bucketSec int64, tolerancePct float64, arrivalMarkerLabel *string) (map[string]any, error) {
	data, err := os.ReadFile(jmxPath)
	if err != nil {
		return nil, err
	}
	root, err := xmlutil.Parse(data)
	if err != nil {
		return nil, err
	}
	active := ActiveElements(root)
	var activeTst, activeOpen []*xmlutil.Elem
	for _, e := range active {
		if IsTstElement(e) {
			activeTst = append(activeTst, e)
		}
		if isOpenModelGroup(e) {
			activeOpen = append(activeOpen, e)
		}
	}
	var ctx *Context
	if len(activeOpen) > 0 {
		if len(activeTst) > 0 {
			return nil, perr("JMX đồng thời có Open Model và Throughput Shaping Timer; " +
				"không thể chọn đơn vị arrival/profile duy nhất.")
		}
		ctx, err = OpenModelContextFromRoot(root, arrivalMarkerLabel)
	} else {
		if arrivalMarkerLabel != nil {
			return nil, perr("arrival_marker_label chỉ dùng cho Open Model Thread Group.")
		}
		ctx, err = ProfileContextFromRoot(root)
	}
	if err != nil {
		return nil, err
	}
	samples, err := jtl.LoadSamples(jtlPath, jtl.MaxBytesDefault, true)
	if err != nil {
		return nil, err
	}
	return EvaluateProfile(ctx, samples, bucketSec, tolerancePct)
}
