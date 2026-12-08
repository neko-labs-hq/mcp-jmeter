// Package xmlutil provides a minimal XML DOM for JMX: preserving attribute order,
// supporting the XPath subset used by the Python codebase, and serializing output
// matching minidom.toprettyxml(indent="  ").
//
// JMeter JMX files are sensitive semantically rather than byte-for-byte: preserving
// attribute order and pretty formatting aids diffing against GUI-saved files and
// keeps golden-test comparisons nearly verbatim with the Python implementation.
package xmlutil

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"
)

// Attr represents an XML attribute in declaration order.
type Attr struct {
	Name  string
	Value string
}

// Elem is a DOM node with tag, ordered attributes, children, and inline text.
// Its usage mirrors xml.etree.ElementTree: an element followed by its hashTree.
type Elem struct {
	Tag      string
	Attrs    []Attr
	Children []*Elem
	Text     string // direct text (when childless, or leading text)
	Parent   *Elem
}

// New creates an element with attributes in the given order.
func New(tag string, attrs ...Attr) *Elem {
	return &Elem{Tag: tag, Attrs: append([]Attr(nil), attrs...)}
}

// Sub creates a child element and appends it to parent.
func Sub(parent *Elem, tag string, attrs ...Attr) *Elem {
	e := New(tag, attrs...)
	parent.Append(e)
	return e
}

// Append adds child to the end of Children.
func (e *Elem) Append(child *Elem) {
	child.Parent = e
	e.Children = append(e.Children, child)
}

// Get returns the attribute value, or "" if absent.
func (e *Elem) Get(name string) string {
	for _, a := range e.Attrs {
		if a.Name == name {
			return a.Value
		}
	}
	return ""
}

// GetOk returns the attribute value and whether it is present.
func (e *Elem) GetOk(name string) (string, bool) {
	for _, a := range e.Attrs {
		if a.Name == name {
			return a.Value, true
		}
	}
	return "", false
}

// Set sets an attribute, preserving its position if already present.
func (e *Elem) Set(name, value string) {
	for i := range e.Attrs {
		if e.Attrs[i].Name == name {
			e.Attrs[i].Value = value
			return
		}
	}
	e.Attrs = append(e.Attrs, Attr{Name: name, Value: value})
}

// Del removes an attribute if present.
func (e *Elem) Del(name string) {
	for i := range e.Attrs {
		if e.Attrs[i].Name == name {
			e.Attrs = append(e.Attrs[:i], e.Attrs[i+1:]...)
			return
		}
	}
}

// Clear removes all attributes, children, and text, matching ET.Element.clear().
func (e *Elem) Clear() {
	e.Attrs = nil
	e.Children = nil
	e.Text = ""
}

// Local returns the tag without namespace, matching Python's tag.rsplit("}", 1)[-1].
func (e *Elem) Local() string {
	if i := strings.LastIndex(e.Tag, "}"); i >= 0 {
		return e.Tag[i+1:]
	}
	return e.Tag
}

// Iter traverses the tree in document order, matching ET.Element.iter().
func (e *Elem) Iter() []*Elem {
	out := []*Elem{e}
	for _, c := range e.Children {
		out = append(out, c.Iter()...)
	}
	return out
}

// Index returns e's position in its parent's Children slice, or -1 if detached.
func (e *Elem) Index() int {
	if e.Parent == nil {
		return -1
	}
	for i, c := range e.Parent.Children {
		if c == e {
			return i
		}
	}
	return -1
}

// Remove detaches e from its parent.
func (e *Elem) Remove() {
	if e.Parent == nil {
		return
	}
	p := e.Parent
	for i, c := range p.Children {
		if c == e {
			p.Children = append(p.Children[:i], p.Children[i+1:]...)
			break
		}
	}
	e.Parent = nil
}

// --- XPath-lite ------------------------------------------------------------
// Subset of path expressions used by the Python codebase:
//
//	"tag"                          direct child with matching tag (or *)
//	"./tag[@name='x']"             direct child with matching attribute
//	".//tag" / ".//*[@name='x']"   any descendant
//	"collectionProp[@name='x']"
//
// Find returns the first match; FindAll returns all matches (direct children unless .//).

type step struct {
	descendant bool
	tag        string // "*" or ""
	attr       string
	attrVal    string
	hasAttr    bool
}

func parsePath(path string) ([]step, error) {
	p := strings.TrimSpace(path)
	var steps []step
	for len(p) > 0 {
		var st step
		if strings.HasPrefix(p, ".//") {
			st.descendant = true
			p = p[3:]
		} else if strings.HasPrefix(p, "./") {
			p = p[2:]
		} else if strings.HasPrefix(p, "/") {
			p = p[1:]
		}
		// read tag up to '[' or '/'
		end := strings.IndexAny(p, "[/")
		if end < 0 {
			end = len(p)
		}
		st.tag = strings.TrimSpace(p[:end])
		p = p[end:]
		if strings.HasPrefix(p, "[") {
			cl := strings.Index(p, "]")
			if cl < 0 {
				return nil, fmt.Errorf("path lỗi: %q", path)
			}
			pred := p[1:cl]
			p = p[cl+1:]
			if strings.HasPrefix(pred, "@") {
				pred = pred[1:]
				if i := strings.Index(pred, "="); i >= 0 {
					st.attr = strings.TrimSpace(pred[:i])
					st.attrVal = strings.Trim(strings.TrimSpace(pred[i+1:]), `'"`)
				} else {
					st.attr = strings.TrimSpace(pred)
				}
				st.hasAttr = true
			}
		}
		steps = append(steps, st)
	}
	return steps, nil
}

