// Package jtl parses JTL (JMeter result) files in CSV and XML formats.
//
// Column names come from JMeter 5.6.3 bin/jmeter.properties (jmeter.save.saveservice.*).
// sampleresult.timestamp.start=true means timeStamp is the sampler START time,
// which determines how duration is computed in package stats.
package jtl

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
)

// MaxBytesDefault bounds JTL reads to avoid loading multi-GB files into memory.
const MaxBytesDefault = 256 * 1024 * 1024

// Sample represents a normalized JTL sample record.
type Sample struct {
	TimestampMs    int64 // timeStamp: sampler start time
	ElapsedMs      int64 // elapsed: response time
	Label          string
	ResponseCode   string
	Success        bool
	LatencyMs      *int64
	ConnectMs      *int64
	AllThreads     *int64
	GrpThreads     *int64
	BytesReceived  *int64
	SentBytes      *int64
	FailureMessage string
	ThreadName     string
}

// EndMs returns the sample end timestamp in milliseconds.
func (s *Sample) EndMs() int64 { return s.TimestampMs + s.ElapsedMs }

// ParseError mirrors Python's JtlParseError.
type ParseError struct{ Msg string }

func (e *ParseError) Error() string { return e.Msg }

func perr(format string, args ...any) *ParseError {
	return &ParseError{Msg: fmt.Sprintf(format, args...)}
}

// DetectFormat returns "xml" or "csv" based on the first non-whitespace byte.
func DetectFormat(path string) string {
	fh, err := os.Open(path)
	if err != nil {
		return "csv"
	}
	defer fh.Close()
	head := make([]byte, 4096)
	n, _ := fh.Read(head)
	head = head[:n]
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	stripped := bytes.TrimSpace(head)
	if len(stripped) > 0 && stripped[0] == '<' {
		return "xml"
	}
	return "csv"
}

func toInt(value string) *int64 {
	if value == "" {
		return nil
	}
	number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || math.IsInf(number, 0) || math.IsNaN(number) {
		return nil
	}
	v := int64(number)
	return &v
}

func requiredInt(value *string, field, location string) (int64, error) {
	var raw string
	if value != nil {
		raw = *value
	}
	parsed := toInt(raw)
	number, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if parsed == nil || err != nil || math.IsNaN(number) || number != float64(*parsed) {
		return 0, perr("JTL có %s không phải số nguyên hữu hạn tại %s: %q.", field, location, raw)
	}
	return *parsed, nil
}

func requiredBool(value *string, field, location string) (bool, error) {
	var raw string
	if value != nil {
		raw = *value
	}
	normalized := strings.ToLower(strings.TrimSpace(raw))
	if normalized != "true" && normalized != "false" {
		return false, perr("JTL có %s không phải true/false tại %s: %q.", field, location, raw)
	}
	return normalized == "true", nil
}

func toBool(value string) bool {
	return strings.ToLower(strings.TrimSpace(value)) == "true"
}

