package expose

import (
	"regexp"
	"sort"
	"strings"
)

// tail is what may follow inside a segment that excludes some words. Percent
// encoding is refused because the service would decode "%65xport" to "export"
// after the gateway let it through; ";" because some frameworks drop
// everything after it.
const tail = `[^/%;]*`

type node struct {
	next map[rune]*node
	word bool
}

// notWords returns a regex matching any path segment except the given words,
// in any case, alone or followed by a dot ("export.json"). Gateways use regex
// engines without negative lookahead, so it spells out a prefix tree: after
// each letter, either the segment leaves the word or goes on to the next one.
func notWords(words []string) string {
	root := &node{next: map[rune]*node{}}
	for _, w := range words {
		if strings.ContainsAny(w, "%;") {
			continue // can never match: both characters are refused
		}
		n := root
		for _, r := range strings.ToLower(w) {
			if n.next[r] == nil {
				n.next[r] = &node{next: map[rune]*node{}}
			}
			n = n.next[r]
		}
		n.word = true
	}
	return "(?i:" + root.regex(true) + ")"
}

func (n *node) regex(root bool) string {
	if n.word {
		delete(n.next, '.') // already refused as "word."
	}
	rs := make([]rune, 0, len(n.next))
	for r := range n.next {
		rs = append(rs, r)
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i] < rs[j] })

	var class strings.Builder
	class.WriteString(`[^/%;`)
	if n.word {
		class.WriteByte('.')
	}
	for _, r := range rs {
		if strings.ContainsRune(`\]^-[`, r) {
			class.WriteByte('\\')
		}
		class.WriteRune(r)
	}
	class.WriteByte(']')

	alt := []string{class.String() + tail}
	for _, r := range rs {
		alt = append(alt, regexp.QuoteMeta(string(r))+n.next[r].regex(false))
	}
	re := strings.Join(alt, "|")
	canEnd := !root && !n.word
	if len(alt) > 1 || canEnd {
		re = "(?:" + re + ")"
	}
	if canEnd {
		re += "?"
	}
	return re
}
