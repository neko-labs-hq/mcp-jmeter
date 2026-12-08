// Package tests contains fixture-parity tests comparing Go output against canonical
// fixtures in tests/golden/ (frozen from the Python oracle before removal).
//
// Canon normalizes XML to (tag, stripped text, sorted attrs, recursive children)
// for string comparison — equal strings mean semantically equivalent JMX, even when
// original attribute order or formatting differs.
package tests

import (
	"sort"
	"strings"

	"github.com/neko-labs-hq/mcp-jmeter/internal/xmlutil"
)

// canon normalizes an XML tree into a deterministic string.
func canon(e *xmlutil.Elem) string {
	var b strings.Builder
	canonInto(&b, e)
	return b.String()
}

func canonInto(b *strings.Builder, e *xmlutil.Elem) {
	b.WriteString("<")
	b.WriteString(e.Local())
	attrs := append([]xmlutil.Attr(nil), e.Attrs...)
	sort.Slice(attrs, func(i, j int) bool { return attrs[i].Name < attrs[j].Name })
	for _, a := range attrs {
		b.WriteString(" ")
		b.WriteString(a.Name)
		b.WriteString("=\"")
		b.WriteString(strings.TrimSpace(a.Value))
		b.WriteString("\"")
	}
	b.WriteString(">")
	text := strings.Join(strings.Fields(e.Text), " ")
	if text != "" {
		b.WriteString("#")
		b.WriteString(text)
	}
	for _, c := range e.Children {
		canonInto(b, c)
	}
	b.WriteString("</>")
}