// ParseCSV streams a CSV JTL file, invoking yield for each sample.
//
// Requires print_field_names=true for the header row. With strict=true, any row
// with invalid timestamp, elapsed, or success fails the entire parse.
func ParseCSV(path string, strict bool, yield func(*Sample) error) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()

	br := bufio.NewReader(fh)
	// utf-8-sig: strip BOM if present
	first, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	first = strings.TrimPrefix(first, "\xef\xbb\xbf")
	if strings.TrimSpace(first) == "" {
		return nil
	}
	delimiter := ','
	if strings.Contains(first, "\t") && !strings.Contains(first, ",") {
		delimiter = '\t'
	}
	lowered := strings.ToLower(first)
	if !strings.Contains(lowered, "timestamp") || !strings.Contains(lowered, "elapsed") {
		return perr("JTL CSV không có dòng header (timeStamp,elapsed,...). " +
			"Chạy lại JMeter với jmeter.save.saveservice.print_field_names=true, " +
			"hoặc dùng JTL dạng XML.")
	}
	if _, err := fh.Seek(0, io.SeekStart); err != nil {
		return err
	}
	br = bufio.NewReader(fh)
	// skip BOM again after seeking
	if b, err := br.Peek(3); err == nil && bytes.Equal(b, []byte("\xef\xbb\xbf")) {
		br.Discard(3)
	}

	reader := csv.NewReader(br)
	reader.Comma = delimiter
	reader.LazyQuotes = true
	reader.FieldsPerRecord = -1
	header, err := reader.Read()
	if err != nil {
		return perr("JTL CSV không đọc được header: %v", err)
	}
	cols := make(map[string]int, len(header))
	for i, h := range header {
		cols[strings.TrimSpace(h)] = i
	}
	get := func(row []string, name string) string {
		i, ok := cols[name]
		if !ok || i >= len(row) {
			return ""
		}
		return row[i]
	}
	getPtr := func(row []string, name string) *string {
		i, ok := cols[name]
		if !ok {
			return nil
		}
		if i >= len(row) {
			v := ""
			return &v
		}
		return &row[i]
	}

	for {
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return perr("JTL CSV lỗi đọc dòng: %v", err)
		}
		lineNum := 0
		if len(row) > 0 {
			lineNum, _ = reader.FieldPos(0)
		}
		location := fmt.Sprintf("dòng CSV %d", lineNum)
		var ts, el int64
		var success bool
		if strict {
			if ts, err = requiredInt(getPtr(row, "timeStamp"), "timeStamp", location); err != nil {
				return err
			}
			if el, err = requiredInt(getPtr(row, "elapsed"), "elapsed", location); err != nil {
				return err
			}
			if success, err = requiredBool(getPtr(row, "success"), "success", location); err != nil {
				return err
			}
		} else {
			tsv := toInt(get(row, "timeStamp"))
			elv := toInt(get(row, "elapsed"))
			if tsv == nil || elv == nil {
				continue
			}
			ts, el = *tsv, *elv
			success = toBool(get(row, "success"))
		}
		s := &Sample{
			TimestampMs:    ts,
			ElapsedMs:      el,
			Label:          get(row, "label"),
			ResponseCode:   strings.TrimSpace(get(row, "responseCode")),
			Success:        success,
			LatencyMs:      toInt(get(row, "Latency")),
			ConnectMs:      toInt(get(row, "Connect")),
			AllThreads:     toInt(get(row, "allThreads")),
			GrpThreads:     toInt(get(row, "grpThreads")),
			BytesReceived:  toInt(get(row, "bytes")),
			SentBytes:      toInt(get(row, "sentBytes")),
			FailureMessage: strings.TrimSpace(get(row, "failureMessage")),
			ThreadName:     strings.TrimSpace(get(row, "threadName")),
		}
		if err := yield(s); err != nil {
			return err
		}
	}
	return nil
}

// xmlFailureMessage collects failure messages from direct <assertionResult> children.
func xmlFailureMessage(children []*xmlStart) string {
	var parts []string
	for _, ar := range children {
		if ar.name != "assertionResult" {
			continue
		}
		var failed, errored bool
		var name, msg string
		for _, c := range ar.children {
			switch c.name {
			case "failure":
				failed = strings.ToLower(strings.TrimSpace(c.text)) == "true"
			case "error":
				errored = strings.ToLower(strings.TrimSpace(c.text)) == "true"
			case "name":
				name = strings.TrimSpace(c.text)
			case "failureMessage":
				msg = strings.TrimSpace(c.text)
			}
		}
		if !failed && !errored {
			continue
		}
		prefix := ""
		if errored {
			prefix = "[error] "
		}
		switch {
		case name != "" && msg != "":
			parts = append(parts, prefix+name+": "+msg)
		case msg != "":
			parts = append(parts, prefix+msg)
		case name != "":
			parts = append(parts, prefix+name+": (không có failureMessage)")
		}
	}
	return strings.Join(parts, " | ")
}

// xmlStart is a minimal element captured during streaming XML parsing.
type xmlStart struct {
	name     string
	attrs    map[string]string
	text     string
	children []*xmlStart
}