func matchStep(e *Elem, st step) bool {
	if st.tag != "" && st.tag != "*" && e.Local() != st.tag {
		return false
	}
	if st.hasAttr {
		v, ok := e.GetOk(st.attr)
		if !ok {
			return false
		}
		if st.attrVal != "" && v != st.attrVal {
			return false
		}
	}
	return true
}

func (e *Elem) findAll(path string) []*Elem {
	steps, err := parsePath(path)
	if err != nil || len(steps) == 0 {
		return nil
	}
	current := []*Elem{e}
	for _, st := range steps {
		var next []*Elem
		for _, node := range current {
			candidates := node.Children
			if st.descendant {
				candidates = node.Iter()[1:] // exclude node itself
			}
			for _, c := range candidates {
				if matchStep(c, st) {
					next = append(next, c)
				}
			}
		}
		current = next
	}
	return current
}

// Find mirrors ET.Element.find.
func (e *Elem) Find(path string) *Elem {
	m := e.findAll(path)
	if len(m) == 0 {
		return nil
	}
	return m[0]
}

// FindAll mirrors ET.Element.findall.
func (e *Elem) FindAll(path string) []*Elem {
	return e.findAll(path)
}

// FindText returns the text of the first matching child and whether it matched,
// mirroring Python's findtext() (None -> caller uses or "").
func (e *Elem) FindText(path string) (string, bool) {
	el := e.Find(path)
	if el == nil {
		return "", false
	}
	return el.Text, true
}

// TextOf mirrors Python's (elem.text or "").strip().
func (e *Elem) TextOf() string {
	return strings.TrimSpace(e.Text)
}

// --- DOM parse -------------------------------------------------------------

// Parse decodes XML into an *Elem tree while preserving Parent pointers.
func Parse(data []byte) (*Elem, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var root *Elem
	var stack []*Elem
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			e := &Elem{Tag: t.Name.Local}
			for _, a := range t.Attr {
				e.Attrs = append(e.Attrs, Attr{Name: a.Name.Local, Value: a.Value})
			}
			if len(stack) > 0 {
				stack[len(stack)-1].Append(e)
			} else if root == nil {
				root = e
			}
			stack = append(stack, e)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				top := stack[len(stack)-1]
				top.Text += string([]byte(t))
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("tài liệu XML rỗng")
	}
	return root, nil
}

// --- Pretty serialization --------------------------------------------------
// Matches Python's jmx._pretty: UTF-8 header, 2-space indent, no blank lines.
// Text escaping follows minidom rules: &<> in text, &<>"' in attributes
// (minidom also escapes \t\n\r in attributes — rare, but kept for parity).

var textEsc = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
)

var attrEsc = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	`"`, "&quot;",
	"'", "&apos;",
	"\t", "&#x9;",
	"\n", "&#xA;",
	"\r", "&#xD;",
)

func (e *Elem) writePretty(w *bufio.Writer, depth int) {
	indent := strings.Repeat("  ", depth)
	w.WriteString(indent)
	w.WriteByte('<')
	w.WriteString(e.Tag)
	for _, a := range e.Attrs {
		w.WriteByte(' ')
		w.WriteString(a.Name)
		w.WriteString(`="`)
		w.WriteString(attrEsc.Replace(a.Value))
		w.WriteByte('"')
	}
	if len(e.Children) == 0 && strings.TrimSpace(e.Text) == "" {
		w.WriteString("/>\n")
		return
	}
	if len(e.Children) == 0 {
		// text-only element: minidom keeps it on one trimmed line
		w.WriteByte('>')
		w.WriteString(textEsc.Replace(strings.TrimSpace(e.Text)))
		w.WriteString("</")
		w.WriteString(e.Tag)
		w.WriteString(">\n")
		return
	}
	w.WriteString(">\n")
	if strings.TrimSpace(e.Text) != "" {
		w.WriteString(strings.Repeat("  ", depth+1))
		w.WriteString(textEsc.Replace(strings.TrimSpace(e.Text)))
		w.WriteByte('\n')
	}
	for _, c := range e.Children {
		c.writePretty(w, depth+1)
	}
	w.WriteString(indent)
	w.WriteString("</")
	w.WriteString(e.Tag)
	w.WriteString(">\n")
}

// Pretty returns pretty-printed XML, matching _pretty(root) in jmx.py.
func Pretty(root *Elem) string {
	var sb strings.Builder
	w := bufio.NewWriter(&sb)
	w.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	root.writePretty(w, 0)
	w.Flush()
	return sb.String()
}

// SortedCopy returns a deep copy with every element's attributes sorted, for
// semantic comparisons where attribute order does not matter.
func SortedCopy(e *Elem) *Elem {
	c := &Elem{Tag: e.Tag, Text: e.Text}
	c.Attrs = append([]Attr(nil), e.Attrs...)
	sort.Slice(c.Attrs, func(i, j int) bool { return c.Attrs[i].Name < c.Attrs[j].Name })
	for _, ch := range e.Children {
		c.Append(SortedCopy(ch))
	}
	return c
}
