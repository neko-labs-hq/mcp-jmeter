package xmlutil

import (
	"strings"
	"testing"
)

func TestAttrOrderAndMutation(t *testing.T) {
	e := New("element", Attr{Name: "b", Value: "1"}, Attr{Name: "a", Value: "2"})
	if got := e.Get("b"); got != "1" {
		t.Fatalf("Get(b) = %q, want 1", got)
	}
	if _, ok := e.GetOk("missing"); ok {
		t.Fatal("GetOk(missing) = true")
	}
	if v, ok := e.GetOk("a"); !ok || v != "2" {
		t.Fatalf("GetOk(a) = (%q, %v)", v, ok)
	}

	// Set preserves position for existing keys and appends new keys.
	e.Set("b", "10")
	e.Set("c", "3")
	if len(e.Attrs) != 3 || e.Attrs[0].Name != "b" || e.Attrs[0].Value != "10" || e.Attrs[2].Name != "c" {
		t.Fatalf("unexpected attrs order after Set: %#v", e.Attrs)
	}

	e.Del("a")
	if _, ok := e.GetOk("a"); ok || len(e.Attrs) != 2 {
		t.Fatalf("Del(a) failed: %#v", e.Attrs)
	}

	e.Text = "hello"
	Sub(e, "child")
	e.Clear()
	if len(e.Attrs) != 0 || len(e.Children) != 0 || e.Text != "" {
		t.Fatalf("Clear did not reset element: %#v", e)
	}
}

func TestTreeHelpersAndLocal(t *testing.T) {
	root := New("{http://example.com}root")
	if root.Local() != "root" {
		t.Fatalf("Local = %q, want root", root.Local())
	}
	if root.Index() != -1 {
		t.Fatalf("orphan Index = %d, want -1", root.Index())
	}

	c1 := Sub(root, "first")
	c2 := New("second")
	root.Append(c2)
	if c1.Parent != root || c2.Parent != root {
		t.Fatal("Parent pointer not set")
	}
	if c1.Index() != 0 || c2.Index() != 1 {
		t.Fatalf("unexpected indices: %d, %d", c1.Index(), c2.Index())
	}

	iter := root.Iter()
	if len(iter) != 3 || iter[0] != root || iter[1] != c1 || iter[2] != c2 {
		t.Fatalf("unexpected Iter order: %#v", iter)
	}

	c1.Remove()
	if c1.Parent != nil || c2.Index() != 0 || len(root.Children) != 1 {
		t.Fatalf("Remove failed: parent=%v len=%d", c1.Parent, len(root.Children))
	}
}

func TestParseAndXPathLite(t *testing.T) {
	src := `<?xml version="1.0" encoding="UTF-8"?>
<jmeterTestPlan version="1.2">
  <hashTree>
    <ThreadGroup testname="TG" enabled="true">
      <stringProp name="ThreadGroup.num_threads"> 25 </stringProp>
    </ThreadGroup>
    <hashTree>
      <HTTPSamplerProxy testname="Home"/>
      <hashTree/>
    </hashTree>
  </hashTree>
</jmeterTestPlan>`

	root, err := Parse([]byte(src))
	if err != nil {
		t.Fatalf("Parse valid XML: %v", err)
	}
	if root.Local() != "jmeterTestPlan" || root.Get("version") != "1.2" {
		t.Fatalf("unexpected root: %s %#v", root.Tag, root.Attrs)
	}

	tg := root.Find(".//ThreadGroup")
	if tg == nil || tg.Parent == nil || tg.Parent.Tag != "hashTree" {
		t.Fatalf("Find(.//ThreadGroup) = %v", tg)
	}
	if txt, ok := tg.FindText("./stringProp[@name='ThreadGroup.num_threads']"); !ok || strings.TrimSpace(txt) != "25" {
		t.Fatalf("FindText = (%q, %v)", txt, ok)
	}
	prop := tg.Find("stringProp[@name='ThreadGroup.num_threads']")
	if prop == nil || prop.TextOf() != "25" {
		t.Fatalf("TextOf = %v", prop)
	}

	if all := root.FindAll(".//*[@testname]"); len(all) != 2 {
		t.Fatalf("FindAll(.//*[@testname]) len = %d, want 2", len(all))
	}
	if got := root.Find(".//ThreadGroup[@name='broken"); got != nil {
		t.Fatalf("malformed predicate should return nil, got %v", got)
	}

	if _, err := Parse([]byte("   \n  ")); err == nil {
		t.Fatal("expected error for empty XML")
	}
	if _, err := Parse([]byte("<unclosed>")); err == nil {
		t.Fatal("expected error for malformed XML")
	}
}

func TestPrettyEscapingAndSortedCopy(t *testing.T) {
	root := New("plan", Attr{Name: "z", Value: "1"}, Attr{Name: "a", Value: "a&b<c>\"'\t\n\r"})
	child := Sub(root, "msg")
	child.Text = " x < y & z > 0 "
	Sub(root, "empty")

	pretty := Pretty(root)
	if !strings.HasPrefix(pretty, `<?xml version="1.0" encoding="UTF-8"?>`+"\n") {
		t.Fatalf("missing XML header: %q", pretty)
	}
	for _, want := range []string{
		`<plan z="1" a="a&amp;b&lt;c&gt;&quot;&apos;&#x9;&#xA;&#xD;">`,
		`  <msg>x &lt; y &amp; z &gt; 0</msg>`,
		`  <empty/>`,
	} {
		if !strings.Contains(pretty, want) {
			t.Errorf("Pretty missing %q in:\n%s", want, pretty)
		}
	}

	sorted := SortedCopy(root)
	if sorted.Attrs[0].Name != "a" || sorted.Attrs[1].Name != "z" {
		t.Fatalf("SortedCopy did not sort attrs: %#v", sorted.Attrs)
	}
	if root.Attrs[0].Name != "z" {
		t.Fatalf("SortedCopy mutated original attrs: %#v", root.Attrs)
	}
}