// ParseXML reads an XML JTL file via a streaming decoder without loading the full tree.
//
// JMeter writes <httpSample> for HTTP and <sample> for other samplers. Nested
// sub-samples are skipped at the top level to avoid double counting.
func ParseXML(path string, strict bool, yield func(*Sample) error) error {
	fh, err := os.Open(path)
	if err != nil {
		return err
	}
	defer fh.Close()

	dec := xml.NewDecoder(fh)
	depth := 0
	sampleIndex := 0
	// stack is scoped to a single sample to collect direct assertionResult children.
	var stack []*xmlStart
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return perr("JTL XML lỗi cú pháp: %v", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			tag := t.Name.Local
			isSample := tag == "httpSample" || tag == "sample"
			if isSample {
				depth++
			}
			if depth > 0 {
				// Inside a sample: collect child elements to read assertionResult.
				node := &xmlStart{name: tag}
				if len(stack) > 0 {
					parent := stack[len(stack)-1]
					parent.children = append(parent.children, node)
				}
				if isSample && depth == 1 {
					node.attrs = make(map[string]string, len(t.Attr))
					for _, a := range t.Attr {
						node.attrs[a.Name.Local] = a.Value
					}
				}
				stack = append(stack, node)
			}
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text += string([]byte(t))
			}
		case xml.EndElement:
			tag := t.Name.Local
			isSample := tag == "httpSample" || tag == "sample"
			if isSample && depth == 1 {
				sampleIndex++
				location := fmt.Sprintf("sample XML #%d", sampleIndex)
				node := stack[0]
				attrs := node.attrs
				getA := func(k string) string { return attrs[k] }
				getP := func(k string) *string {
					if v, ok := attrs[k]; ok {
						return &v
					}
					return nil
				}
				var ts, el int64
				var success bool
				var perr2 error
				if strict {
					if ts, perr2 = requiredInt(getP("ts"), "ts", location); perr2 != nil {
						return perr2
					}
					if el, perr2 = requiredInt(getP("t"), "t", location); perr2 != nil {
						return perr2
					}
					if success, perr2 = requiredBool(getP("s"), "s", location); perr2 != nil {
						return perr2
					}
				} else {
					tsv := toInt(getA("ts"))
					elv := toInt(getA("t"))
					if tsv != nil && elv != nil {
						ts, el = *tsv, *elv
					}
					success = toBool(getA("s"))
				}
				tsv := toInt(getA("ts"))
				elv := toInt(getA("t"))
				emit := strict || (tsv != nil && elv != nil)
				if emit {
					s := &Sample{
						TimestampMs:    ts,
						ElapsedMs:      el,
						Label:          getA("lb"),
						ResponseCode:   getA("rc"),
						Success:        success,
						LatencyMs:      toInt(getA("lt")),
						ConnectMs:      toInt(getA("ct")),
						AllThreads:     toInt(getA("na")),
						GrpThreads:     toInt(getA("ng")),
						BytesReceived:  toInt(getA("by")),
						SentBytes:      toInt(getA("sby")),
						FailureMessage: xmlFailureMessage(node.children),
						ThreadName:     getA("tn"),
					}
					if err := yield(s); err != nil {
						return err
					}
				}
				stack = stack[:0]
			} else if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			if isSample {
				depth--
			}
		}
	}
	return nil
}

// LoadSamples loads all samples from a JTL file.
//
// strict=true is intended for throughput verification: any top-level sample with
// invalid timestamp, elapsed, or success fails instead of being skipped.
func LoadSamples(path string, maxBytes int64, strict bool) ([]*Sample, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("Không tìm thấy file JTL: %s", path)
	}
	if st.IsDir() {
		return nil, fmt.Errorf("Không tìm thấy file JTL: %s", path)
	}
	size := st.Size()
	if size == 0 {
		return nil, perr("File JTL rỗng: %s", path)
	}
	if size > maxBytes {
		return nil, perr("File JTL %.1f MB vượt hạn mức %d MB. Tăng max_bytes nếu bạn chắc chắn có đủ RAM.",
			float64(size)/1048576, maxBytes/1048576)
	}

	fmtKind := DetectFormat(path)
	var samples []*Sample
	collect := func(s *Sample) error {
		samples = append(samples, s)
		return nil
	}
	if fmtKind == "xml" {
		err = ParseXML(path, strict, collect)
	} else {
		err = ParseCSV(path, strict, collect)
	}
	if err != nil {
		return nil, err
	}
	if len(samples) == 0 {
		return nil, perr("Không đọc được sample nào từ %s (định dạng nhận diện: %s). "+
			"Kiểm tra xem test có chạy tới sampler nào chưa.", path, fmtKind)
	}
	return samples, nil
}
