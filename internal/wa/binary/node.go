package binary

import (
	"fmt"
	"strconv"

	"budgie/internal/wa/types"
)

// Attrs is the attribute map on a WhatsApp Binary XML node.
type Attrs map[string]any

// Node represents a decoded or outgoing WhatsApp stanza node.
type Node struct {
	Tag     string
	Attrs   Attrs
	Content any // nil, []byte, string, or []Node
}

// AttrString returns an attribute as a string (or "" if missing).
func (n Node) AttrString(key string) string {
	if n.Attrs == nil {
		return ""
	}
	v, ok := n.Attrs[key]
	if !ok || v == nil {
		return ""
	}
	switch t := v.(type) {
	case string:
		return t
	case types.JID:
		return t.String()
	case int:
		return strconv.Itoa(t)
	case int64:
		return strconv.FormatInt(t, 10)
	case uint64:
		return strconv.FormatUint(t, 10)
	case bool:
		return strconv.FormatBool(t)
	default:
		return fmt.Sprint(t)
	}
}

// AttrInt returns an attribute parsed as int64 (or 0 if missing/non-numeric).
func (n Node) AttrInt(key string) int64 {
	if n.Attrs == nil {
		return 0
	}
	switch t := n.Attrs[key].(type) {
	case int:
		return int64(t)
	case int64:
		return t
	case uint64:
		return int64(t)
	case string:
		v, _ := strconv.ParseInt(t, 10, 64)
		return v
	default:
		return 0
	}
}

// AttrJID returns an attribute as a JID (parsing string JIDs automatically).
func (n Node) AttrJID(key string) (types.JID, bool) {
	if n.Attrs == nil {
		return types.EmptyJID, false
	}
	v, ok := n.Attrs[key]
	if !ok || v == nil {
		return types.EmptyJID, false
	}
	switch t := v.(type) {
	case types.JID:
		return t, !t.IsEmpty()
	case string:
		j, err := types.ParseJID(t)
		return j, err == nil && !j.IsEmpty()
	default:
		return types.EmptyJID, false
	}
}

// Children returns the child nodes slice if Content is []Node.
func (n Node) Children() []Node {
	if kids, ok := n.Content.([]Node); ok {
		return kids
	}
	return nil
}

// ChildByTag returns the first direct child with the given tag.
func (n Node) ChildByTag(tag string) (Node, bool) {
	for _, c := range n.Children() {
		if c.Tag == tag {
			return c, true
		}
	}
	return Node{}, false
}

// ChildrenByTag returns all direct children matching tag.
func (n Node) ChildrenByTag(tag string) []Node {
	var out []Node
	for _, c := range n.Children() {
		if c.Tag == tag {
			out = append(out, c)
		}
	}
	return out
}

// BytesContent returns Content as []byte if it is a byte slice or string.
func (n Node) BytesContent() []byte {
	switch c := n.Content.(type) {
	case []byte:
		return c
	case string:
		return []byte(c)
	default:
		return nil
	}
}
