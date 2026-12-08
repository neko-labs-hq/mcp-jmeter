package jtl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const csvHeader = "timeStamp,elapsed,label,responseCode,responseMessage,threadName,dataType,success,failureMessage,bytes,sentBytes,grpThreads,allThreads,URL,Latency,IdleTime,Connect\n"

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParseCSVBasic(t *testing.T) {
	content := csvHeader +
		"1700000000000,120,GET /api,200,OK,tg 1-1,text,true,,512,128,10,10,http://x/api,100,0,15\n" +
		"1700000000100,80,GET /api,500,ERR,tg 1-2,text,false,assert fail,256,128,10,10,http://x/api,60,0,10\n"
	p := writeTemp(t, "a.jtl", content)
	samples, err := LoadSamples(p, MaxBytesDefault, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(samples) != 2 {
		t.Fatalf("kỳ vọng 2 sample, nhận %d", len(samples))
	}
	s0 := samples[0]
	if s0.TimestampMs != 1700000000000 || s0.ElapsedMs != 120 || !s0.Success {
		t.Fatalf("sample 0 sai: %+v", s0)
	}
	if *s0.LatencyMs != 100 || *s0.ConnectMs != 15 || *s0.AllThreads != 10 {
		t.Fatalf("trường optional sample 0 sai: %+v", s0)
	}
	s1 := samples[1]
	if s1.Success || s1.FailureMessage != "assert fail" || s1.ResponseCode != "500" {
		t.Fatalf("sample 1 sai: %+v", s1)
	}
}

func TestParseCSVBOM(t *testing.T) {
	p := writeTemp(t, "bom.jtl", "\xef\xbb\xbf"+csvHeader+
		"1700000000000,50,L,200,OK,t,text,true,,1,1,1,1,u,40,0,5\n")
	samples, err := LoadSamples(p, MaxBytesDefault, false)
	if err != nil || len(samples) != 1 {
		t.Fatalf("BOM CSV phải đọc được: %v n=%d", err, len(samples))
	}
}

func TestParseCSVTab(t *testing.T) {
	header := strings.ReplaceAll(csvHeader[:len(csvHeader)-1], ",", "\t") + "\n"
	p := writeTemp(t, "tab.jtl", header+
		"1700000000000\t50\tL\t200\tOK\tt\ttext\ttrue\t\t1\t1\t1\t1\tu\t40\t0\t5\n")
	samples, err := LoadSamples(p, MaxBytesDefault, false)
	if err != nil || len(samples) != 1 || samples[0].ElapsedMs != 50 {
		t.Fatalf("tab-delimited phải đọc được: %v %+v", err, samples)
	}
}

func TestParseCSVNoHeader(t *testing.T) {
	p := writeTemp(t, "noheader.jtl", "1700000000000,50,L,200\n")
	if _, err := LoadSamples(p, MaxBytesDefault, false); err == nil {
		t.Fatal("thiếu header phải báo lỗi")
	}
}

func TestParseCSVStrict(t *testing.T) {
	p := writeTemp(t, "strict.jtl", csvHeader+
		"1700000000000,50,L,200,OK,t,text,true,,1,1,1,1,u,40,0,5\n"+
		"BAD,50,L,200,OK,t,text,true,,1,1,1,1,u,40,0,5\n")
	if _, err := LoadSamples(p, MaxBytesDefault, false); err != nil {
		t.Fatalf("non-strict phải bỏ dòng xấu: %v", err)
	}
	if _, err := LoadSamples(p, MaxBytesDefault, true); err == nil {
		t.Fatal("strict phải báo lỗi trên dòng xấu")
	}
}

func TestParseXML(t *testing.T) {
	content := `<?xml version="1.0" encoding="UTF-8"?>
<testResults version="1.2">
<httpSample t="120" lt="100" ts="1700000000000" s="true" lb="GET /api" rc="200" rm="OK" tn="tg 1-1" dt="text" by="512" sby="128" ng="10" na="10" ct="15">
</httpSample>
<httpSample t="80" lt="60" ts="1700000000100" s="false" lb="GET /api" rc="200" rm="OK" tn="tg 1-2" dt="text" by="256" sby="128" ng="10" na="10" ct="10">
  <assertionResult>
    <name>A_body</name>
    <failure>true</failure>
    <error>false</error>
    <failureMessage>expected /ok/</failureMessage>
  </assertionResult>
</httpSample>
</testResults>`
	p := writeTemp(t, "x.jtl", content)
	if DetectFormat(p) != "xml" {
		t.Fatal("phải nhận diện xml")
	}
	samples, err := LoadSamples(p, MaxBytesDefault, false)
	if err != nil || len(samples) != 2 {
		t.Fatalf("XML parse: %v n=%d", err, len(samples))
	}
	if samples[1].FailureMessage != "A_body: expected /ok/" {
		t.Fatalf("failureMessage sai: %q", samples[1].FailureMessage)
	}
}

func TestParseXMLSubSampleNotCounted(t *testing.T) {
	content := `<testResults>
<httpSample t="10" ts="1" s="true" lb="outer" rc="200">
  <httpSample t="5" ts="1" s="true" lb="inner" rc="200"/>
</httpSample>
</testResults>`
	p := writeTemp(t, "sub.jtl", content)
	samples, err := LoadSamples(p, MaxBytesDefault, false)
	if err != nil || len(samples) != 1 {
		t.Fatalf("sub-sample không được đếm hai lần: %v n=%d", err, len(samples))
	}
	if samples[0].Label != "outer" {
		t.Fatalf("label sai: %q", samples[0].Label)
	}
}

func TestLoadSamplesEmpty(t *testing.T) {
	p := writeTemp(t, "empty.jtl", "")
	if _, err := LoadSamples(p, MaxBytesDefault, false); err == nil {
		t.Fatal("file rỗng phải báo lỗi")
	}
}

func TestLoadSamplesTooBig(t *testing.T) {
	p := writeTemp(t, "big.jtl", csvHeader+"1,1,L,200,OK,t,text,true,,1,1,1,1,u,1,0,1\n")
	if _, err := LoadSamples(p, 10, false); err == nil {
		t.Fatal("file vượt max_bytes phải báo lỗi")
	}
}

// --- remaining cases ported from tests/test_jtl.py -----------------------------

func TestBOMCSVAndXMLAreDetected(t *testing.T) {
	// utf-8-sig: BOM is stripped while whitespace inside labels is preserved.
	p := writeTemp(t, "bom2.jtl", "\xef\xbb\xbf"+csvHeader+
		"1700000000000,1, padded ,200,OK,TG,text,true,,1,1,1,1,u,1,0,1\n")
	if DetectFormat(p) != "csv" {
		t.Fatal("BOM CSV phải detect csv")
	}
	samples, err := LoadSamples(p, MaxBytesDefault, false)
	if err != nil || len(samples) != 1 {
		t.Fatalf("BOM CSV: %v n=%d", err, len(samples))
	}
	if samples[0].Label != " padded " {
		t.Fatalf("label = %q, muốn giữ whitespace", samples[0].Label)
	}

	xmlPath := writeTemp(t, "bom.xml", "\xef\xbb\xbf"+
		`<?xml version="1.0"?><testResults><httpSample ts="1" t="1" s="true" lb="x" rc="200"/></testResults>`)
	if DetectFormat(xmlPath) != "xml" {
		t.Fatal("BOM XML phải detect xml")
	}
	xsamples, err := LoadSamples(xmlPath, MaxBytesDefault, false)
	if err != nil || len(xsamples) != 1 || xsamples[0].Label != "x" {
		t.Fatalf("BOM XML: %v %+v", err, xsamples)
	}
}

func TestStrictCSVRejectsMalformedMandatoryFields(t *testing.T) {
	badTs := writeTemp(t, "bad-timestamp.jtl", csvHeader+
		"Infinity,1,x,200,OK,TG,text,true,,1,1,1,1,u,1,0,1\n")
	if _, err := LoadSamples(badTs, MaxBytesDefault, true); err == nil ||
		!strings.Contains(err.Error(), "timeStamp") {
		t.Fatalf("timeStamp xấu strict phải lỗi: %v", err)
	}
	badSuccess := writeTemp(t, "bad-success.jtl", csvHeader+
		"1,1,x,200,OK,TG,text,maybe,,1,1,1,1,u,1,0,1\n")
	if _, err := LoadSamples(badSuccess, MaxBytesDefault, true); err == nil ||
		!strings.Contains(err.Error(), "success") {
		t.Fatalf("success xấu strict phải lỗi: %v", err)
	}
}

func TestCSVWithoutHeaderErrorMentionsPrintFieldNames(t *testing.T) {
	p := writeTemp(t, "noheader.jtl",
		"1700000000000,120,GET /home,200,OK,TG 1-1,text,true,,512\n")
	_, err := LoadSamples(p, MaxBytesDefault, false)
	if err == nil || !strings.Contains(err.Error(), "print_field_names") {
		t.Fatalf("err = %v, muốn nhắc print_field_names", err)
	}
}

func TestHeaderOnlyYieldsNoSamples(t *testing.T) {
	p := writeTemp(t, "headeronly.jtl", csvHeader)
	_, err := LoadSamples(p, MaxBytesDefault, false)
	if err == nil || !strings.Contains(err.Error(), "sample nào") {
		t.Fatalf("err = %v, muốn 'sample nào'", err)
	}
}

func TestStrictXMLRejectsMissingSuccess(t *testing.T) {
	p := writeTemp(t, "bad-fields.xml",
		`<testResults><httpSample ts="1" t="1" lb="x"/></testResults>`)
	_, err := LoadSamples(p, MaxBytesDefault, true)
	if err == nil || !strings.Contains(err.Error(), " s ") {
		t.Fatalf("err = %v, muốn chứa ' s '", err)
	}
}

func TestBrokenXMLRaisesJtlError(t *testing.T) {
	p := writeTemp(t, "bad.jtl", "<?xml version=\"1.0\"?>\n<testResults><httpSample ts=\"1\"")
	if _, err := LoadSamples(p, MaxBytesDefault, false); err == nil {
		t.Fatal("XML gãy phải báo lỗi")
	}
}

func TestMissingFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "khong-co.jtl")
	_, err := LoadSamples(p, MaxBytesDefault, false)
	if err == nil || !strings.Contains(err.Error(), "Không tìm thấy") {
		t.Fatalf("err = %v, muốn 'Không tìm thấy'", err)
	}
}
