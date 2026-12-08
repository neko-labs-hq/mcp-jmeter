package jmx

// Port of ExtractHttpTargets tests from tests/test_host_csv_safety.py.

import (
	"strings"
	"testing"
)

func xmlWithSamplerDomain(domain, enabled string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<jmeterTestPlan version="1.2" properties="5.0" jmeter="5.6.3">
  <hashTree>
    <TestPlan testclass="TestPlan" testname="T" enabled="true"/>
    <hashTree>
      <ThreadGroup testclass="ThreadGroup" testname="TG" enabled="true"/>
      <hashTree>
        <HTTPSamplerProxy guiclass="HttpTestSampleGui" testclass="HTTPSamplerProxy"
                          testname="S" enabled="` + enabled + `">
          <stringProp name="HTTPSampler.domain">` + domain + `</stringProp>
          <stringProp name="HTTPSampler.path">/</stringProp>
        </HTTPSamplerProxy>
        <hashTree/>
      </hashTree>
    </hashTree>
  </hashTree>
</jmeterTestPlan>
`
}

func TestExtractHTTPTargetsParsesDomains(t *testing.T) {
	cases := []struct {
		xmlText    string
		hosts      []string
		unprovable []string
	}{
		{xmlWithSamplerDomain("api.example.com", "true"),
			[]string{"api.example.com"}, nil},
		{xmlWithSamplerDomain("api.example.com:8443", "true"),
			[]string{"api.example.com"}, nil},
		{xmlWithSamplerDomain("${__P(target,)}", "true"),
			nil, []string{"${__P(target,)}"}},
		{xmlWithSamplerDomain("hidden.example", "false"),
			nil, nil},
	}
	for i, tc := range cases {
		hosts, unprovable, err := ExtractHttpTargets(tc.xmlText)
		if err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if strings.Join(hosts, ",") != strings.Join(tc.hosts, ",") {
			t.Errorf("case %d: hosts = %v, muốn %v", i, hosts, tc.hosts)
		}
		if strings.Join(unprovable, ",") != strings.Join(tc.unprovable, ",") {
			t.Errorf("case %d: unprovable = %v, muốn %v", i, unprovable, tc.unprovable)
		}
	}
}

func TestExtractHTTPTargetsReadsHTTPDefaultsDomain(t *testing.T) {
	xmlText, err := BuildTestPlan(&BuildTestPlanOptions{
		PlanName: "Safety", Host: "defaults.example", Protocol: "https",
		ThreadGroups: []*ThreadGroupSpec{
			{Name: "TG", NumThreads: 1, RampTimeSec: 1, Loops: 1, OnSampleError: "continue"},
		},
		Requests: []*HttpRequest{{Name: "A", Path: "/"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hosts, unprovable, err := ExtractHttpTargets(xmlText)
	if err != nil {
		t.Fatal(err)
	}
	if len(hosts) != 1 || hosts[0] != "defaults.example" {
		t.Fatalf("hosts = %v", hosts)
	}
	if len(unprovable) != 0 {
		t.Fatalf("unprovable = %v", unprovable)
	}
}

func TestExtractHTTPTargetsRejectsMalformedXML(t *testing.T) {
	_, _, err := ExtractHttpTargets("<not-xml")
	if err == nil || !strings.Contains(err.Error(), "cú pháp") {
		t.Fatalf("err = %v, muốn chứa 'cú pháp'", err)
	}
}
