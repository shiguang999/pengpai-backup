package main

import (
	"bytes"
	"encoding/xml"
	"os"
	"strconv"
	"strings"
)

// applePlistMaxBytes bounds how much of a property list the read-only listing
// path is willing to load. Standard Info.plist/Status.plist files are a few KB.
const applePlistMaxBytes = 8 << 20

// applePlistNode is the generic tree used by the minimal XML property-list
// reader. encoding/xml fills Nodes in document order, which lets a <dict> pair
// each <key> with the value element that immediately follows it.
type applePlistNode struct {
	XMLName xml.Name
	Text    string           `xml:",chardata"`
	Nodes   []applePlistNode `xml:",any"`
}

// appleReadPlistXML loads a property list file and decodes it ONLY when it is
// an XML plist. Binary plists (bplist00), oversized files, symlinks and corrupt
// files yield (nil, false) so callers fall back to the UDID / zero metadata
// instead of guessing. Parsing binary plists is intentionally out of scope for
// the MVP; no content browsing or decryption is attempted.
func appleReadPlistXML(path string) (map[string]any, bool) {
	info, err := os.Lstat(path)
	if err != nil || isLinkOrReparse(info) || !info.Mode().IsRegular() {
		return nil, false
	}
	if info.Size() <= 0 || info.Size() > applePlistMaxBytes {
		return nil, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return appleParsePlistXML(data)
}

// appleParsePlistXML decodes the top-level <plist><dict> of an XML property
// list. Supported value types: string, date (kept as its raw text), data (kept
// as its base64 text), integer, real, true, false, array and nested dict.
func appleParsePlistXML(data []byte) (map[string]any, bool) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '<' {
		// Binary plists start with "bplist00"; anything not starting with '<'
		// is not XML and is deliberately not interpreted.
		return nil, false
	}
	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	var root applePlistNode
	if err := dec.Decode(&root); err != nil {
		return nil, false
	}
	if root.XMLName.Local != "plist" {
		return nil, false
	}
	for _, n := range root.Nodes {
		if n.XMLName.Local == "dict" {
			m, ok := applePlistDict(n)
			if !ok {
				return nil, false
			}
			return m, true
		}
	}
	return nil, false
}

func applePlistDict(n applePlistNode) (map[string]any, bool) {
	out := make(map[string]any, len(n.Nodes)/2)
	for i := 0; i < len(n.Nodes); {
		keyNode := n.Nodes[i]
		if keyNode.XMLName.Local != "key" {
			i++
			continue
		}
		i++
		if i >= len(n.Nodes) {
			break
		}
		key := strings.TrimSpace(keyNode.Text)
		valueNode := n.Nodes[i]
		i++
		if key == "" {
			continue
		}
		if v, ok := applePlistValue(valueNode); ok {
			out[key] = v
		}
	}
	return out, true
}

func applePlistValue(n applePlistNode) (any, bool) {
	switch n.XMLName.Local {
	case "string", "date", "data":
		return n.Text, true
	case "integer":
		s := strings.TrimSpace(n.Text)
		if s == "" {
			return int64(0), true
		}
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return v, true
		}
		if u, err := strconv.ParseUint(s, 10, 64); err == nil {
			return int64(u), true
		}
		return s, true
	case "real":
		f, err := strconv.ParseFloat(strings.TrimSpace(n.Text), 64)
		if err != nil {
			return float64(0), true
		}
		return f, true
	case "true":
		return true, true
	case "false":
		return false, true
	case "dict":
		return applePlistDict(n)
	case "array":
		arr := make([]any, 0, len(n.Nodes))
		for _, c := range n.Nodes {
			if v, ok := applePlistValue(c); ok {
				arr = append(arr, v)
			}
		}
		return arr, true
	}
	return nil, false
}

func applePlistString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// applePlistBool accepts the plist <true/> element and the common textual /
// numeric spellings some tools emit for boolean-looking keys.
func applePlistBool(m map[string]any, key string) bool {
	if m == nil {
		return false
	}
	v, ok := m[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "true", "yes", "1":
			return true
		}
	case int64:
		return x != 0
	case float64:
		return x != 0
	}
	return false
}
